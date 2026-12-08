package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The editor completion path (CompleteWithContent and friends) exists because the
// agent path cannot be reused: Completion() reads the file from disk, and the
// editor's buffer may be unsaved. These tests pin the two things that would make
// the feature worse than nothing — completing against stale text, and losing an
// entire candidate list to one field whose JSON shape the spec leaves open.

// The measured defect. gopls returns `documentation` as a MarkupContent OBJECT,
// not the string the spec also allows, and LSPCompletionItem.Documentation is a
// string — so decoding straight into it fails the WHOLE unmarshal and the caller
// gets "parse completion result" instead of items. Reproduced against gopls on this
// repository before this test existed.
func TestParseCompletionItemsTolerantAcceptsMarkupDocumentation(t *testing.T) {
	raw := json.RawMessage(`{"isIncomplete":false,"items":[
		{"label":"Println","detail":"func(a ...any) (n int, err error)","documentation":{"kind":"markdown","value":"Println formats using the default formats."}},
		{"label":"Sprintf","insertText":"Sprintf","documentation":{"kind":"plaintext","value":"formats per a spec"}}
	]}`)

	items, err := parseCompletionItemsTolerant(raw, 0)
	if err != nil {
		t.Fatalf("a MarkupContent documentation must not fail the parse: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d: %+v", len(items), items)
	}
	if items[0].Label != "Println" || items[0].Detail == "" {
		t.Fatalf("label/detail lost: %+v", items[0])
	}
	// The object's value is what a human should read, so it becomes the text.
	if !strings.Contains(items[0].Documentation, "default formats") {
		t.Fatalf("expected the markup value to be flattened into Documentation, got %q", items[0].Documentation)
	}
	if items[1].Documentation != "formats per a spec" {
		t.Fatalf("expected plaintext documentation to survive, got %q", items[1].Documentation)
	}
}

// The other half of the same union: a plain string stays a plain string.
func TestParseCompletionItemsTolerantAcceptsStringDocumentation(t *testing.T) {
	raw := json.RawMessage(`[{"label":"Foo","documentation":"a plain string"}]`)
	items, err := parseCompletionItemsTolerant(raw, 0)
	if err != nil {
		t.Fatalf("a string documentation must parse: %v", err)
	}
	if len(items) != 1 || items[0].Documentation != "a plain string" {
		t.Fatalf("expected the string documentation, got %+v", items)
	}
}

// insertText, textEdit.newText and neither: the order matters, because `apply` in
// the editor copies InsertText and falls back to Label. A dropped insertText would
// make picking a suggestion rewrite the wrong span.
func TestParseCompletionItemsTolerantResolvesInsertText(t *testing.T) {
	raw := json.RawMessage(`[
		{"label":"a","insertText":"inserted"},
		{"label":"b","textEdit":{"newText":"from-text-edit"}},
		{"label":"c"},
		{"label":""}
	]`)
	items, err := parseCompletionItemsTolerant(raw, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("a blank label must be dropped, got %d items: %+v", len(items), items)
	}
	if items[0].InsertText != "inserted" {
		t.Errorf("insertText must win, got %q", items[0].InsertText)
	}
	if items[1].InsertText != "from-text-edit" {
		t.Errorf("textEdit.newText must fill InsertText, got %q", items[1].InsertText)
	}
	if items[2].InsertText != "" {
		t.Errorf("an item with neither must stay empty (the editor falls back to Label), got %q", items[2].InsertText)
	}
}

func TestParseCompletionItemsTolerantCapsItems(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("[")
	for i := 0; i < 250; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"label":"item`)
		sb.WriteString(strings.Repeat("x", 1))
		sb.WriteString(`"}`)
	}
	sb.WriteString("]")

	items, err := parseCompletionItemsTolerant(json.RawMessage(sb.String()), DefaultCompletionLimit)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(items) != DefaultCompletionLimit {
		t.Fatalf("expected the list capped at %d, got %d", DefaultCompletionLimit, len(items))
	}

	// limit <= 0 keeps everything: that is the agent tool's existing behaviour.
	all, err := parseCompletionItemsTolerant(json.RawMessage(sb.String()), 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(all) != 250 {
		t.Fatalf("limit 0 must not cap, got %d", len(all))
	}
}

// The agent tool's behaviour must NOT change. Its strict decode is what this test
// pins: if someone "fixes" the shared type to make the tolerant path simpler, the
// strict path would start accepting markup documentation too and this fails.
func TestStrictCompletionParseStillRejectsMarkupDocumentation(t *testing.T) {
	var strict struct {
		Items []LSPCompletionItem `json:"items"`
	}
	raw := `{"items":[{"label":"Println","documentation":{"kind":"markdown","value":"x"}}]}`
	if err := json.Unmarshal([]byte(raw), &strict); err == nil {
		t.Fatal("the agent path must keep its strict decode; if this now succeeds, the tolerant parser is pointless and the lsp tool's output changed")
	}
}

// Before the server has finished initialize, the editor path must say "unavailable"
// so the caller can fall back — and it must do that WITHOUT spawning anything or
// reading the file.
func TestCompleteWithContentUnavailableBeforeReady(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package a\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	client := NewLSPClient(dir)
	defer client.CloseAll()

	// No EnsureServer call: this is the state the very first request arrives in.
	if _, err := client.CompleteWithContent(context.Background(), target, "go", "package a", 0, 1, 10); !errors.Is(err, ErrLSPServerUnavailable) {
		t.Fatalf("expected ErrLSPServerUnavailable before the server is ready, got %v", err)
	}

	// An extension no configured server handles is also "unavailable", not a crash.
	if _, err := client.CompleteWithContent(context.Background(), filepath.Join(dir, "notes.txt"), "", "hello", 0, 1, 10); !errors.Is(err, ErrLSPServerUnavailable) {
		t.Fatalf("expected ErrLSPServerUnavailable for an unsupported extension, got %v", err)
	}
}

