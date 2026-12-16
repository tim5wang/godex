package tooling

import "github.com/tim5wang/godex/internal/contracts/protocol"

// AgentScratchDir is relative to the execution workspace, not the host TempDir.
const AgentScratchDir = ".godex/tmp"

type Definition struct {
	Name             string
	Description      string
	InputSchema      map[string]interface{}
	ParallelReadOnly bool
	// ProgramCallable marks a definition that is also reachable from a
	// programmatic-tool-calling script (OpenAI PTC "both" eligibility). It
	// never widens the write surface: a program call must still pass the
	// ParallelReadOnly gate in the tool runtime.
	ProgramCallable bool
}

func (d Definition) Schema() map[string]interface{} {
	return map[string]interface{}{
		"name":         d.Name,
		"description":  d.Description,
		"input_schema": cloneMap(d.InputSchema),
	}
}

func (d Definition) ToolSchema() protocol.ToolSchema {
	return protocol.ToolSchema{
		Name:        d.Name,
		Description: d.Description,
		InputSchema: cloneMap(d.InputSchema),
	}
}

func BashDefinition() Definition {
	return Definition{
		Name:        "bash",
		Description: "Run a shell command from the workspace root. Sandbox limits: no command substitution $() or backticks (precompute values instead); file-tool writes and workspace-sensitive shell operations stay in the execution workspace. Use " + AgentScratchDir + " within that workspace for scratch scripts; the host output directory is not an extra write root. Prefer one compound command (cmd1 && cmd2) over several sequential calls when the steps are dependent. Heredocs work, but quote the delimiter (<<'EOF') whenever the body must be literal: an unquoted <<EOF is subject to shell expansion, so a trailing backslash silently joins lines and $VAR/`cmd` get substituted — that is POSIX behaviour, not a sandbox restriction, and quoting the delimiter is what prevents it. Keep the body balanced (no unterminated quotes) either way.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				// The chat log shows this line in place of the raw command, so it has to
				// be written for a human. A command is often unreadable as a label:
				// `cd /very/long/workspace && echo "=== internal ==="` says nothing about
				// what was learned, and a log of ten such steps reads as ten identical
				// rows. Kept optional rather than required: a hard schema requirement
				// turns a forgotten field into a failed tool call that the model must
				// retry, and the frontend already falls back to the command itself.
				"description": map[string]interface{}{
					"type": "string",
					"description": "Always include: one short line, in the user's language, saying what this command does or finds out — " +
						"active voice, no internal reasoning. Do not echo the command text, its flags or its paths: the reader " +
						"often sees this line without seeing the command. Simple commands need about 5–10 words: " +
						"`ls` → \"List files in the current directory\"; `git status` → \"Show working tree status\". " +
						"For pipes, chained steps or obscure flags, say what the whole thing accomplishes: " +
						"`cd repo && grep -rn TODO internal` → \"Find TODOs in the internal packages\".",
				},
				"command": map[string]string{"type": "string"},
				"timeout_seconds": map[string]string{
					"type":        "integer",
					"description": "Optional timeout for this command in seconds. Omit to use the global tool timeout.",
				},
				"_allow_local_urls": map[string]string{
					"type":        "boolean",
					"description": "Allow this command to target loopback/private addresses (127.0.0.1, localhost). Cloud metadata hosts stay blocked. Use for curl health checks against a locally running service instead of python urllib.",
				},
			},
			"required": []string{"command"},
		},
	}
}

func ReadFileDefinition() Definition {
	return Definition{
		ParallelReadOnly: true,
		ProgramCallable:  true,
		Name:             "read_file",
		Description:      "Read UTF-8 text file contents from a workspace-relative path, or from an exact read-only attachment path supplied in the current conversation. Returns content with line numbers. Source code files are returned in full; other files default to 2000 lines. Do not use for binary files such as PDFs, images, media, or archives — use attach_file instead.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path": map[string]interface{}{"type": "string", "description": "Workspace-relative path such as agent/agent.go, or the exact read-only path shown for a current-session attachment"},
				"offset": map[string]interface{}{
					"type":        "integer",
					"description": "1-based line number to start reading from. Default: 1.",
				},
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum number of lines to return. Source code files default to all lines; other files default to 2000.",
				},
				"include_line_numbers": map[string]interface{}{
					"type":        "boolean",
					"description": "Include line numbers in output. Default: true.",
				},
			},
			"required": []string{"path"},
		},
	}
}

func WriteFileDefinition() Definition {
	return Definition{
		Name:        "write_file",
		Description: "Write content to a workspace-relative path",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path":    map[string]interface{}{"type": "string", "description": "Workspace-relative path such as notes/todo.txt"},
				"content": map[string]string{"type": "string"},
			},
			"required": []string{"path", "content"},
		},
	}
}

