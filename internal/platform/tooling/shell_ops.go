package tooling

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ShellOperation is one shell operation parsed out of a command line, normalized
// enough to be used as an approval key.
//
// The point of this type is that two commands which LOOK alike but touch
// different places must not share an approval: `rm -rf /tmp/scratch` and
// `rm -rf /` produce different Targets, so they can never be remembered under
// the same grant.
type ShellOperation struct {
	// Dir is the working directory this segment runs in, after every preceding
	// `cd` was applied. It is empty when the caller supplied no base directory
	// and no `cd` established an absolute one.
	Dir string
	// Op is the operation instruction: the command name plus every argument that
	// precedes the first path-like argument. `rm -rf ./c` is "rm -rf";
	// `git push origin main` is "git push origin main"; `uptime` is "uptime".
	Op string
	// Args are the arguments after the command name, statically expanded and
	// with path-like values resolved (so `./c` run in /a becomes "/a/c").
	Args []string
	// Targets are the resolved paths this operation touches, in argument order.
	// An operation with no path-like argument leaves this empty: it is scoped by
	// its working directory instead, which is what "run uptime" means.
	Targets []string
	// Raw is the segment as written, before expansion.
	Raw string
	// EscapesBase reports whether this operation touches anything outside the base
	// directory it was parsed against (its targets, or its working directory when
	// it names no path).
	//
	// This is deliberately a PATH RELATIONSHIP, not a command-name rule: `rm -rf
	// build` inside /project stays contained and is ordinary work, while `rm -rf /`
	// escapes and is treated as high risk. Deciding "rm -rf is always dangerous"
	// would flag the first case, which is exactly the blanket rule this dimension
	// exists to avoid.
	//
	// Containment is judged with filepath.Clean + filepath.Rel only. Symbolic links
	// are NOT resolved: a remote node's real filesystem is not observable from here,
	// so a link cannot be verified and must not be assumed safe.
	EscapesBase bool
	// EscapeReason explains EscapesBase in terms a user can act on.
	EscapeReason string
	// Resolvable reports whether every argument had a static value. When it is
	// false the operation must NOT be used for an approval key.
	Resolvable bool
	// Reason explains Resolvable == false in terms a user can act on.
	Reason string
}

// staticShellVariables is the allow-list of variables that can be expanded
// without running anything. Values come from the environment, so they are
// constant for the life of the process; an unset value is unresolvable rather
// than silently empty.
var staticShellVariables = []string{"HOME", "USER", "LOGNAME", "TMPDIR"}

