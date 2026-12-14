package relay

import (
	"strings"
	"testing"
)

// The hint is the only operator-facing text this feature produces when a screen
// cannot be shared, so its correctness is a product requirement, not wording
// polish: a macOS instruction shown for a Linux target sent an operator looking
// for a System Settings pane that does not exist on that machine (reported
// against a KDE/X11 node with no VNC server installed at all).
func TestScreenSharingHintIsPlatformSpecific(t *testing.T) {
	cases := []struct {
		goos     string
		must     []string
		mustNot  []string
		testCase string
	}{
		{
			goos:     "darwin",
			must:     []string{"System Settings", "Sharing", "Screen Sharing"},
			testCase: "macOS ships the server, so switching it on is the whole fix",
		},
		{
			goos:     "linux",
			must:     []string{"x11vnc", "install"},
			mustNot:  []string{"System Settings"},
			testCase: "Linux desktops usually have NO VNC server installed",
		},
		{
			goos:     "windows",
			must:     []string{"TightVNC"},
			mustNot:  []string{"System Settings"},
			testCase: "Windows ships no VNC server either",
		},
		{
			// Unknown target OS: name every platform's fix rather than assume the
			// macOS one, because a wrong-but-specific instruction is the defect.
			goos:     "",
			must:     []string{"System Settings", "x11vnc", "TightVNC"},
			testCase: "an unknown OS gets every platform named, not a guess",
		},
	}
	for _, tc := range cases {
		hint := ScreenSharingHint(tc.goos)
		if hint == "" {
			t.Fatalf("%s: empty hint", tc.testCase)
		}
		for _, want := range tc.must {
			if !strings.Contains(hint, want) {
				t.Errorf("%s: hint %q is missing %q", tc.testCase, hint, want)
			}
		}
		for _, unwanted := range tc.mustNot {
			if strings.Contains(hint, unwanted) {
				t.Errorf("%s: hint %q must not mention %q", tc.testCase, hint, unwanted)
			}
		}
	}
}

// A Linux hint must never be the macOS sentence with a suffix appended: the check
// above is per-platform, and this one pins the exact regression — the two texts
// have to differ, not merely both be non-empty.
func TestScreenSharingHintDiffersAcrossPlatforms(t *testing.T) {
	darwin, linux, windows := ScreenSharingHint("darwin"), ScreenSharingHint("linux"), ScreenSharingHint("windows")
	if darwin == linux || darwin == windows || linux == windows {
		t.Fatalf("platform hints collapsed into one text: darwin=%q linux=%q windows=%q", darwin, linux, windows)
	}
}

// Only the center's own machine has a knowable OS: the relay hello frame carries a
// version and capabilities, not an OS. Answering "darwin" for a remote node would
// recreate the bug, so an unknown node must answer "".
func TestNodeOSIsOnlyKnownForTheLocalNode(t *testing.T) {
	h := NewDesktopVNCHandler(nil, nil)
	h.SetLocalNode("center", DialLocalTCP)
	if got := h.nodeOS("center"); got == "" {
		t.Fatal("the local node's OS must be reported")
	}
	if got := h.nodeOS("remote-node"); got != "" {
		t.Fatalf("remote node OS = %q, want \"\" (unknown)", got)
	}
	// With no local node configured nothing is knowable, not even node "".
	bare := NewDesktopVNCHandler(nil, nil)
	if got := bare.nodeOS(""); got != "" {
		t.Fatalf("unconfigured handler reported OS %q, want \"\"", got)
	}
}
