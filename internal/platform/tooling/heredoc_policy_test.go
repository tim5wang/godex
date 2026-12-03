package tooling

import (
	"strings"
	"testing"
)

// A heredoc body is literal data, not shell syntax. Scanning it for operators
// produced false positives: a Go/C expression such as `c&0xE0` inside a heredoc
// was read as a background job and the whole command was rejected with
// "background execution is not allowed". That blocked writing source code
// through heredocs, which is a normal way to create files.
func TestHeredocBodyIsNotParsedAsShellSyntax(t *testing.T) {
	commands := []struct {
		name string
		cmd  string
	}{
		{
			name: "ampersand inside Go source",
			cmd:  "cat > .godex/tmp/probe.go <<'EOF'\npackage main\n\nfunc f(c byte) bool { return c&0xE0 == 0xC0 }\nEOF\n",
		},
		{
			name: "pipe and semicolon inside heredoc",
			cmd:  "cat > notes.md <<'EOF'\nuse a | b; then c && d\nEOF\n",
		},
		{
			name: "dash heredoc with indented delimiter",
			cmd:  "cat > run.sh <<-EOF\n\techo start\n\tif true; then echo ok & fi\n\tEOF\n",
		},
		{
			name: "multiple heredocs on one command",
			cmd:  "cat <<'A' <<'B'\nfirst & one\nA\nsecond | two\nB\n",
		},
	}

	for _, tc := range commands {
		t.Run(tc.name, func(t *testing.T) {
			segments, err := splitShellCommand(tc.cmd)
			if err != nil {
				t.Fatalf("heredoc body must not be parsed as shell syntax: %v", err)
			}
			if len(segments) == 0 {
				t.Fatalf("expected at least one segment, got none")
			}
		})
	}
}

// The fix must not weaken the guard it was relaxing: a real trailing background
// job is still shell syntax and still gets rejected.
func TestRealBackgroundExecutionStillRejected(t *testing.T) {
	cases := []string{
		"sleep 10 &",
		"go test ./... & echo started",
		"npm run dev &\n",
	}
	for _, cmd := range cases {
		t.Run(strings.TrimSpace(cmd), func(t *testing.T) {
			_, err := splitShellCommand(cmd)
			if err == nil {
				t.Fatalf("background execution must be rejected: %q", cmd)
			}
			if !strings.Contains(err.Error(), "background execution is not allowed") {
				t.Fatalf("unexpected error for %q: %v", cmd, err)
			}
			// The message must point at the supported alternative instead of
			// leaving the caller to guess that backgrounding is impossible.
			if !strings.Contains(err.Error(), "`background` tool") {
				t.Fatalf("rejection should name the background tool, got %q", err.Error())
			}
		})
	}
}

// Operators outside a heredoc body keep their normal meaning.
func TestShellOperatorsOutsideHeredocStillSplit(t *testing.T) {
	segments, err := splitShellCommand("echo a && echo b | wc -l; echo c")
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if len(segments) < 3 {
		t.Fatalf("expected multiple segments, got %#v", segments)
	}
}