// ParseShellOperations splits one shell command line into ordered operations and
// resolves each one's working directory and target paths.
//
// It deliberately does NOT execute anything: no `$(...)`, no backticks, no
// subprocess, no glob expansion. Anything whose value cannot be known statically
// is marked Resolvable=false with a Reason, and the caller is expected to refuse
// to remember the command (fail closed) instead of inventing a wider key.
//
// baseDir is the directory the command starts in. When it is empty the caller is
// saying "I do not know where this runs": relative targets then stay relative,
// which can never match an absolute grant.
func ParseShellOperations(command, baseDir string) ([]ShellOperation, error) {
	segments, err := SplitShellSegments(command)
	if err != nil {
		return nil, err
	}
	if len(segments) == 0 {
		return nil, nil
	}

	cwd := ""
	if trimmed := strings.TrimSpace(baseDir); trimmed != "" {
		if abs, err := filepath.Abs(trimmed); err == nil {
			cwd = filepath.ToSlash(filepath.Clean(abs))
		}
	}
	// baseline is the containment root: the directory the command is expected to
	// work inside. It is fixed at the start and a `cd` inside the command does not
	// move it, because "did this escape the workspace" must not be answerable by
	// cd-ing out first.
	baseline := cwd
	baselineKnown := baseline != ""
	// cwdKnown tracks whether the working directory is still trustworthy. A `cd -`
	// or `pushd` makes it unknowable, and every later operation inherits that: a
	// parser that quietly kept the old directory would scope later segments to the
	// WRONG place instead of refusing to remember them.
	cwdKnown := cwd != ""
	// cwdPoisoned is stronger than !cwdKnown: it means a `cd` was seen but could not
	// be followed. An operation with no path argument is scoped by its directory, so
	// after a poisoned cd even `rm x` has no knowable scope and must be refused —
	// while a command that never mentioned a directory at all keeps the "unknown
	// directory" scope, which can only ever match another unknown one.
	cwdPoisoned := false

	operations := make([]ShellOperation, 0, len(segments))
	for _, segment := range segments {
		argv, err := SplitCommandLine(segment)
		if err != nil {
			operations = append(operations, ShellOperation{
				Dir:        cwd,
				Raw:        segment,
				Resolvable: false,
				Reason:     fmt.Sprintf("segment cannot be tokenized: %v", err),
			})
			continue
		}

		expanded := make([]string, 0, len(argv))
		reason := ""
		for _, arg := range argv {
			value, why := normalizeShellArg(arg, cwdKnown, cwd)
			if why != "" {
				reason = why
				break
			}
			expanded = append(expanded, value)
		}
		if reason != "" {
			operations = append(operations, ShellOperation{
				Dir:        cwd,
				Raw:        segment,
				Resolvable: false,
				Reason:     reason,
			})
			continue
		}
		if len(expanded) == 0 {
			continue
		}

		name := expanded[0]
		switch {
		case name == "cd":
			next, why := resolveChangeDirectory(expanded, cwdKnown, cwd)
			if why != "" {
				// The directory is no longer known. Record the refusal AND poison the
				// working directory so no later segment is scoped to a guess.
				cwd = ""
				cwdKnown = false
				cwdPoisoned = true
				operations = append(operations, ShellOperation{
					Raw:        segment,
					Resolvable: false,
					Reason:     why,
				})
				continue
			}
			// A `cd` is a working-directory transition, not an operation: the
			// directory it produces is carried by the operations after it.
			cwd = next
			cwdKnown = true
			cwdPoisoned = false
			continue
		case name == "pushd" || name == "popd":
			cwd = ""
			cwdKnown = false
			cwdPoisoned = true
			operations = append(operations, ShellOperation{
				Raw:        segment,
				Resolvable: false,
				Reason:     name + " changes the working directory in a way this parser cannot track",
			})
			continue
		}

		args := expanded[1:]
		firstTarget := -1
		for i, arg := range args {
			if isShellPathArg(arg) {
				firstTarget = i
				break
			}
		}
		opTokens := args
		if firstTarget >= 0 {
			opTokens = args[:firstTarget]
		}
		op := strings.TrimSpace(strings.Join(append([]string{name}, opTokens...), " "))

		if cwdPoisoned {
			// A previous cd could not be followed, so this operation's scope is
			// unknown. Refusing is the only safe answer: a guess would scope the
			// grant to a directory the command may not even run in.
			operations = append(operations, ShellOperation{
				Op:         op,
				Raw:        segment,
				Resolvable: false,
				Reason:     "the working directory was changed by a cd this parser cannot follow",
			})
			continue
		}

		resolvedArgs := make([]string, 0, len(args))
		targets := make([]string, 0, len(args))
		unresolved := ""
		for _, arg := range args {
			if isShellPathArg(arg) {
				if !filepath.IsAbs(arg) && !cwdKnown {
					unresolved = fmt.Sprintf("path %q is relative and the working directory is unknown", arg)
					break
				}
				target := resolveShellPath(arg, cwd)
				resolvedArgs = append(resolvedArgs, target)
				targets = append(targets, target)
				continue
			}
			resolvedArgs = append(resolvedArgs, arg)
		}
		if unresolved != "" {
			operations = append(operations, ShellOperation{
				Raw:        segment,
				Resolvable: false,
				Reason:     unresolved,
			})
			continue
		}

		// Containment is judged against the baseline, not the (possibly moved) cwd,
		// and against every path the operation names — a redirection target such as
		// `> /etc/x` is a path-like argument here, so it is covered by the same
		// check rather than needing a special case.
		escapes, escapeReason := shellOperationEscapesBase(targets, cwd, baseline, baselineKnown)

		operations = append(operations, ShellOperation{
			Dir:          cwd,
			Op:           op,
			Args:         resolvedArgs,
			Targets:      targets,
			Raw:          segment,
			EscapesBase:  escapes,
			EscapeReason: escapeReason,
			Resolvable:   true,
		})
	}
	return operations, nil
}