func TestLSPClientLanguageAndReadinessQueries(t *testing.T) {
	client := NewLSPClient(t.TempDir())
	defer client.CloseAll()

	if got := client.LanguageForPath("/x/main.go"); got != "go" {
		t.Errorf("LanguageForPath(.go) = %q, want go", got)
	}
	if got := client.LanguageForPath("/x/main.tsx"); got != "typescript" {
		t.Errorf("LanguageForPath(.tsx) = %q, want typescript", got)
	}
	if got := client.LanguageForPath("/x/notes.txt"); got != "" {
		t.Errorf("LanguageForPath(.txt) = %q, want empty", got)
	}
	if client.ServerReady("go") {
		t.Error("a fresh client must not report a ready server")
	}
	// EnsureServer is idempotent and must not report an error for a known language
	// even when the binary is missing — the failure surfaces as "not ready", which
	// the caller turns into available:false.
	if err := client.EnsureServer("no-such-language"); err == nil {
		t.Error("EnsureServer must reject a language with no configured server")
	}
}

// THE acceptance test for this card's hardest requirement: the language server must
// see the caller's buffer, not the file on disk.
//
// The file on disk is deliberately written WITHOUT the symbol. If the completion
// path read the disk (as the agent path does), `savedOnly` would never be offered.
// It is offered only because the buffer passed in contains it.
func TestCompleteWithContentUsesCallerBufferNotDisk(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real language server test in short mode")
	}
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module bufferprobe\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	target := filepath.Join(dir, "a.go")
	// On disk: a package clause only. No `savedOnly`, no reference to it.
	if err := os.WriteFile(target, []byte("package bufferprobe\n"), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}

	client := NewLSPClient(dir)
	defer client.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := client.EnsureServer("go"); err != nil {
		t.Fatalf("EnsureServer(go): %v", err)
	}
	// EnsureServer runs detached; wait for it the way the route does (by polling
	// readiness) rather than by sleeping a fixed guess.
	deadline := time.Now().Add(60 * time.Second)
	for !client.ServerReady("go") {
		if time.Now().After(deadline) {
			t.Fatal("gopls did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The UNSAVED buffer: declares savedOnly and references it at the cursor.
	buffer := "package bufferprobe\n\nfunc savedOnly() string { return \"x\" }\n\nfunc use() {\n\tsavedOnly()\n}\n\nfunc call() {\n\tvar _ = savedOnly\n}\n"
	const cursorLine = 9  // 0-based: "\tvar _ = savedOnly"
	const cursorChar = 18 // just past "savedOnly" (which starts at column 9)

	var items []LSPCompletionItem
	var lastErr error
	// gopls warms its package graph after initialize, so the first answered request
	// may return nothing yet; retry until the buffer's own symbol shows up.
	searchDeadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(searchDeadline) {
		items, lastErr = client.CompleteWithContent(ctx, target, "go", buffer, cursorLine, cursorChar, 100)
		if lastErr == nil && len(items) > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("CompleteWithContent failed: %v", lastErr)
	}

	var found bool
	labels := make([]string, 0, len(items))
	for _, item := range items {
		if item.Label == "" {
			t.Errorf("an item with no label reached the caller: %+v", item)
		}
		labels = append(labels, item.Label)
		if item.Label == "savedOnly" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the buffer's own symbol must be offered (it exists ONLY in the sent content, never on disk).\nlabels: %v", labels)
	}
	// And the disk-only content must not silently win: the file has no such symbol,
	// so finding it here can only have come from the argument.
	if data, err := os.ReadFile(target); err == nil && strings.Contains(string(data), "savedOnly") {
		t.Fatal("test bug: the on-disk file must NOT contain the symbol, otherwise this proves nothing")
	}
}

// didChange must be issued for a second, different buffer, so later requests see
// the newer text rather than the first one. Uses the same real gopls as above.
func TestCompleteWithContentResyncsOnBufferChange(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real language server test in short mode")
	}
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module resyncprobe\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	target := filepath.Join(dir, "a.go")
	if err := os.WriteFile(target, []byte("package resyncprobe\n"), 0o644); err != nil {
		t.Fatalf("write a.go: %v", err)
	}

	client := NewLSPClient(dir)
	defer client.CloseAll()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := client.EnsureServer("go"); err != nil {
		t.Fatalf("EnsureServer(go): %v", err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for !client.ServerReady("go") {
		if time.Now().After(deadline) {
			t.Fatal("gopls did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}

	first := "package resyncprobe\n\nfunc firstSymbol() int { return 1 }\n\nfunc use() {\n\tfirstSym\n}\n"
	second := "package resyncprobe\n\nfunc secondSymbol() int { return 2 }\n\nfunc use() {\n\tsecondSym\n}\n"

	// Prime the document with the FIRST buffer.
	if _, err := client.CompleteWithContent(ctx, target, "go", first, 5, 10, 100); err != nil {
		t.Fatalf("prime completion: %v", err)
	}

	// Now ask against the SECOND buffer: `secondSymbol` exists only there. If
	// didChange were skipped, the server would still hold `firstSymbol`.
	var found bool
	var labels []string
	searchDeadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(searchDeadline) {
		items, err := client.CompleteWithContent(ctx, target, "go", second, 5, 10, 100)
		if err == nil {
			labels = labels[:0]
			for _, item := range items {
				labels = append(labels, item.Label)
				if item.Label == "secondSymbol" {
					found = true
				}
			}
			if found {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !found {
		t.Fatalf("the SECOND buffer must be visible to the server (didChange).\nlabels: %v", labels)
	}
}
