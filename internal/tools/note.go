package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/notes"
)

// NoteStore is the Markdown note surface shared with the Notes workbench. The
// agent edits the same files the user sees, so it must go through this interface
// rather than writing Markdown directly: notes.Manager owns id sanitization and
// the check that a note id cannot escape the notes directory.
type NoteStore interface {
	List(opts notes.SearchOptions) ([]notes.Note, error)
	Get(id string) (notes.Note, error)
	Save(input notes.SaveInput) (notes.Note, error)
	Delete(id string) (notes.Note, error)
}

type noteArgs struct {
	Action  string   `json:"action"`
	ID      string   `json:"id,omitempty"`
	Title   string   `json:"title,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Content string   `json:"content,omitempty"`
	Query   string   `json:"query,omitempty"`
	Tag     string   `json:"tag,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

const (
	defaultNoteListLimit = 20
	maxNoteListLimit     = 100
)

// NewNoteTool exposes the user's Markdown notes to the agent.
//
// Notes live outside the workspace sandbox, so this tool is registered into its
// own opt-in bundle: loading it is an explicit decision to let a session write
// user-level notes. Read-only subagents never receive it because the durable
// subagent runtime only provides an allowlisted tool surface.
func NewNoteTool(store NoteStore) Tool {
	return NewTypedTool(NewToolSpec("note", "Read and write the user's Markdown notes. Notes are shared with the Notes workbench, so changes are visible to the user and survive the session. Prefer appending to an existing note over creating near-duplicates.", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{
				"type":        "string",
				"description": "Note action to perform",
				"enum":        []string{"list", "search", "get", "save", "append", "delete"},
			},
			"id":      map[string]string{"type": "string", "description": "Existing note ID for get/append/delete, or to overwrite a note on save"},
			"title":   map[string]string{"type": "string", "description": "Note title for save; required when creating a new note"},
			"summary": map[string]string{"type": "string", "description": "One-line summary shown in the notes list"},
			"tags": map[string]interface{}{
				"type":        "array",
				"description": "Tags for grouping and recall",
				"items":       map[string]string{"type": "string"},
			},
			"content": map[string]string{"type": "string", "description": "Markdown body for save, or the text to append"},
			"query":   map[string]string{"type": "string", "description": "Substring to match in title, summary, tags or body for list/search"},
			"tag":     map[string]string{"type": "string", "description": "Restrict list/search to one tag"},
			"limit":   map[string]string{"type": "integer", "description": "Maximum notes to return for list/search"},
		},
		"required": []string{"action"},
	}, nil), func(ctx context.Context, args noteArgs) (ToolResult, error) {
		if store == nil {
			return ToolResult{}, fmt.Errorf("note storage unavailable")
		}
		switch strings.ToLower(strings.TrimSpace(args.Action)) {
		case "list", "search":
			items, err := store.List(notes.SearchOptions{Query: strings.TrimSpace(args.Query), Tag: strings.TrimSpace(args.Tag)})
			if err != nil {
				return ToolResult{}, err
			}
			limit := args.Limit
			if limit <= 0 {
				limit = defaultNoteListLimit
			}
			if limit > maxNoteListLimit {
				limit = maxNoteListLimit
			}
			return ToolResult{Structured: noteListResult(items, limit)}, nil
		case "get":
			id := strings.TrimSpace(args.ID)
			if id == "" {
				return ToolResult{}, fmt.Errorf("note get requires id")
			}
			item, err := store.Get(id)
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: noteDetail(item)}, nil
		case "save":
			content := strings.TrimSpace(args.Content)
			title := strings.TrimSpace(args.Title)
			if title == "" && strings.TrimSpace(args.ID) == "" {
				return ToolResult{}, fmt.Errorf("note save requires title or id")
			}
			if content == "" {
				return ToolResult{}, fmt.Errorf("note save requires content")
			}
			item, err := store.Save(notes.SaveInput{
				ID: strings.TrimSpace(args.ID), Title: title, Summary: strings.TrimSpace(args.Summary),
				Tags: args.Tags, Content: content,
			})
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: map[string]interface{}{
				"status": "saved", "id": item.ID, "title": item.Title, "updated_at": item.UpdatedAt,
			}}, nil
		case "append":
			id := strings.TrimSpace(args.ID)
			if id == "" {
				return ToolResult{}, fmt.Errorf("note append requires id")
			}
			addition := strings.TrimSpace(args.Content)
			if addition == "" {
				return ToolResult{}, fmt.Errorf("note append requires content")
			}
			current, err := store.Get(id)
			if err != nil {
				return ToolResult{}, err
			}
			body := strings.TrimSpace(current.Content)
			if body != "" {
				body += "\n\n"
			}
			body += addition
			item, err := store.Save(notes.SaveInput{
				ID: current.ID, Title: current.Title, Summary: current.Summary,
				Tags: current.Tags, Content: body,
			})
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: map[string]interface{}{
				"status": "appended", "id": item.ID, "title": item.Title, "updated_at": item.UpdatedAt,
			}}, nil
		case "delete":
			id := strings.TrimSpace(args.ID)
			if id == "" {
				return ToolResult{}, fmt.Errorf("note delete requires id")
			}
			item, err := store.Delete(id)
			if err != nil {
				return ToolResult{}, err
			}
			return ToolResult{Structured: map[string]interface{}{
				"status": "deleted", "id": item.ID, "title": item.Title,
			}}, nil
		default:
			return ToolResult{}, fmt.Errorf("unsupported note action %q", args.Action)
		}
	})
}

func noteListResult(items []notes.Note, limit int) map[string]interface{} {
	out := make([]map[string]interface{}, 0, limit)
	for i, item := range items {
		if i >= limit {
			break
		}
		out = append(out, map[string]interface{}{
			"id": item.ID, "title": item.Title, "summary": item.Summary,
			"tags": item.Tags, "updated_at": item.UpdatedAt,
		})
	}
	return map[string]interface{}{"count": len(items), "returned": len(out), "notes": out}
}

func noteDetail(item notes.Note) map[string]interface{} {
	return map[string]interface{}{
		"id": item.ID, "title": item.Title, "summary": item.Summary, "tags": item.Tags,
		"content": item.Content, "created_at": item.CreatedAt, "updated_at": item.UpdatedAt,
	}
}
