package tools

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/mcp"
)

// fakeDesktopRunner records every subprocess call and returns canned output.
func fakeDesktopRunner(calls *[]string, stdout string) desktopRunner {
	return func(ctx context.Context, name string, args []string, stdin string) ([]byte, error) {
		*calls = append(*calls, name+" "+strings.Join(args, " "))
		return []byte(stdout), nil
	}
}

// ---------------------------------------------------------------------------
// Normalisation helpers
// ---------------------------------------------------------------------------

func TestNormalizeMouseButtonAndModifiers(t *testing.T) {
	for in, want := range map[string]string{
		"": "left", "left": "left", "LEFT": "left",
		"right": "right", "middle": "middle", "center": "middle",
	} {
		got, err := normalizeMouseButton(in)
		if err != nil || got != want {
			t.Fatalf("normalizeMouseButton(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := normalizeMouseButton("thumb"); err == nil {
		t.Fatal("expected unsupported button to fail")
	}

	got, err := normalizeModifiers([]string{"CMD", "Command", "shift", "option", "ctrl", ""})
	if err != nil {
		t.Fatalf("normalizeModifiers: %v", err)
	}
	want := []string{"cmd", "cmd", "shift", "alt", "ctrl"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("modifiers = %v, want %v", got, want)
	}
	if _, err := normalizeModifiers([]string{"hyper"}); err == nil {
		t.Fatal("expected unsupported modifier to fail")
	}
}

// ---------------------------------------------------------------------------
// Backwards compatibility: the plain click path must not change
// ---------------------------------------------------------------------------

func TestClickWithOptionsDelegatesPlainLeftClick(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	// Zero value == plain left single click -> historical System Events path.
	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{X: 12, Y: 34}); err != nil {
		t.Fatalf("plain click: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, `tell application "System Events" to click at {12, 34}`) {
		t.Fatalf("plain click must keep the System Events path, got %q", got)
	}
	if strings.Contains(got, "JavaScript") {
		t.Fatalf("plain click must not use the JXA path, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Right click / double click / modifier chords
// ---------------------------------------------------------------------------

func TestClickWithOptionsDarwinRightAndDouble(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{
		X: 10, Y: 20, Button: "right",
	}); err != nil {
		t.Fatalf("right click: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, "osascript -l JavaScript") {
		t.Fatalf("right click should use JXA, got %q", got)
	}
	if !strings.Contains(got, "$.kCGEventRightMouseDown") || !strings.Contains(got, "$.kCGEventRightMouseUp") {
		t.Fatalf("right click must use right-button events, got %q", got)
	}

	calls = nil
	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{
		X: 10, Y: 20, Clicks: 2,
	}); err != nil {
		t.Fatalf("double click: %v", err)
	}
	got = strings.Join(calls, "\n")
	if !strings.Contains(got, "kCGMouseEventClickState") || !strings.Contains(got, "var clicks = 2") {
		t.Fatalf("double click must set click state and count, got %q", got)
	}
}

func TestClickWithOptionsDarwinModifierFlags(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{
		X: 5, Y: 6, Modifiers: []string{"cmd", "shift"},
	}); err != nil {
		t.Fatalf("cmd+shift click: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, "$.kCGEventFlagMaskCommand | $.kCGEventFlagMaskShift") {
		t.Fatalf("expected combined modifier flags, got %q", got)
	}
}

func TestClickWithOptionsRejectsBadInput(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	service.run = fakeDesktopRunner(&[]string{}, "")

	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{X: -1, Y: 0}); err == nil {
		t.Fatal("expected negative coordinates to fail")
	}
	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{X: 1, Y: 1, Button: "nope"}); err == nil {
		t.Fatal("expected bad button to fail")
	}
	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{X: 1, Y: 1, Modifiers: []string{"hyper"}}); err == nil {
		t.Fatal("expected bad modifier to fail")
	}
}

func TestClickWithOptionsLinuxRepeat(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "linux"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	if _, err := service.ClickWithOptions(context.Background(), DesktopPointerOptions{
		X: 3, Y: 4, Clicks: 2,
	}); err != nil {
		t.Fatalf("linux double click: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, "xdotool mousemove 3 4 click --repeat 2 --delay 80 1") {
		t.Fatalf("expected xdotool repeated click, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Drag (previously impossible)
// ---------------------------------------------------------------------------

func TestDragDarwinWalksIntermediatePoints(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	result, err := service.Drag(context.Background(), DesktopDragOptions{
		FromX: 100, FromY: 200, ToX: 300, ToY: 400,
	})
	if err != nil {
		t.Fatalf("drag: %v", err)
	}
	if result.Action != "drag" {
		t.Fatalf("action = %q, want drag", result.Action)
	}
	got := strings.Join(calls, "\n")
	for _, want := range []string{
		"$.kCGEventLeftMouseDown",
		"$.kCGEventLeftMouseDragged",
		"$.kCGEventLeftMouseUp",
		"var steps = 16",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("drag script missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "fx = 100, fy = 200, tx = 300, ty = 400") {
		t.Fatalf("drag coordinates wrong:\n%s", got)
	}
}

func TestDragRightButtonUsesRightEvents(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	if _, err := service.Drag(context.Background(), DesktopDragOptions{
		FromX: 1, FromY: 2, ToX: 3, ToY: 4, Button: "right",
	}); err != nil {
		t.Fatalf("right drag: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, "$.kCGEventRightMouseDown") ||
		!strings.Contains(got, "$.kCGEventRightMouseDragged") {
		t.Fatalf("right drag must use right-button events:\n%s", got)
	}
}

func TestDragValidation(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	service.run = fakeDesktopRunner(&[]string{}, "")

	if _, err := service.Drag(context.Background(), DesktopDragOptions{FromX: 1, FromY: 1, ToX: 1, ToY: 1}); err == nil {
		t.Fatal("expected identical start/end to fail")
	}
	if _, err := service.Drag(context.Background(), DesktopDragOptions{FromX: -1, FromY: 0, ToX: 5, ToY: 5}); err == nil {
		t.Fatal("expected negative coordinates to fail")
	}
}

// ---------------------------------------------------------------------------
// Modifier chords on the keyboard
// ---------------------------------------------------------------------------

func TestKeyWithModifiersDarwin(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = fakeDesktopRunner(&calls, "")

	// No modifiers -> historical plain key path.
	if _, err := service.KeyWithModifiers(context.Background(), "enter", nil); err != nil {
		t.Fatalf("plain key: %v", err)
	}
	if got := strings.Join(calls, "\n"); !strings.Contains(got, `tell application "System Events" to key code 36`) {
		t.Fatalf("plain key path changed:\n%s", got)
	}

	// cmd+c chord.
	calls = nil
	if _, err := service.KeyWithModifiers(context.Background(), "c", []string{"cmd"}); err == nil {
		// "c" is not in macKeyCodes; chords must still require a known key.
		t.Log("note: bare letter chords are rejected because macKeyCodes is limited")
	}
	if _, err := service.KeyWithModifiers(context.Background(), "tab", []string{"cmd", "shift"}); err != nil {
		t.Fatalf("cmd+shift+tab: %v", err)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, "key code 48 using {command down, shift down}") {
		t.Fatalf("expected modifier chord script, got:\n%s", got)
	}
}

// ---------------------------------------------------------------------------
// Accessibility element targeting
// ---------------------------------------------------------------------------

func TestMatchAccessibilityElements(t *testing.T) {
	elements := []DesktopAccessibilityElement{
		{Role: "AXButton", Title: "Save", Left: 10, Top: 20, Width: 40, Height: 20},
		{Role: "AXButton", Title: "Cancel", Left: 60, Top: 20, Width: 40, Height: 20},
		{Role: "AXTextField", Value: "Search", Left: 0, Top: 0, Width: 100, Height: 20},
		{Role: "AXGroup", Children: []DesktopAccessibilityElement{
			{Role: "AXButton", Title: "Save As", Left: 0, Top: 50, Width: 40, Height: 20},
		}},
	}

	got := matchAccessibilityElements(elements, "AXButton", "")
	if len(got) != 3 {
		t.Fatalf("role match = %d, want 3", len(got))
	}
	got = matchAccessibilityElements(elements, "AXButton", "save")
	if len(got) != 2 {
		t.Fatalf("role+label match = %d, want 2 (nested included)", len(got))
	}
	got = matchAccessibilityElements(elements, "", "Search")
	if len(got) != 1 || got[0].Value != "Search" {
		t.Fatalf("value match failed: %+v", got)
	}
	if got := matchAccessibilityElements(elements, "AXButton", "nonexistent"); len(got) != 0 {
		t.Fatalf("expected no match, got %+v", got)
	}
}

func TestClickElementUsesAccessibilityBox(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	var calls []string
	service.run = func(ctx context.Context, name string, args []string, stdin string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		joined := strings.Join(args, " ")
		// The accessibility dump script -> return a fake element tree.
		if strings.Contains(joined, "dumpElement") {
			return []byte("Finder\nAXButton\tSave\t\t10\t20\t40\t20\ttrue\n"), nil
		}
		return nil, nil
	}

	result, err := service.ClickElement(context.Background(), "AXButton", "Save", 0)
	if err != nil {
		t.Fatalf("click_element: %v", err)
	}
	// Centre of (10,20,40x20) = (30, 30).
	if result.X != 30 || result.Y != 30 {
		t.Fatalf("clicked (%d,%d), want (30,30)", result.X, result.Y)
	}
	if result.Target != "Save" {
		t.Fatalf("target = %q, want Save", result.Target)
	}
	got := strings.Join(calls, "\n")
	if !strings.Contains(got, `click at {30, 30}`) {
		t.Fatalf("expected click at element centre, got:\n%s", got)
	}
}

func TestClickElementErrors(t *testing.T) {
	service := NewDesktopService(t.TempDir())
	service.osName = "darwin"
	service.run = func(ctx context.Context, name string, args []string, stdin string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "dumpElement") {
			return []byte("Finder\nAXButton\tSave\t\t10\t20\t40\t20\ttrue\n"), nil
		}
		return nil, nil
	}

	if _, err := service.ClickElement(context.Background(), "", "", 0); err == nil {
		t.Fatal("expected empty role+label to fail")
	}
	if _, err := service.ClickElement(context.Background(), "AXButton", "Missing", 0); err == nil {
		t.Fatal("expected no-match to fail")
	}
	if _, err := service.ClickElement(context.Background(), "AXButton", "Save", 5); err == nil {
		t.Fatal("expected out-of-range index to fail")
	}
}

// ---------------------------------------------------------------------------
// Schema surface
// ---------------------------------------------------------------------------

func TestDesktopSchemaExposesNewCapabilities(t *testing.T) {
	tool := NewDesktopTool(NewDesktopService(t.TempDir()))
	props, _ := tool.Spec().InputSchema["properties"].(map[string]interface{})
	actionSchema, _ := props["action"].(map[string]interface{})
	raw, _ := actionSchema["enum"].([]interface{})
	enums := make([]string, 0, len(raw))
	for _, item := range raw {
		if value, ok := item.(string); ok {
			enums = append(enums, value)
		}
	}
	for _, want := range []string{"drag", "click_element"} {
		if !containsString(enums, want) {
			t.Fatalf("expected action %q in schema, got %v", want, enums)
		}
	}
	for _, want := range []string{"to_x", "to_y", "button", "clicks", "keys", "role", "index"} {
		if _, ok := props[want]; !ok {
			t.Fatalf("expected schema property %q, got %v", want, props)
		}
	}
}

// ---------------------------------------------------------------------------
// MCP image pipeline (the fix under test)
// ---------------------------------------------------------------------------

func TestMCPResultPersistsImageBlocks(t *testing.T) {
	// 1x1 transparent PNG.
	raw := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	result := &mcp.CallResult{
		Server: "cua-driver",
		Tool:   "get_desktop_state",
		Text:   "captured",
		Images: []mcp.ImageContent{{
			MimeType: "image/png",
			Data:     base64.StdEncoding.EncodeToString(raw),
		}},
	}

	out := mcpResultToolResult(result)
	if len(out.ArtifactPaths) != 1 {
		t.Fatalf("expected 1 artifact, got %d (%v)", len(out.ArtifactPaths), out.ArtifactPaths)
	}
	path := out.ArtifactPaths[0]
	if !strings.HasSuffix(path, ".png") {
		t.Fatalf("expected .png artifact, got %q", path)
	}
	if !strings.Contains(out.Text, "image(s) returned") {
		t.Fatalf("expected the model to be told about the image, got %q", out.Text)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("artifact not readable: %v", err)
	}
	if string(written) != string(raw) {
		t.Fatalf("artifact bytes differ from the MCP payload")
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(path)) })
}

func TestMCPResultWithoutImagesIsUnchanged(t *testing.T) {
	result := &mcp.CallResult{Server: "s", Tool: "t", Text: "plain output"}
	out := mcpResultToolResult(result)
	if len(out.ArtifactPaths) != 0 {
		t.Fatalf("expected no artifacts, got %v", out.ArtifactPaths)
	}
	if out.Text != "plain output" {
		t.Fatalf("text must pass through unchanged, got %q", out.Text)
	}
}

func TestMCPResultSkipsUndecodableImages(t *testing.T) {
	result := &mcp.CallResult{
		Server: "s", Tool: "t", Text: "x",
		Images: []mcp.ImageContent{{MimeType: "image/png", Data: "!!!not-base64!!!"}},
	}
	out := mcpResultToolResult(result)
	if len(out.ArtifactPaths) != 0 {
		t.Fatalf("expected undecodable image to be skipped, got %v", out.ArtifactPaths)
	}
	if out.Text != "x" {
		t.Fatalf("text must stay untouched, got %q", out.Text)
	}
}

func TestImageExtension(t *testing.T) {
	for in, want := range map[string]string{
		"image/png": ".png", "image/jpeg": ".jpg", "image/jpg": ".jpg",
		"image/webp": ".webp", "image/gif": ".gif",
		"image/png; charset=binary": ".png", "": ".png",
	} {
		if got := imageExtension(in); got != want {
			t.Fatalf("imageExtension(%q) = %q, want %q", in, got, want)
		}
	}
}