// shellOperationEscapesBase reports whether any path this operation touches lies
// outside the baseline directory.
//
// Only PATH-LIKE arguments are judged (./x, ../x, /abs, ~/x, host:path). A bare
// operand such as the `app` in `systemctl restart app` is not a path: the escape
// examples this rule is built from (`../`, an absolute path, `/`, `$HOME`) are all
// explicit path forms. Treating every bare word as a path would make ordinary
// commands permanently unrememberable, which is not a safety gain.
//
// Two fail-closed rules remain:
//
//   - a path-like target with an UNKNOWN baseline is an escape, because it cannot be
//     shown to stay inside anything;
//   - an operation whose working directory is known to lie OUTSIDE the baseline
//     escapes even with no path argument, so `cd / && rm x` is not remembered as if
//     it were running in the workspace.
func shellOperationEscapesBase(targets []string, dir, baseline string, baselineKnown bool) (bool, string) {
	if len(targets) > 0 {
		if !baselineKnown || baseline == "" {
			return true, "the base directory is unknown, so this operation cannot be assumed to stay inside it"
		}
		for _, target := range targets {
			if !shellPathInside(target, baseline) {
				return true, fmt.Sprintf("%s is outside %s", target, baseline)
			}
		}
		return false, ""
	}
	// No path-like argument: the working directory is the only thing that can be
	// outside, and it is only a problem when both sides are known.
	if dir == "" || !baselineKnown || baseline == "" {
		return false, ""
	}
	if !shellPathInside(dir, baseline) {
		return true, fmt.Sprintf("the command runs in %s, which is outside %s", dir, baseline)
	}
	return false, ""
}

// shellPathInside reports whether path is baseline or below it, comparing whole
// path segments so that /project2 is not treated as living inside /project.
func shellPathInside(path, baseline string) bool {
	rel, err := filepath.Rel(baseline, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// normalizeShellArg statically expands one argument, or explains why it cannot.
func normalizeShellArg(arg string, cwdKnown bool, cwd string) (string, string) {
	if strings.Contains(arg, "`") {
		return "", "backtick command substitution is not expanded"
	}
	if strings.Contains(arg, "$(") {
		return "", "command substitution $(...) is not expanded"
	}
	expanded, reason := expandStaticShellVariables(arg, cwdKnown, cwd)
	if reason != "" {
		return "", reason
	}
	expanded, reason = expandHomeDirectory(expanded)
	if reason != "" {
		return "", reason
	}
	if reason := shellGlobReason(expanded); reason != "" {
		return "", reason
	}
	return expanded, ""
}

// expandStaticShellVariables replaces $NAME / ${NAME} using the allow-list.
func expandStaticShellVariables(arg string, cwdKnown bool, cwd string) (string, string) {
	if !strings.Contains(arg, "$") {
		return arg, ""
	}
	var out strings.Builder
	out.Grow(len(arg))
	for i := 0; i < len(arg); i++ {
		ch := arg[i]
		if ch != '$' {
			out.WriteByte(ch)
			continue
		}
		if i+1 >= len(arg) {
			return "", "trailing '$' has no static value"
		}
		if arg[i+1] == '{' {
			end := strings.IndexByte(arg[i+2:], '}')
			if end < 0 {
				return "", "unterminated ${...} has no static value"
			}
			value, reason := staticShellVariableValue(arg[i+2:i+2+end], cwd)
			if reason != "" {
				return "", reason
			}
			out.WriteString(value)
			i = i + 2 + end
			continue
		}
		j := i + 1
		for j < len(arg) && isShellNameByte(arg[j], j == i+1) {
			j++
		}
		if j == i+1 {
			return "", fmt.Sprintf("$%c is not a statically expandable variable", arg[i+1])
		}
		value, reason := staticShellVariableValue(arg[i+1:j], cwd)
		if reason != "" {
			return "", reason
		}
		out.WriteString(value)
		i = j - 1
	}
	return out.String(), ""
}

func staticShellVariableValue(name, cwd string) (string, string) {
	if name == "PWD" {
		if cwd == "" {
			return "", "$PWD needs a known working directory"
		}
		return cwd, ""
	}
	for _, allowed := range staticShellVariables {
		if name != allowed {
			continue
		}
		if value, ok := os.LookupEnv(name); ok && value != "" {
			return value, ""
		}
		return "", fmt.Sprintf("$%s has no static value in this environment", name)
	}
	return "", fmt.Sprintf("variable $%s is not statically expandable", name)
}

func isShellNameByte(ch byte, first bool) bool {
	switch {
	case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch == '_':
		return true
	case ch >= '0' && ch <= '9':
		return !first
	default:
		return false
	}
}

// expandHomeDirectory expands a leading `~`. `~user` is refused: resolving
// another account's home directory is not a static operation available here.
func expandHomeDirectory(arg string) (string, string) {
	if arg == "~" || strings.HasPrefix(arg, "~/") {
		home, ok := os.LookupEnv("HOME")
		if !ok || home == "" {
			return "", "~ has no static value in this environment"
		}
		if arg == "~" {
			return home, ""
		}
		return filepath.Join(home, arg[2:]), ""
	}
	if strings.HasPrefix(arg, "~") {
		return "", fmt.Sprintf("%q expands another user's home directory, which is not static", arg)
	}
	return arg, ""
}

// shellGlobReason refuses arguments whose value depends on expanding a pattern.
//
// The check is limited to path-like arguments (plus a bare `*`/`?`/`[..]` standing
// on its own) so an ordinary regular expression such as `grep -E 'a.*b'` stays
// usable: a regex is not a path and never becomes part of an approval key.
func shellGlobReason(arg string) string {
	if !strings.ContainsAny(arg, "*?[") {
		return ""
	}
	if !isPotentialPath(arg) && !isBareGlob(arg) {
		return ""
	}
	if looksLikeURL(arg) {
		// A URL is a static value; the shell does not glob across it.
		return ""
	}
	return fmt.Sprintf("glob pattern %q has no static value", arg)
}

func isBareGlob(arg string) bool {
	if arg == "" {
		return false
	}
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '*', '?', '[', ']', '.':
		default:
			return false
		}
	}
	return true
}

