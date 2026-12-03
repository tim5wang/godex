package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tim5wang/godex/internal/version"
)

// filesystemClient exposes one local directory as MCP resources through an
// in-process SDK server. It is an ordinary rpcClient, so a local directory and a
// remote MCP server reach callers through exactly the same path — the provider
// difference stays inside this file.
type filesystemClient struct {
	*sdkClient
}

// startFilesystemClient builds an SDK server that publishes every regular file
// below root as a concrete resource, then connects a client to it in memory.
func startFilesystemClient(ctx context.Context, server ServerConfig, workspaceDir string) (*filesystemClient, error) {
	root, err := resolveServerRoot(server.Root, workspaceDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("mcp server %s root: %w", server.Name, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("mcp server %s root %s is not a directory", server.Name, root)
	}

	srv := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "godex-filesystem",
		Title:   server.Name,
		Version: version.Version,
	}, nil)

	for _, file := range enumerateFiles(root) {
		uri := file.uri
		srv.AddResource(&sdkmcp.Resource{
			URI:         uri,
			Name:        filepath.Base(uri),
			MIMEType:    file.mimeType,
			Size:        file.size,
			Description: fmt.Sprintf("%s file from %s", file.mimeType, server.Name),
		}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
			return readFilesystemResource(root, req.Params.URI)
		})
	}

	clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, serverTransport, nil); err != nil {
		return nil, fmt.Errorf("mcp %s filesystem server: %w", server.Name, err)
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "godex", Version: version.Version}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp %s filesystem connect: %w", server.Name, err)
	}
	return &filesystemClient{sdkClient: &sdkClient{server: server, session: session}}, nil
}

// A directory provider exposes no tools or prompts.
func (c *filesystemClient) listTools(context.Context) ([]Tool, error) { return nil, nil }

func (c *filesystemClient) listPrompts(context.Context) ([]Prompt, error) { return nil, nil }

func (c *filesystemClient) getPrompt(context.Context, string, map[string]any) (*GetPromptResult, error) {
	return nil, fmt.Errorf("mcp server %s exposes no prompts", c.server.Name)
}

type enumeratedFile struct {
	uri      string
	mimeType string
	size     int64
}

// enumerateFiles walks root and returns every regular file as a resource URI
// (slash-separated, relative to root). Tooling and VCS directories are skipped
// so listing stays useful in a real workspace.
func enumerateFiles(root string) []enumeratedFile {
	out := make([]enumeratedFile, 0, 32)
	_ = filepath.WalkDir(root, func(filePath string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if filePath != root {
				name := entry.Name()
				if name == ".git" || name == "node_modules" || strings.HasPrefix(name, ".godex") {
					return filepath.SkipDir
				}
			}
			return nil
		}
		rel, err := filepath.Rel(root, filePath)
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		out = append(out, enumeratedFile{
			uri:      filepath.ToSlash(rel),
			mimeType: detectMIMEType(filePath),
			size:     info.Size(),
		})
		return nil
	})
	return out
}

// readFilesystemResource reads one path below root, refusing anything that
// resolves outside it (including through a symlink).
func readFilesystemResource(root, uri string) (*sdkmcp.ReadResourceResult, error) {
	fullPath, err := resolveFilesystemResourcePath(root, uri)
	if err != nil {
		// Traversal and symlink escapes keep their explicit wording; callers
		// (and tests) must be able to tell a rejected path from a missing one.
		return nil, err
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		return nil, sdkmcp.ResourceNotFoundError(uri)
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	mimeType := detectMIMEType(fullPath)
	contents := &sdkmcp.ResourceContents{URI: uri, MIMEType: mimeType}
	if isBinaryBytes(data, mimeType) {
		contents.Blob = data
	} else {
		contents.Text = string(data)
	}
	return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{contents}}, nil
}

// materializeBinary writes a binary resource payload to the manager's temp
// directory so callers get a real path to open.
func (m *Manager) materializeBinary(serverName string, result *ReadResult) (*ReadResult, error) {
	if result == nil || !result.Binary || result.Blob == "" || result.Path != "" {
		return result, nil
	}
	raw, err := base64.StdEncoding.DecodeString(result.Blob)
	if err != nil || m.tempDir == "" {
		return result, nil
	}
	targetDir := filepath.Join(m.tempDir, "mcp", serverName)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return result, nil
	}
	name := filepath.Base(strings.TrimSuffix(result.URI, "/"))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "resource"
	}
	targetPath := filepath.Join(targetDir, name)
	if err := os.WriteFile(targetPath, raw, 0o644); err != nil {
		return result, nil
	}
	result.Path = targetPath
	result.Summary = fmt.Sprintf("Binary resource copied to %s", targetPath)
	return result, nil
}
