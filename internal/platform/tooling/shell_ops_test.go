package tooling

import (
	"os"
	"strings"
	"testing"
)

// The approval prefix is now built from parsed operations instead of the first
// two tokens. These tests pin the parser itself: segmentation is shared with
// shell validation, `cd` accumulates, paths are normalized, and anything whose
// value is not statically known is refused rather than guessed.

// SplitShellSegments is the exported entry point the approval parser uses. It must
// keep the exact behaviour of the internal splitter it aliases, because shell
// validation and approval must never disagree about where a command ends.
func TestSplitShellSegmentsKeepsSplitterBehaviour(t *testing.T) {
	cases := []struct {
		name    string
		command string
		want    []string
	}{
		{
			name:    "and operator",
			command: "cd /a/b && rm -rf ./c",
			want:    []string{"cd /a/b", "rm -rf ./c"},
		},
		{
			name:    "or operator",
			command: "make build || echo failed",
			want:    []string{"make build", "echo failed"},
		},
		{
			name:    "semicolon and newline",
			command: "echo a; echo b\necho c",
			want:    []string{"echo a", "echo b", "echo c"},
		},
		{
			name:    "pipe",
			command: "rm -rf /tmp/x | grep y",
			want:    []string{"rm -rf /tmp/x", "grep y"},
		},
		{
			name:    "quoted operator is not a separator",
			command: `echo "a && b" && echo c`,
			want:    []string{`echo "a && b"`, "echo c"},
		},
		{
			name:    "single quotes keep semicolons",
			command: `echo 'a;b' ; echo c`,
			want:    []string{`echo 'a;b'`, "echo c"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SplitShellSegments(tc.command)
			if err != nil {
				t.Fatalf("split %q: %v", tc.command, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("split %q = %#v, want %#v", tc.command, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("split %q[%d] = %q, want %q", tc.command, i, got[i], tc.want[i])
				}
			}
		})
	}

	// A heredoc body is literal data and must not be split, exactly as
	// splitShellCommand already behaves for validation.
	heredoc := "cat > notes.md <<'EOF'\nuse a | b; then c && d\nEOF\n"
	segments, err := SplitShellSegments(heredoc)
	if err != nil {
		t.Fatalf("heredoc must not be parsed as shell syntax: %v", err)
	}
	if len(segments) != 1 {
		t.Fatalf("a heredoc body must stay one segment, got %#v", segments)
	}
}

// The headline correctness case from the card: the operation and the directory it
// acts on are extracted together.
func TestParseShellOperationsExtractsDirAndInstruction(t *testing.T) {
	ops, err := ParseShellOperations("cd /a && rm -rf ./c", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 1 {
		t.Fatalf("a cd is a directory transition, not an operation; got %d operations: %#v", len(ops), ops)
	}
	op := ops[0]
	if op.Dir != "/a" {
		t.Fatalf("dir = %q, want /a", op.Dir)
	}
	if op.Op != "rm -rf" {
		t.Fatalf("op = %q, want \"rm -rf\"", op.Op)
	}
	if len(op.Targets) != 1 || op.Targets[0] != "/a/c" {
		t.Fatalf("targets = %#v, want [/a/c]", op.Targets)
	}
	if !op.Resolvable {
		t.Fatalf("a static command must be resolvable, got %q", op.Reason)
	}
}

// `cd` accumulates: each subsequent cd starts from the directory the previous one
// produced, not from the base directory.
func TestParseShellOperationsAccumulatesChangeDirectory(t *testing.T) {
	ops, err := ParseShellOperations("cd /a && cd b && rm x", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 1 {
		t.Fatalf("expected one operation after two cds, got %#v", ops)
	}
	if ops[0].Dir != "/a/b" {
		t.Fatalf("accumulated dir = %q, want /a/b", ops[0].Dir)
	}
	// A bare operand (`x`) is not a path-like argument, so it stays part of the
	// operation instruction instead of being resolved. That is deliberate: it keeps
	// `rm x` and `rm y` independent grants even though neither names a directory,
	// and it is why the working directory alone does not widen a bare-operand grant.
	if ops[0].Op != "rm x" {
		t.Fatalf("op = %q, want \"rm x\"", ops[0].Op)
	}
	if len(ops[0].Targets) != 0 {
		t.Fatalf("a bare operand must not become a target path, got %#v", ops[0].Targets)
	}

	// With a path-like argument the same accumulation resolves the target.
	resolved, err := ParseShellOperations("cd /a && cd b && rm ./x", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(resolved) != 1 || resolved[0].Dir != "/a/b" {
		t.Fatalf("expected dir /a/b, got %#v", resolved)
	}
	if len(resolved[0].Targets) != 1 || resolved[0].Targets[0] != "/a/b/x" {
		t.Fatalf("targets = %#v, want [/a/b/x]", resolved[0].Targets)
	}
	if resolved[0].Op != "rm" {
		t.Fatalf("op = %q, want \"rm\"", resolved[0].Op)
	}
}

// cd from a relative base uses the base directory.
func TestParseShellOperationsUsesBaseDirectory(t *testing.T) {
	ops, err := ParseShellOperations("cd pkg && rm ./x", "/work")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 1 || ops[0].Dir != "/work/pkg" {
		t.Fatalf("expected dir /work/pkg, got %#v", ops)
	}
	if ops[0].Targets[0] != "/work/pkg/x" {
		t.Fatalf("target = %q, want /work/pkg/x", ops[0].Targets[0])
	}
}

// Path normalization is what makes the approval key stable: the same place written
// several ways must fold to one string.
func TestParseShellOperationsNormalizesPaths(t *testing.T) {
	cases := []struct {
		name    string
		command string
		baseDir string
		want    string
	}{
		{name: "parent traversal", command: "rm -rf /a/../b", want: "/b"},
		{name: "duplicate separators", command: "rm -rf //a//b", want: "/a/b"},
		{name: "trailing separator", command: "rm -rf /a/b/", want: "/a/b"},
		{name: "dot segment", command: "rm -rf /a/./b", want: "/a/b"},
		{name: "relative joins cwd", command: "rm -rf ./c", baseDir: "/a", want: "/a/c"},
		{name: "relative parent joins cwd", command: "rm -rf ../c", baseDir: "/a/b", want: "/a/c"},
		{name: "bare dot is cwd", command: "rm -rf .", baseDir: "/a/b", want: "/a/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops, err := ParseShellOperations(tc.command, tc.baseDir)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(ops) != 1 {
				t.Fatalf("expected one operation, got %#v", ops)
			}
			if len(ops[0].Targets) != 1 || ops[0].Targets[0] != tc.want {
				t.Fatalf("target = %#v, want [%s]", ops[0].Targets, tc.want)
			}
		})
	}
}

// Static expansion: these values can be read from the process environment, so they
// are substituted literally and the operation stays resolvable.
func TestParseShellOperationsExpandsStaticVariables(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USER", "tester")

	cases := []struct {
		name    string
		command string
		baseDir string
		want    string
	}{
		{name: "tilde", command: "rm -rf ~/scratch", want: home + "/scratch"},
		{name: "home variable", command: "rm -rf $HOME/scratch", want: home + "/scratch"},
		{name: "braced home", command: "rm -rf ${HOME}/scratch", want: home + "/scratch"},
		{name: "user variable", command: "rm -rf /srv/$USER/app", want: "/srv/tester/app"},
		{name: "pwd variable", command: "rm -rf $PWD/out", baseDir: "/a/b", want: "/a/b/out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops, err := ParseShellOperations(tc.command, tc.baseDir)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(ops) != 1 || !ops[0].Resolvable {
				t.Fatalf("static expansion must stay resolvable, got %#v", ops)
			}
			if len(ops[0].Targets) != 1 || ops[0].Targets[0] != tc.want {
				t.Fatalf("target = %#v, want [%s]", ops[0].Targets, tc.want)
			}
		})
	}
}