// isShellPathArg reports whether an argument is a filesystem path this parser
// should resolve against the working directory.
//
// A URL and a `host:/path` argument are values, not local paths: joining them to
// the working directory would invent a path nobody typed. They are also not
// glob-expanded, since the shell does not expand a pattern across a `://`.
func isShellPathArg(arg string) bool {
	if !isPotentialPath(arg) {
		return false
	}
	if looksLikeURL(arg) || looksLikeRemotePath(arg) {
		return false
	}
	return true
}

// resolveChangeDirectory returns the directory after a `cd`, or why it cannot be
// known statically.
func resolveChangeDirectory(expanded []string, cwdKnown bool, cwd string) (string, string) {
	args := expanded[1:]
	if len(args) == 0 {
		home, ok := os.LookupEnv("HOME")
		if !ok || home == "" {
			return "", "cd without an argument needs $HOME, which has no static value"
		}
		return filepath.ToSlash(filepath.Clean(home)), ""
	}
	if len(args) > 1 {
		return "", "cd with multiple arguments has no single static target"
	}
	arg := args[0]
	if arg == "-" {
		return "", "cd - has no static target"
	}
	if filepath.IsAbs(arg) {
		return filepath.ToSlash(filepath.Clean(arg)), ""
	}
	if !cwdKnown || cwd == "" {
		return "", fmt.Sprintf("cd %s needs a known working directory", arg)
	}
	return filepath.ToSlash(filepath.Clean(filepath.Join(cwd, arg))), ""
}

// resolveShellPath normalizes one path-like argument against the working
// directory: `.`/`..` folded, `//` collapsed, trailing separator dropped.
func resolveShellPath(arg, cwd string) string {
	if filepath.IsAbs(arg) {
		return filepath.ToSlash(filepath.Clean(arg))
	}
	if cwd != "" {
		return filepath.ToSlash(filepath.Clean(filepath.Join(cwd, arg)))
	}
	return filepath.ToSlash(filepath.Clean(arg))
}
