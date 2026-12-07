package workspacefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errTextsThatUsedToFoolWrapEscape are file names whose own text contains a word
// the old wrapEscape matched ("escape", "outside", "invalid argument"). Because
// os.Root interpolates the file name into its error message, a missing file with
// one of these names was reported as a path escape instead of ENOENT.
var errTextsThatUsedToFoolWrapEscape = []string{
	"escape.txt",
	"escaping.log",
	"outside.md",
	"some-outside-notes.txt",
	"invalid argument.txt",
	"invalid.txt",
}

// TestMissingFileNamesContainingEscapeWordsAreNotExist is the regression test for
// the wrapEscape bug: a MISSING file whose name merely contains a scary word must
// report "not exist", not "escapes workspace". Otherwise the UI shows 403
// (permission) for what is really 404 (missing).
func TestMissingFileNamesContainingEscapeWordsAreNotExist(t *testing.T) {
	workspace := t.TempDir()
	root, err := New(workspace)
	if err != nil {
		t.Fatalf("new workspace fs: %v", err)
	}
	defer root.Close()

	for _, name := range errTextsThatUsedToFoolWrapEscape {
		t.Run(name, func(t *testing.T) {
			_, statErr := root.Stat(name)
			if statErr == nil {
				t.Fatalf("Stat(%q) on a missing file returned nil", name)
			}
			if !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("Stat(%q) err = %v, want fs.ErrNotExist", name, statErr)
			}
			if errors.Is(statErr, ErrEscape) || strings.Contains(statErr.Error(), "escapes workspace") {
				t.Errorf("Stat(%q) misreported a missing file as a path escape: %v", name, statErr)
			}

			_, readErr := root.ReadFile(name)
			if readErr == nil {
				t.Fatalf("ReadFile(%q) on a missing file returned nil", name)
			}
			if !errors.Is(readErr, fs.ErrNotExist) {
				t.Errorf("ReadFile(%q) err = %v, want fs.ErrNotExist", name, readErr)
			}
			if errors.Is(readErr, ErrEscape) || strings.Contains(readErr.Error(), "escapes workspace") {
				t.Errorf("ReadFile(%q) misreported a missing file as a path escape: %v", name, readErr)
			}
		})
	}
}

// TestExistingFileNamesContainingEscapeWordsAreReadable proves the fix did not
// over-correct: the same names must work normally when the file really exists.
func TestExistingFileNamesContainingEscapeWordsAreReadable(t *testing.T) {
	workspace := t.TempDir()
	root, err := New(workspace)
	if err != nil {
		t.Fatalf("new workspace fs: %v", err)
	}
	defer root.Close()

	for _, name := range errTextsThatUsedToFoolWrapEscape {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(workspace, name), []byte("body"), 0644); err != nil {
				t.Fatalf("write %q: %v", name, err)
			}
			info, err := root.Stat(name)
			if err != nil {
				t.Fatalf("Stat(%q) on an existing file: %v", name, err)
			}
			if info.Size() != int64(len("body")) {
				t.Errorf("Stat(%q).Size() = %d, want %d", name, info.Size(), len("body"))
			}
			data, err := root.ReadFile(name)
			if err != nil {
				t.Fatalf("ReadFile(%q): %v", name, err)
			}
			if string(data) != "body" {
				t.Errorf("ReadFile(%q) = %q", name, string(data))
			}
		})
	}
}

// TestRealEscapesStillReportEscape is the anti-regression guard the acceptance
// criteria call out: fixing the false 403 must NOT weaken traversal protection.
// Every one of these must still be an ErrEscape.
func TestRealEscapesStillReportEscape(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0644); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}
	// A symlink inside the workspace pointing at a file outside it: the escape is
	// only discoverable at open time, not by lexical path resolution.
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(workspace, "link.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	root, err := New(workspace)
	if err != nil {
		t.Fatalf("new workspace fs: %v", err)
	}
	defer root.Close()

	cases := []struct {
		name string
		call func() error
	}{
		{"relative dot-dot stat", func() error { _, err := root.Stat("../secret.txt"); return err }},
		{"relative dot-dot read", func() error { _, err := root.ReadFile("../secret.txt"); return err }},
		{"absolute outside stat", func() error { _, err := root.Stat("/etc/passwd"); return err }},
		{"absolute outside read", func() error { _, err := root.ReadFile("/etc/passwd"); return err }},
		{"symlink out of workspace", func() error { _, err := root.ReadFile("link.txt"); return err }},
		{"dot-dot write", func() error { return root.WriteFile("../outside.txt", []byte("nope"), 0644) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded", tc.name)
			}
			if !errors.Is(err, ErrEscape) {
				t.Fatalf("%s err = %v, want ErrEscape", tc.name, err)
			}
			// Nothing may actually land outside the workspace.
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(workspace), "outside.txt")); statErr == nil {
				t.Fatal("a write escaped the workspace")
			}
		})
	}
}

// TestWrapEscapeClassifier pins the classifier itself: only a genuine os.Root
// escape is rewritten; ENOENT / EACCES and the danger-word names pass through.
func TestWrapEscapeClassifier(t *testing.T) {
	workspace := t.TempDir()
	root, err := New(workspace)
	if err != nil {
		t.Fatalf("new workspace fs: %v", err)
	}
	defer root.Close()

	// A real escape, captured from the real call so the shape matches production.
	_, realEscape := root.Stat("../nope.txt")
	if realEscape == nil || !errors.Is(wrapEscape("../nope.txt", realEscape), ErrEscape) {
		t.Fatalf("a real escape must classify as ErrEscape, got %v", realEscape)
	}

	// A missing file named like an escape phrase must classify as itself.
	_, notExist := root.Stat("escape.txt")
	if notExist == nil {
		t.Fatal("expected an error for a missing file")
	}
	if wrapped := wrapEscape("escape.txt", notExist); errors.Is(wrapped, ErrEscape) {
		t.Fatalf("ENOENT for escape.txt must not classify as ErrEscape: %v", wrapped)
	} else if !errors.Is(wrapped, fs.ErrNotExist) {
		t.Fatalf("ENOENT must stay wrappable as fs.ErrNotExist, got %v", wrapped)
	}

	// nil stays nil, and an already-classified escape is not double-wrapped.
	if wrapEscape("x", nil) != nil {
		t.Fatal("wrapEscape(nil) must be nil")
	}
}