// Unresolvable by decision: these must never be guessed, because guessing is what
// turns "approve this command" into "approve any command".
func TestParseShellOperationsRefusesUnresolvableValues(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Ensure the unknown-variable case is genuinely unknown.
	os.Unsetenv("GODEX_TEST_UNSET_VARIABLE")

	cases := []struct {
		name    string
		command string
		baseDir string
	}{
		{name: "command substitution", command: "rm -rf $(cat targets)"},
		{name: "backticks", command: "rm -rf `pwd`/out"},
		{name: "star glob", command: "rm -rf /tmp/*"},
		{name: "question glob", command: "rm -rf /tmp/app?"},
		{name: "bracket glob", command: "rm -rf /tmp/app[0-9]"},
		{name: "unknown variable", command: "rm -rf $GODEX_TEST_UNSET_VARIABLE/x"},
		{name: "another user's home", command: "rm -rf ~someone/scratch"},
		{name: "cd dash", command: "cd - && rm x"},
		{name: "pushd", command: "pushd /a && rm x"},
		{name: "relative path without base", command: "rm -rf ./out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops, err := ParseShellOperations(tc.command, tc.baseDir)
			if err != nil {
				// A refused segmentation is an acceptable refusal.
				return
			}
			for _, op := range ops {
				if op.Resolvable {
					t.Fatalf("%q must not be resolved, got %#v", tc.command, op)
				}
				if strings.TrimSpace(op.Reason) == "" {
					t.Fatalf("%q must explain why it is unresolvable", tc.command)
				}
			}
		})
	}
}

// A glob in a non-path argument is not a path decision: a regular expression must
// stay usable, or `grep -E 'a.*b'` would demand approval forever.
func TestParseShellOperationsAllowsRegexArguments(t *testing.T) {
	ops, err := ParseShellOperations(`grep -E 'a.*b' /var/log/app.log`, "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 1 || !ops[0].Resolvable {
		t.Fatalf("a regex argument is not a glob decision, got %#v", ops)
	}
}

