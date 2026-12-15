package agent

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/modelcontext"
	"github.com/tim5wang/godex/internal/platform/tooling"
	"github.com/tim5wang/godex/internal/tools"
)

// Match the shell's retained-output ceiling. Session GC owns these files.
// They are internal evidence, not attachments to deliver with the reply.
const maxRetainedOutput = 8 << 20

func (a *Agent) retainFreeHandOutput(ctx context.Context, tool conversation.ExecutedTool, compressed string) conversation.ExecutedTool {
	raw := tool.Output
	note := "Use read_file with path=artifact_path, offset (1-based line) and limit."
	if tool.Name == "bash" && len(tool.ArtifactPaths) > 0 {
		// A local shell has already replaced the middle with a preview above
		// 64 KiB. Never interpret a relay-supplied path on this host.
		binding := a.SandboxBinding()
		dir := filepath.Join(binding.TempDir, "shell")
		path := tool.ArtifactPaths[0]
		// A shell spill is private, even when archiving fails. Do not send
		// command logs through the backend's user attachment collector.
		tool.ArtifactPaths = tool.ArtifactPaths[1:]
		note += " The executor may have truncated this capture."
		if binding.Execution.Mode != tooling.ExecutionModeRelay && binding.TempDir != "" &&
			filepath.Dir(path) == dir && strings.HasPrefix(filepath.Base(path), "bash-") && filepath.Ext(path) == ".log" {
			if full, err := readRetainedFile(dir, filepath.Base(path)); err == nil {
				raw = full
			}
		}
	}
	if len(raw) > maxRetainedOutput {
		raw = raw[:maxRetainedOutput]
		note += " Only the first 8 MiB were retained."
	}
	sha := modelcontext.SHA256Hex(raw)
	ref, err := a.saveFreeHandOutput(ctx, raw, sha)
	if err != nil {
		if !modelcontext.TooLargeForModel(tool.Output) {
			return tool
		}
		note = "Could not retain this output. Only the preview is available."
	}
	tool.Output = modelcontext.SummaryJSON(modelcontext.LargeToolResultSummary{
		ToolName:     tool.Name,
		ToolUseID:    tool.ID,
		Bytes:        len(raw),
		SHA256:       sha,
		ArtifactPath: ref,
		Preview:      modelcontext.TruncatedPreview(compressed),
		Note:         note,
	})
	return tool
}

func (a *Agent) freeHandOutputPath(ctx context.Context, sha string) (string, error) {
	sid := tools.SessionIDFromContext(ctx)
	usage, _ := conversation.UsageContextFromContext(ctx)
	if sid == "" || (a.sessionID != "" && a.sessionID != sid) || a.cfg.StateDir == "" ||
		usage.JobID != "" || a.toolHandler.RestrictsToTaskCapabilities(ctx) {
		return "", errors.New("tool output requires its original session")
	}
	// Include the exact session ID even when two IDs sanitize to the same directory.
	key := modelcontext.SHA256Hex(sid + "\x00" + sha)
	return filepath.Join(".tool-results", safeToolResultPathSegment(sid), key+".txt"), nil
}

func (a *Agent) saveFreeHandOutput(ctx context.Context, raw, sha string) (string, error) {
	path, err := a.freeHandOutputPath(ctx, sha)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(a.cfg.StateDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err = root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	ref := tools.ToolOutputPrefix + sha
	f, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		if existing, readErr := readRetainedFile(a.cfg.StateDir, path); readErr == nil && existing == raw {
			return ref, nil
		}
	}
	if err != nil {
		return "", err
	}
	_, writeErr := io.WriteString(f, raw)
	if err = errors.Join(writeErr, f.Close()); err != nil {
		_ = root.Remove(path)
		return "", err
	}
	return ref, nil
}

func readRetainedFile(dir, path string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRetainedOutput {
		return "", errors.New("invalid tool output")
	}
	f, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRetainedOutput))
	return string(data), err
}

func (a *Agent) readFreeHandOutput(ctx context.Context, opts tooling.ReadFileLinesOptions) (string, error) {
	sha, cursor, paged := strings.Cut(strings.TrimPrefix(opts.Path, tools.ToolOutputPrefix), "#")
	if len(sha) != 64 {
		return "", errors.New("invalid tool output reference")
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return "", errors.New("invalid tool output reference")
	}
	// A long single line (e.g. JSON) may need more than one request.
	// The fragment is a byte position on the requested line only.
	start := 0
	if paged {
		pos, err := strconv.Atoi(cursor)
		if err != nil || pos < 1 || pos >= maxRetainedOutput || len(cursor) > 8 {
			return "", errors.New("invalid tool output cursor")
		}
		start = pos
	}
	path, err := a.freeHandOutputPath(ctx, sha)
	if err != nil {
		return "", err
	}
	raw, err := readRetainedFile(a.cfg.StateDir, path)
	if err != nil || modelcontext.SHA256Hex(raw) != sha {
		return "", errors.New("tool output unavailable in this session, expired or changed")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s (from line %d)\n", opts.Path, opts.Offset)
	n := 0
	for line := range strings.SplitSeq(strings.ToValidUTF8(raw, "�"), "\n") {
		n++
		if n < opts.Offset {
			continue
		}
		if n == opts.Offset && paged {
			if start >= len(line) || !utf8.RuneStart(line[start]) {
				return "", errors.New("invalid tool output cursor")
			}
			line = line[start:]
		}
		remaining := modelcontext.MaxVisibleToolResultBytes - out.Len() - 256
		if n == opts.Offset && len(line) > remaining {
			for remaining > 0 && !utf8.RuneStart(line[remaining]) {
				remaining--
			}
			fmt.Fprintf(&out, "%s\n[continue with path=%s%s#%d offset=%d]", line[:remaining], tools.ToolOutputPrefix, sha, start+remaining, n)
			break
		}
		if n-opts.Offset >= limit || len(line) > remaining {
			fmt.Fprintf(&out, "[continue with path=%s%s offset=%d]", tools.ToolOutputPrefix, sha, n)
			break
		}
		if opts.IncludeLineNumbers {
			fmt.Fprintf(&out, "%6d\t", n)
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String(), nil
}