func EditFileDefinition() Definition {
	return Definition{
		Name:        "edit_file",
		Description: "Make precise text replacements in workspace-relative files. Three modes, tried in order: (1) files[] — batch edits across MULTIPLE files in ONE call (up to 20 files); all files are validated first and if any old_text fails to match, NOTHING is written to ANY file, making it the safest way to do coordinated cross-file changes in a single round-trip. (2) path + edits[] — multiple independent changes to the same file in one call (up to 50 edits), applied atomically. (3) path + old_text/new_text — single replacement. Prefer batching: many sequential edit_file calls waste round-trips. Every old_text must appear exactly once in its file and must match the ORIGINAL file content verbatim (whitespace included) — re-read the region first if you have not read it in this session. On a failed multi-line old_text, the error pinpoints the first diverging line.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path": map[string]interface{}{"type": "string", "description": "Workspace-relative path such as skill/skill.go. Required for edits[] and old_text/new_text modes; omit when using files[]."},
				"old_text": map[string]interface{}{
					"type":        "string",
					"description": "Exact text to find and replace. Must be unique in the file. Use with new_text for single edit.",
				},
				"new_text": map[string]interface{}{
					"type":        "string",
					"description": "Replacement text. Omit or use empty string to delete old_text.",
				},
				"edits": map[string]interface{}{
					"type":        "array",
					"description": "Multiple non-overlapping edits to the file at path. Every old_text must match the ORIGINAL file (before any edits are applied). Edits must not overlap and each old_text must appear exactly once.",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"old_text": map[string]string{"type": "string"},
							"new_text": map[string]string{"type": "string"},
						},
						"required": []string{"old_text", "new_text"},
					},
				},
				"files": map[string]interface{}{
					"type":        "array",
					"description": "Batch edits across multiple files in one call. Each entry has a path and its own edits[] (same rules as above). All files are validated before any write; one bad old_text aborts the whole batch with no file modified.",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"path": map[string]string{"type": "string"},
							"edits": map[string]interface{}{
								"type": "array",
								"items": map[string]interface{}{
									"type": "object",
									"properties": map[string]interface{}{
										"old_text": map[string]string{"type": "string"},
										"new_text": map[string]string{"type": "string"},
									},
									"required": []string{"old_text", "new_text"},
								},
							},
						},
						"required": []string{"path", "edits"},
					},
				},
			},
		},
	}
}

// FileEdit represents a single find-and-replace operation.
type FileEdit struct {
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

func GrepDefinition() Definition {
	return Definition{
		ParallelReadOnly: true,
		ProgramCallable:  true,
		Name:             "grep",
		Description:      "Search file contents using a regex pattern. Scope path to the relevant directory. Use next_offset to page through the same query and read_file offset/limit for matched lines. Broad searches skip generated directories (target, temp, dist, build, coverage); set include_generated or target such a path explicitly when needed.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"pattern": map[string]interface{}{
					"type":        "string",
					"description": "Regex pattern to search for, e.g. 'func.*Handler' or 'TODO'.",
				},
				"path": map[string]interface{}{
					"type":        "string",
					"description": "File or directory to search in. Defaults to workspace root.",
				},
				"glob": map[string]interface{}{
					"type":        "string",
					"description": "Glob pattern to filter files, e.g. '*.go', '*.{ts,tsx}'.",
				},
				"case_insensitive": map[string]interface{}{
					"type":        "boolean",
					"description": "Perform case-insensitive matching. Default: false.",
				},
				"max_results": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum matches to return. Default: 100, max: 500.",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"description": "Optional timeout for this search in seconds. Omit to use the global tool timeout.",
				},
				"offset": map[string]interface{}{
					"type":        "integer",
					"minimum":     0,
					"maximum":     10000,
					"description": "Number of matching lines to skip, not a file line number. Use the previous next_offset. Default: 0.",
				},
				"include_generated": map[string]interface{}{
					"type":        "boolean",
					"description": "Include common generated directories in broad searches. Default: false. Explicit generated paths are still searchable.",
				},
			},
			"required": []string{"pattern"},
		},
	}
}

func FindDefinition() Definition {
	return Definition{
		ParallelReadOnly: true,
		ProgramCallable:  true,
		Name:             "find",
		Description:      "Find files matching a glob pattern. Searches recursively through directories. Supports patterns like '*.go', '**/*_test.go', 'cmd/**/main.go'.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"pattern": map[string]interface{}{
					"type":        "string",
					"description": "Glob pattern to match files, e.g. '**/*.go' or '*.md'.",
				},
				"path": map[string]interface{}{
					"type":        "string",
					"description": "Directory to search in. Defaults to workspace root.",
				},
				"max_results": map[string]interface{}{
					"type":        "integer",
					"description": "Maximum files to return. Default: 200, max: 1000.",
				},
				"timeout_seconds": map[string]interface{}{
					"type":        "integer",
					"description": "Optional timeout for this search in seconds. Omit to use the global tool timeout.",
				},
			},
			"required": []string{"pattern"},
		},
	}
}

func LsDefinition() Definition {
	return Definition{
		ParallelReadOnly: true,
		ProgramCallable:  true,
		Name:             "ls",
		Description:      "List the contents of a directory. Returns file names, types (file/directory), and sizes.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path": map[string]interface{}{
					"type":        "string",
					"description": "Directory path to list. Defaults to workspace root.",
				},
			},
		},
	}
}

func AttachFileDefinition() Definition {
	return Definition{
		Name:        "attach_file",
		Description: "Attach a local workspace file, or a file at an exact read-only attachment path supplied in the current conversation, to the session reply without reading its contents. Use for screenshots, PDFs, downloads, and other files that should be sent as attachments.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"path": map[string]interface{}{
					"type":        "string",
					"description": "Workspace-relative path such as " + AgentScratchDir + "/report.pdf, or the exact read-only path shown for a current-session attachment",
				},
			},
			"required": []string{"path"},
		},
	}
}

func SupportedToolSchemas(names ...string) []protocol.ToolSchema {
	result := make([]protocol.ToolSchema, 0, len(names))
	for _, name := range names {
		switch name {
		case "bash":
			result = append(result, BashDefinition().ToolSchema())
		case "read_file":
			result = append(result, ReadFileDefinition().ToolSchema())
		case "write_file":
			result = append(result, WriteFileDefinition().ToolSchema())
		case "edit_file":
			result = append(result, EditFileDefinition().ToolSchema())
		case "attach_file":
			result = append(result, AttachFileDefinition().ToolSchema())
		case "grep":
			result = append(result, GrepDefinition().ToolSchema())
		case "find":
			result = append(result, FindDefinition().ToolSchema())
		case "ls":
			result = append(result, LsDefinition().ToolSchema())
		}
	}
	return result
}