// One command can contain several operations, and they must come back in command
// order with their own directories.
func TestParseShellOperationsKeepsOrder(t *testing.T) {
	ops, err := ParseShellOperations("mkdir -p /a/out && mv /a/src /a/out", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 2 {
		t.Fatalf("expected two operations, got %#v", ops)
	}
	if ops[0].Op != "mkdir -p" || ops[0].Targets[0] != "/a/out" {
		t.Fatalf("first operation = %#v", ops[0])
	}
	if ops[1].Op != "mv" || ops[1].Targets[0] != "/a/src" {
		t.Fatalf("second operation = %#v", ops[1])
	}
}

// A URL is a value, not a local path: joining it to the working directory would
// invent a path nobody typed.
func TestParseShellOperationsDoesNotJoinURLs(t *testing.T) {
	ops, err := ParseShellOperations("curl -fsSL https://example.com/report", "/work")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ops) != 1 || !ops[0].Resolvable {
		t.Fatalf("a URL argument must stay a value, got %#v", ops)
	}
	if len(ops[0].Targets) != 0 {
		t.Fatalf("a URL must not become a target path, got %#v", ops[0].Targets)
	}
}

// The escape dimension is a PATH RELATIONSHIP, not a command-name rule. These are
// the cases from the requirement: the same instruction is ordinary work or
// high-risk depending only on where it points.
func TestParseShellOperationsFlagsEscapeByPathRelation(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	baseline := "/project"

	cases := []struct {
		name        string
		command     string
		wantEscapes bool
	}{
		// Contained: ordinary work inside the workspace.
		{name: "relative subdirectory", command: "rm -rf build", wantEscapes: false},
		{name: "relative nested", command: "rm -rf build/nested", wantEscapes: false},
		{name: "dot slash", command: "rm -rf ./build", wantEscapes: false},
		{name: "absolute inside", command: "rm -rf /project/build", wantEscapes: false},
		{name: "dot dot but still inside", command: "cd /project/a && rm -rf ../b", wantEscapes: false},
		{name: "non destructive inside", command: "mkdir -p build", wantEscapes: false},

		// Escaping: the same instruction, outside the workspace.
		{name: "root", command: "rm -rf /", wantEscapes: true},
		{name: "walk out", command: "rm -rf ../../", wantEscapes: true},
		{name: "walk out once", command: "rm -rf ../other", wantEscapes: true},
		{name: "home", command: "rm -rf $HOME", wantEscapes: true},
		{name: "absolute elsewhere", command: "rm -rf /etc", wantEscapes: true},
		{name: "redirect outside", command: "echo x > /etc/passwd", wantEscapes: true},
		{name: "cd out then operate", command: "cd /etc && rm -rf x", wantEscapes: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops, err := ParseShellOperations(tc.command, baseline)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.command, err)
			}
			escapes := false
			for _, op := range ops {
				if op.EscapesBase {
					escapes = true
					if strings.TrimSpace(op.EscapeReason) == "" {
						t.Fatalf("%q must explain why it escapes", tc.command)
					}
				}
			}
			if escapes != tc.wantEscapes {
				t.Fatalf("%q escapes = %v, want %v (ops=%#v)", tc.command, escapes, tc.wantEscapes, ops)
			}
		})
	}
}

// An unknown baseline fails closed for anything that names a path: the operation
// cannot be shown to stay inside a directory nobody knows.
//
// A bare operand (`rm -rf build`) is deliberately NOT treated as a path here. The
// escape examples this rule is built from are explicit path forms (`../`, an
// absolute path, `/`, `$HOME`); promoting every bare word to a path would make
// ordinary commands permanently unrememberable without making anything safer, and
// it would break the P5 floor that a plain `approve` node can remember a command.
// The limitation is stated in shellOperationEscapesBase.
func TestParseShellOperationsUnknownBaselineEscapes(t *testing.T) {
	// An absolute path with no baseline is resolvable but cannot be proven inside.
	absolute, err := ParseShellOperations("rm -rf /project/build", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(absolute) != 1 || !absolute[0].EscapesBase {
		t.Fatalf("an unknown baseline must fail closed for a path argument, got %#v", absolute)
	}

	// A dot-relative path is path-like too, and cannot be resolved at all without a
	// working directory, so it is refused before it can be remembered.
	relative, err := ParseShellOperations("rm -rf ./build", "")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(relative) != 1 || relative[0].Resolvable {
		t.Fatalf("a relative path with no known directory must be refused, got %#v", relative)
	}
}

// The classifier must stay exactly as it was: it has no opinion on destructive file
// operations, and this card deliberately did not give it one. The differentiation
// comes from the escape dimension above.
func TestDestructiveCommandsAreNotClassifiedByName(t *testing.T) {
	for _, command := range []string{"rm -rf /", "rm -rf build", "mkfs.ext4 /dev/sda1", "dd of=/dev/sda"} {
		if risk := ClassifyShellCommandRisk(command); risk.Level != ShellRiskLow {
			t.Fatalf("test premise broken: %q is now classified %q; the escape dimension is supposed to be the only new rule", command, risk.Level)
		}
	}
}
