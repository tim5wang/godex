// godex-feature: desktop
// 桌面能力：本地截图、剪贴板、键盘鼠标与窗口检查。
// 入口：desktop 工具、desktop bundle
// 文档：docs/desktop-shell.md、README 核心特性
package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type desktopArgs struct {
	Action          string `json:"action"`
	X               int    `json:"x,omitempty"`
	Y               int    `json:"y,omitempty"`
	Text            string `json:"text,omitempty"`
	Key             string `json:"key,omitempty"`
	MaxResults      int    `json:"max_results,omitempty"`
	Amount          int    `json:"amount,omitempty"`
	ScreenshotAfter bool   `json:"screenshot_after,omitempty"`
	Lang            string `json:"lang,omitempty"`

	// Extended pointer/keyboard controls (drag, right/middle click, double
	// click, modifier chords, accessibility element targeting).
	ToX    int      `json:"to_x,omitempty"`
	ToY    int      `json:"to_y,omitempty"`
	Button string   `json:"button,omitempty"` // left | right | middle
	Clicks int      `json:"clicks,omitempty"` // 1 single, 2 double
	Keys   []string `json:"keys,omitempty"`   // modifiers: cmd|shift|alt|ctrl
	Role   string   `json:"role,omitempty"`   // accessibility role filter
	Index  int      `json:"index,omitempty"`  // nth accessibility match
}

type DesktopStatus struct {
	Supported           bool     `json:"supported"`
	OS                  string   `json:"os"`
	Backend             string   `json:"backend,omitempty"`
	Actions             []string `json:"actions,omitempty"`
	MissingDependencies []string `json:"missing_dependencies,omitempty"`
	OCRLanguages        []string `json:"ocr_languages,omitempty"`
	Message             string   `json:"message,omitempty"`
}

type DesktopScreenshotResult struct {
	ArtifactPath               string    `json:"artifact_path"`
	Kind                       string    `json:"kind"`
	CreatedAt                  time.Time `json:"created_at"`
	AutoAttachInSupportedReply bool      `json:"auto_attach_in_supported_replies,omitempty"`
}

type DesktopActionResult struct {
	Status     string                   `json:"status"`
	Action     string                   `json:"action"`
	X          int                      `json:"x,omitempty"`
	Y          int                      `json:"y,omitempty"`
	Target     string                   `json:"target,omitempty"`
	Amount     int                      `json:"amount,omitempty"`
	Screenshot *DesktopScreenshotResult `json:"screenshot,omitempty"`
}

type DesktopClipboardResult struct {
	Text string `json:"text,omitempty"`
}

type DesktopWindow struct {
	App   string `json:"app"`
	Title string `json:"title,omitempty"`
}

type DesktopWindowsResult struct {
	Windows []DesktopWindow `json:"windows"`
}

type DesktopOCRWord struct {
	Text       string  `json:"text"`
	Left       int     `json:"left"`
	Top        int     `json:"top"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Confidence float64 `json:"confidence,omitempty"`
	LineKey    string  `json:"line_key,omitempty"`
}

type DesktopOCRLine struct {
	Text       string           `json:"text"`
	Left       int              `json:"left"`
	Top        int              `json:"top"`
	Width      int              `json:"width"`
	Height     int              `json:"height"`
	Words      []DesktopOCRWord `json:"words,omitempty"`
	Confidence float64          `json:"confidence,omitempty"`
}

type DesktopOCRResult struct {
	Screenshot DesktopScreenshotResult `json:"screenshot"`
	Engine     string                  `json:"engine"`
	Words      []DesktopOCRWord        `json:"words"`
	Lines      []DesktopOCRLine        `json:"lines"`
}

type DesktopTextMatch struct {
	Text       string  `json:"text"`
	Left       int     `json:"left"`
	Top        int     `json:"top"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	CenterX    int     `json:"center_x"`
	CenterY    int     `json:"center_y"`
	Confidence float64 `json:"confidence,omitempty"`
}

type DesktopFindTextResult struct {
	Query      string                  `json:"query"`
	Screenshot DesktopScreenshotResult `json:"screenshot"`
	Matches    []DesktopTextMatch      `json:"matches"`
}

type desktopRunner func(ctx context.Context, name string, args []string, stdin string) ([]byte, error)
type desktopLookPath func(name string) (string, error)

type DesktopService struct {
	tempDir  string
	osName   string
	now      func() time.Time
	run      desktopRunner
	lookPath desktopLookPath

	mu         sync.Mutex
	ocrBackend OCRBackend
}

func NewDesktopService(tempDir string) *DesktopService {
	service := &DesktopService{
		tempDir:  tempDir,
		osName:   runtime.GOOS,
		now:      time.Now,
		lookPath: exec.LookPath,
	}
	service.run = defaultDesktopRunner
	return service
}

func NewDesktopTool(service *DesktopService) Tool {
	return NewTypedTool(NewToolSpec("desktop", "Zero-dependency local desktop automation (built-in fallback). status, screenshot, list_windows, click, drag, click_element, type_text, key, scroll, activate_window, clipboard_get, clipboard_set, ocr, find_text, click_text, dump_accessibility, and ocr_backend. click supports button/clicks/keys for right-click, double-click and modifier chords; drag moves the pointer between two points; click_element targets a macOS accessibility element by role and label (no OCR, no vision) and falls back to click_text elsewhere. Prefer browser automation for web pages; use desktop only for OS dialogs, native apps, file pickers, and cross-window workflows. If a richer computer-use MCP driver is configured (for example a cua-driver MCP server exposing get_window_state, element tokens, background input, and video capture), prefer that driver for element-addressed or background work, and keep this built-in tool as the fallback for machines without an external driver installed.", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{
				"type":        "string",
				"description": "status | screenshot | list_windows | click | drag | click_element | type_text | key | scroll | activate_window | clipboard_get | clipboard_set | ocr | find_text | click_text | dump_accessibility | ocr_backend",
				"enum":        []string{"status", "screenshot", "list_windows", "click", "drag", "click_element", "type_text", "key", "scroll", "activate_window", "clipboard_get", "clipboard_set", "ocr", "find_text", "click_text", "dump_accessibility", "ocr_backend"},
			},
			"x": map[string]interface{}{
				"type":        "integer",
				"description": "Screen x coordinate for click",
			},
			"y": map[string]interface{}{
				"type":        "integer",
				"description": "Screen y coordinate for click",
			},
			"text": map[string]interface{}{
				"type":        "string",
				"description": "Text to type, set on the clipboard, find on screen, click by OCR text, or the app/window name for activate_window",
			},
			"key": map[string]interface{}{
				"type":        "string",
				"description": "Named key to press. Supported names include enter, tab, escape, space, delete, left, right, up, down, home, end.",
			},
			"amount": map[string]interface{}{
				"type":        "integer",
				"description": "Scroll amount in wheel ticks: positive scrolls up, negative scrolls down (default 1).",
			},
			"screenshot_after": map[string]interface{}{
				"type":        "boolean",
				"description": "Take a screenshot after the action and attach it, so you can verify the action took effect. Default false.",
			},
			"lang": map[string]interface{}{
				"type":        "string",
				"description": "OCR language pack for tesseract (e.g. eng, chi_sim, chi_tra). Check the status action's ocr_languages for what is installed.",
			},
			"max_results": map[string]interface{}{
				"type":        "integer",
				"description": "Maximum OCR text matches to return. Defaults to 10.",
			},
			"to_x": map[string]interface{}{
				"type":        "integer",
				"description": "Drag destination x coordinate (action=drag).",
			},
			"to_y": map[string]interface{}{
				"type":        "integer",
				"description": "Drag destination y coordinate (action=drag).",
			},
			"button": map[string]interface{}{
				"type":        "string",
				"description": "Mouse button for click/drag: left (default), right, middle.",
				"enum":        []string{"left", "right", "middle"},
			},
			"clicks": map[string]interface{}{
				"type":        "integer",
				"description": "Number of clicks: 1 single (default), 2 double, 3 triple.",
			},
			"keys": map[string]interface{}{
				"type":        "array",
				"description": "Modifier keys held during click/key/drag: cmd, shift, alt, ctrl.",
				"items":       map[string]string{"type": "string"},
			},
			"role": map[string]interface{}{
				"type":        "string",
				"description": "Accessibility role filter for click_element (e.g. AXButton). Empty matches any role.",
			},
			"index": map[string]interface{}{
				"type":        "integer",
				"description": "Zero-based index of the accessibility match to click. Defaults to 0.",
			},
		},
		"required": []string{"action"},
	}, nil), func(ctx context.Context, args desktopArgs) (ToolResult, error) {
		if service == nil {
			return ToolResult{}, fmt.Errorf("desktop service is unavailable")
		}
		action := strings.TrimSpace(args.Action)
		var (
			payload any
			err     error
		)
		switch action {
		case "status":
			payload = service.Status()
		case "screenshot":
			payload, err = service.Screenshot(ctx)
		case "list_windows":
			payload, err = service.ListWindows(ctx)
		case "click":
			payload, err = service.ClickWithOptions(ctx, DesktopPointerOptions{
				X: args.X, Y: args.Y, Button: args.Button,
				Clicks: args.Clicks, Modifiers: args.Keys,
			})
		case "drag":
			payload, err = service.Drag(ctx, DesktopDragOptions{
				FromX: args.X, FromY: args.Y, ToX: args.ToX, ToY: args.ToY,
				Button: args.Button, Modifiers: args.Keys,
			})
		case "click_element":
			payload, err = service.ClickElement(ctx, args.Role, args.Text, args.Index)
		case "type_text":
			payload, err = service.TypeText(ctx, args.Text)
		case "key":
			payload, err = service.KeyWithModifiers(ctx, args.Key, args.Keys)
		case "scroll":
			payload, err = service.Scroll(ctx, args.Amount)
		case "activate_window":
			payload, err = service.ActivateWindow(ctx, args.Text)
		case "clipboard_get":
			payload, err = service.GetClipboard(ctx)
		case "clipboard_set":
			payload, err = service.SetClipboard(ctx, args.Text)
		case "ocr":
			payload, err = service.OCRWithLang(ctx, args.Lang)
		case "find_text":
			payload, err = service.FindTextWithLang(ctx, args.Text, args.MaxResults, args.Lang)
		case "click_text":
			payload, err = service.ClickTextWithLang(ctx, args.Text, args.Lang)
		case "dump_accessibility":
			payload, err = service.DumpAccessibility(ctx)
		case "ocr_backend":
			payload = map[string]string{"backend": service.OCRBackendName()}
		default:
			return ToolResult{}, fmt.Errorf("unknown desktop action %q", action)
		}
		if err != nil {
			return ToolResult{}, err
		}
		// Optional screenshot-after: capture the screen post-action so the
		// model can verify the action took effect.
		if args.ScreenshotAfter {
			if actionResult, ok := payload.(DesktopActionResult); ok && actionResult.Screenshot == nil {
				if shot, shotErr := service.Screenshot(ctx); shotErr == nil {
					actionResult.Screenshot = &shot
					payload = actionResult
				}
			}
		}
		result := ToolResult{Structured: payload}
		if screenshot, ok := payload.(DesktopScreenshotResult); ok && strings.TrimSpace(screenshot.ArtifactPath) != "" {
			result.ArtifactPaths = []string{strings.TrimSpace(screenshot.ArtifactPath)}
		}
		if ocr, ok := payload.(DesktopOCRResult); ok && strings.TrimSpace(ocr.Screenshot.ArtifactPath) != "" {
			result.ArtifactPaths = []string{strings.TrimSpace(ocr.Screenshot.ArtifactPath)}
		}
		if found, ok := payload.(DesktopFindTextResult); ok && strings.TrimSpace(found.Screenshot.ArtifactPath) != "" {
			result.ArtifactPaths = []string{strings.TrimSpace(found.Screenshot.ArtifactPath)}
		}
		if actionResult, ok := payload.(DesktopActionResult); ok && actionResult.Screenshot != nil && strings.TrimSpace(actionResult.Screenshot.ArtifactPath) != "" {
			result.ArtifactPaths = append(result.ArtifactPaths, strings.TrimSpace(actionResult.Screenshot.ArtifactPath))
		}
		return result, nil
	})
}

func (s *DesktopService) Status() DesktopStatus {
	osName := s.currentOS()
	status := DesktopStatus{
		Supported: true,
		OS:        osName,
		Actions:   []string{"status", "screenshot", "list_windows", "click", "drag", "click_element", "type_text", "key", "clipboard_get", "clipboard_set", "ocr", "find_text", "click_text", "scroll", "activate_window"},
	}
	status.OCRLanguages = s.ensureOCRBackend().Languages()
	switch osName {
	case "darwin":
		status.Backend = "macos-system-commands+tesseract"
		status.MissingDependencies = s.missingGroups([][]string{{"screencapture"}, {"osascript"}, {"pbpaste"}, {"pbcopy"}, {"tesseract"}})
	case "linux":
		status.Backend = "linux-cli+tesseract"
		status.MissingDependencies = s.missingGroups([][]string{{"xdotool"}, {"gnome-screenshot", "scrot", "import"}, {"wl-copy", "xclip", "xsel"}, {"wl-paste", "xclip", "xsel"}, {"tesseract"}})
		if len(status.MissingDependencies) > 0 {
			status.Message = "Install xdotool, a screenshot CLI, clipboard CLI, and tesseract for full desktop automation."
		}
	case "windows":
		status.Backend = "windows-powershell+tesseract"
		status.MissingDependencies = s.missingGroups([][]string{{"powershell.exe", "powershell", "pwsh"}, {"tesseract"}})
	default:
		status.Supported = false
		status.Backend = ""
		status.Actions = nil
		status.Message = "desktop automation v1 supports macOS, Linux, and Windows"
	}
	return status
}

// OCRBackendName returns the active OCR backend name (tesseract | rapidocr),
// for the status report.
func (s *DesktopService) OCRBackendName() string {
	return s.ensureOCRBackend().Name()
}

func (s *DesktopService) Screenshot(ctx context.Context) (DesktopScreenshotResult, error) {
	dir := filepath.Join(s.effectiveTempDir(), "desktop", "screenshots")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return DesktopScreenshotResult{}, err
	}
	now := s.now()
	path := filepath.Join(dir, "desktop-"+now.Format("20060102-150405.000000000")+".png")
	switch s.currentOS() {
	case "darwin":
		if _, err := s.run(ctx, "screencapture", []string{"-x", path}, ""); err != nil {
			return DesktopScreenshotResult{}, fmt.Errorf("capture macOS desktop screenshot: %w", err)
		}
	case "linux":
		if err := s.linuxScreenshot(ctx, path); err != nil {
			return DesktopScreenshotResult{}, err
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsScreenshotScript(path), ""); err != nil {
			return DesktopScreenshotResult{}, fmt.Errorf("capture Windows desktop screenshot: %w", err)
		}
	default:
		return DesktopScreenshotResult{}, s.unsupported()
	}
	return DesktopScreenshotResult{
		ArtifactPath:               path,
		Kind:                       "image",
		CreatedAt:                  now,
		AutoAttachInSupportedReply: true,
	}, nil
}

// DesktopPointerOptions describes one pointer action. The zero value is a
// plain left single click, which keeps every existing caller behaviour intact.
type DesktopPointerOptions struct {
	X         int
	Y         int
	Button    string   // left | right | middle
	Clicks    int      // 1 single, 2 double, 3 triple
	Modifiers []string // cmd | shift | alt | ctrl
}

// DesktopDragOptions describes a press-move-release gesture between two points.
type DesktopDragOptions struct {
	FromX     int
	FromY     int
	ToX       int
	ToY       int
	Button    string
	Modifiers []string
}

func normalizeMouseButton(button string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return "left", nil
	case "right":
		return "right", nil
	case "middle", "center":
		return "middle", nil
	default:
		return "", fmt.Errorf("unsupported mouse button %q (left|right|middle)", button)
	}
}

func normalizedClickCount(clicks int) int {
	if clicks <= 0 {
		return 1
	}
	if clicks > 3 {
		return 3
	}
	return clicks
}

// normalizeModifiers validates and lowercases modifier names.
func normalizeModifiers(modifiers []string) ([]string, error) {
	out := make([]string, 0, len(modifiers))
	for _, m := range modifiers {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "":
			continue
		case "cmd", "command", "meta":
			out = append(out, "cmd")
		case "shift":
			out = append(out, "shift")
		case "alt", "option", "opt":
			out = append(out, "alt")
		case "ctrl", "control":
			out = append(out, "ctrl")
		default:
			return nil, fmt.Errorf("unsupported modifier %q (cmd|shift|alt|ctrl)", m)
		}
	}
	return out, nil
}

// isPlainLeftClick reports whether the options reduce to the original simple
// click path (System Events / xdotool / mouse_event), so the historical code
// path and its exact command output are preserved.
func (o DesktopPointerOptions) isPlainLeftClick() bool {
	button, _ := normalizeMouseButton(o.Button)
	return button == "left" && normalizedClickCount(o.Clicks) == 1 && len(o.Modifiers) == 0
}

// ClickWithOptions performs a click with button, click-count and modifier
// support. The simple case delegates to Click so existing behaviour and tests
// are untouched; anything richer goes through a CoreGraphics JXA script on
// macOS, xdotool on Linux, and user32 on Windows.
func (s *DesktopService) ClickWithOptions(ctx context.Context, opts DesktopPointerOptions) (DesktopActionResult, error) {
	if opts.X < 0 || opts.Y < 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop click requires non-negative x/y coordinates")
	}
	button, err := normalizeMouseButton(opts.Button)
	if err != nil {
		return DesktopActionResult{}, err
	}
	modifiers, err := normalizeModifiers(opts.Modifiers)
	if err != nil {
		return DesktopActionResult{}, err
	}
	clicks := normalizedClickCount(opts.Clicks)
	if button == "left" && clicks == 1 && len(modifiers) == 0 {
		return s.Click(ctx, opts.X, opts.Y)
	}

	switch s.currentOS() {
	case "darwin":
		script := macClickJXA(opts.X, opts.Y, button, clicks, modifiers)
		if _, err := s.run(ctx, "osascript", []string{"-l", "JavaScript", "-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop click failed: %w", err)
		}
	case "linux":
		btn := "1"
		switch button {
		case "right":
			btn = "3"
		case "middle":
			btn = "2"
		}
		args := []string{"mousemove", strconv.Itoa(opts.X), strconv.Itoa(opts.Y)}
		if repeat := clicks; repeat > 1 {
			args = append(args, "click", "--repeat", strconv.Itoa(repeat), "--delay", "80", btn)
		} else {
			args = append(args, "click", btn)
		}
		if _, err := s.run(ctx, "xdotool", args, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop click failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsClickOptionsScript(opts.X, opts.Y, button, clicks), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop click failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "click", X: opts.X, Y: opts.Y}, nil
}

// Drag presses at (FromX,FromY), moves to (ToX,ToY) and releases. This is the
// capability the original implementation lacked entirely: dragging a file,
// a scrollbar, a selection or a window was impossible.
func (s *DesktopService) Drag(ctx context.Context, opts DesktopDragOptions) (DesktopActionResult, error) {
	if opts.FromX < 0 || opts.FromY < 0 || opts.ToX < 0 || opts.ToY < 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop drag requires non-negative coordinates")
	}
	if opts.FromX == opts.ToX && opts.FromY == opts.ToY {
		return DesktopActionResult{}, fmt.Errorf("desktop drag requires distinct start and end points")
	}
	button, err := normalizeMouseButton(opts.Button)
	if err != nil {
		return DesktopActionResult{}, err
	}
	modifiers, err := normalizeModifiers(opts.Modifiers)
	if err != nil {
		return DesktopActionResult{}, err
	}

	switch s.currentOS() {
	case "darwin":
		script := macDragJXA(opts.FromX, opts.FromY, opts.ToX, opts.ToY, button, modifiers)
		if _, err := s.run(ctx, "osascript", []string{"-l", "JavaScript", "-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop drag failed: %w", err)
		}
	case "linux":
		if _, err := s.run(ctx, "xdotool", []string{
			"mousemove", strconv.Itoa(opts.FromX), strconv.Itoa(opts.FromY),
			"mousedown", "1",
			"mousemove", strconv.Itoa(opts.ToX), strconv.Itoa(opts.ToY),
			"mouseup", "1",
		}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop drag failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsDragScript(opts.FromX, opts.FromY, opts.ToX, opts.ToY), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop drag failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{
		Status: "ok", Action: "drag",
		X: opts.FromX, Y: opts.FromY,
	}, nil
}

// KeyWithModifiers presses key while holding modifiers (e.g. cmd+c). With no
// modifiers it delegates to Key, preserving the original behaviour.
func (s *DesktopService) KeyWithModifiers(ctx context.Context, key string, modifiers []string) (DesktopActionResult, error) {
	normalized, err := normalizeModifiers(modifiers)
	if err != nil {
		return DesktopActionResult{}, err
	}
	if len(normalized) == 0 {
		return s.Key(ctx, key)
	}
	keyName := strings.ToLower(strings.TrimSpace(key))
	switch s.currentOS() {
	case "darwin":
		code, ok := macKeyCodes[keyName]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported macOS desktop key %q", key)
		}
		script := fmt.Sprintf(`tell application "System Events" to key code %d using {%s}`,
			code, strings.Join(macModifierNames(normalized), ", "))
		if _, err := s.run(ctx, "osascript", []string{"-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop key with modifiers failed: %w", err)
		}
	case "linux":
		name, ok := linuxKeyNames[keyName]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported Linux desktop key %q", key)
		}
		parts := append(linuxModifierNames(normalized), name)
		if _, err := s.run(ctx, "xdotool", []string{"key", strings.Join(parts, "+")}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop key with modifiers failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		name, ok := windowsKeyNames[keyName]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported Windows desktop key %q", key)
		}
		prefixes := windowsModifierPrefixes(normalized)
		if err := s.windowsPowerShell(ctx, windowsSendKeysScript(prefixes+name), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop key with modifiers failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "key"}, nil
}

// ClickElement clicks an accessibility element matched by role and/or label.
// This is the element-addressing path: the model names a control instead of
// guessing pixel coordinates. macOS uses the accessibility tree; other
// platforms fall back to OCR text matching.
func (s *DesktopService) ClickElement(ctx context.Context, role, label string, index int) (DesktopActionResult, error) {
	label = strings.TrimSpace(label)
	role = strings.TrimSpace(role)
	if label == "" && role == "" {
		return DesktopActionResult{}, fmt.Errorf("desktop click_element requires a role or label")
	}
	if index < 0 {
		index = 0
	}

	if s.currentOS() != "darwin" {
		if label == "" {
			return DesktopActionResult{}, fmt.Errorf("desktop click_element without a label is only supported on macOS (accessibility tree)")
		}
		result, err := s.ClickText(ctx, label)
		if err != nil {
			return DesktopActionResult{}, err
		}
		result.Action = "click_element"
		result.Target = label
		return result, nil
	}

	dump, err := s.DumpAccessibility(ctx)
	if err != nil {
		return DesktopActionResult{}, err
	}
	matches := matchAccessibilityElements(dump.Elements, role, label)
	if len(matches) == 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop click_element found no element matching role=%q label=%q", role, label)
	}
	if index >= len(matches) {
		return DesktopActionResult{}, fmt.Errorf("desktop click_element index %d out of range (%d match(es))", index, len(matches))
	}
	target := matches[index]
	x := target.Left + target.Width/2
	y := target.Top + target.Height/2
	if target.Width <= 0 || target.Height <= 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop click_element matched %q but it has no clickable box", label)
	}
	if _, err := s.Click(ctx, x, y); err != nil {
		return DesktopActionResult{}, err
	}
	return DesktopActionResult{
		Status: "ok", Action: "click_element",
		X: x, Y: y, Target: accessibilityElementLabel(target),
	}, nil
}

// matchAccessibilityElements filters elements by role (case-insensitive) and
// label (matched against title and value, case-insensitive substring).
func matchAccessibilityElements(elements []DesktopAccessibilityElement, role, label string) []DesktopAccessibilityElement {
	matches := make([]DesktopAccessibilityElement, 0)
	var walk func([]DesktopAccessibilityElement)
	walk = func(items []DesktopAccessibilityElement) {
		for _, el := range items {
			roleOK := role == "" || strings.EqualFold(strings.TrimSpace(el.Role), role)
			labelOK := label == "" ||
				strings.Contains(strings.ToLower(el.Title), strings.ToLower(label)) ||
				strings.Contains(strings.ToLower(el.Value), strings.ToLower(label))
			if roleOK && labelOK {
				matches = append(matches, el)
			}
			walk(el.Children)
		}
	}
	walk(elements)
	return matches
}

func accessibilityElementLabel(el DesktopAccessibilityElement) string {
	if label := strings.TrimSpace(el.Title); label != "" {
		return label
	}
	if value := strings.TrimSpace(el.Value); value != "" {
		return value
	}
	return el.Role
}

func macModifierNames(modifiers []string) []string {
	names := make([]string, 0, len(modifiers))
	for _, m := range modifiers {
		switch m {
		case "cmd":
			names = append(names, "command down")
		case "shift":
			names = append(names, "shift down")
		case "alt":
			names = append(names, "option down")
		case "ctrl":
			names = append(names, "control down")
		}
	}
	return names
}

func linuxModifierNames(modifiers []string) []string {
	names := make([]string, 0, len(modifiers))
	for _, m := range modifiers {
		switch m {
		case "cmd":
			names = append(names, "super")
		case "shift":
			names = append(names, "shift")
		case "alt":
			names = append(names, "alt")
		case "ctrl":
			names = append(names, "ctrl")
		}
	}
	return names
}

func windowsModifierPrefixes(modifiers []string) string {
	out := ""
	for _, m := range modifiers {
		switch m {
		case "cmd":
			out += "^"
		case "shift":
			out += "+"
		case "alt":
			out += "%"
		case "ctrl":
			out += "^"
		}
	}
	return out
}

func (s *DesktopService) Click(ctx context.Context, x, y int) (DesktopActionResult, error) {
	if x < 0 || y < 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop click requires non-negative x/y coordinates")
	}
	switch s.currentOS() {
	case "darwin":
		script := fmt.Sprintf(`tell application "System Events" to click at {%d, %d}`, x, y)
		if _, err := s.run(ctx, "osascript", []string{"-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop click failed: %w", err)
		}
	case "linux":
		if _, err := s.run(ctx, "xdotool", []string{"mousemove", fmt.Sprint(x), fmt.Sprint(y), "click", "1"}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop click failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsClickScript(x, y), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop click failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "click"}, nil
}

func (s *DesktopService) TypeText(ctx context.Context, text string) (DesktopActionResult, error) {
	if text == "" {
		return DesktopActionResult{}, fmt.Errorf("desktop type_text requires text")
	}
	switch s.currentOS() {
	case "darwin":
		script := `tell application "System Events" to keystroke ` + appleScriptString(text)
		if _, err := s.run(ctx, "osascript", []string{"-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop type_text failed: %w", err)
		}
	case "linux":
		if _, err := s.run(ctx, "xdotool", []string{"type", "--", text}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop type_text failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsSendKeysScript(escapeWindowsSendKeys(text)), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop type_text failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "type_text"}, nil
}

func (s *DesktopService) Key(ctx context.Context, key string) (DesktopActionResult, error) {
	normalized := strings.ToLower(strings.TrimSpace(key))
	switch s.currentOS() {
	case "darwin":
		code, ok := macKeyCodes[normalized]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported macOS desktop key %q", key)
		}
		script := fmt.Sprintf(`tell application "System Events" to key code %d`, code)
		if _, err := s.run(ctx, "osascript", []string{"-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop key failed: %w", err)
		}
	case "linux":
		name, ok := linuxKeyNames[normalized]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported Linux desktop key %q", key)
		}
		if _, err := s.run(ctx, "xdotool", []string{"key", name}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop key failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		name, ok := windowsKeyNames[normalized]
		if !ok {
			return DesktopActionResult{}, fmt.Errorf("unsupported Windows desktop key %q", key)
		}
		if err := s.windowsPowerShell(ctx, windowsSendKeysScript(name), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop key failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "key"}, nil
}

// Scroll rotates the mouse wheel. amount > 0 scrolls up (content moves down),
// amount < 0 scrolls down; each unit is one wheel tick.
func (s *DesktopService) Scroll(ctx context.Context, amount int) (DesktopActionResult, error) {
	if amount == 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop scroll requires a non-zero amount")
	}
	switch s.currentOS() {
	case "darwin":
		script := macScrollJXA(amount)
		if _, err := s.run(ctx, "osascript", []string{"-l", "JavaScript", "-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop scroll failed: %w", err)
		}
	case "linux":
		// xdotool click 4 = wheel up, click 5 = wheel down.
		button := "4"
		repeat := amount
		if amount < 0 {
			button = "5"
			repeat = -amount
		}
		if repeat > 100 {
			repeat = 100
		}
		if _, err := s.run(ctx, "xdotool", []string{"click", "--repeat", fmt.Sprint(repeat), button}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop scroll failed; install xdotool and ensure an X11 session is available: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsScrollScript(amount), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop scroll failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "scroll", Amount: amount}, nil
}

// ActivateWindow brings a window to the foreground. name is matched against
// the app/process name on macOS and Windows, and the window title on Linux.
func (s *DesktopService) ActivateWindow(ctx context.Context, name string) (DesktopActionResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return DesktopActionResult{}, fmt.Errorf("desktop activate_window requires a window or app name")
	}
	switch s.currentOS() {
	case "darwin":
		script := fmt.Sprintf(`tell application "System Events"
	set frontmost of first process whose name contains %s to true
end tell`, appleScriptString(name))
		if _, err := s.run(ctx, "osascript", []string{"-e", script}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("macOS desktop activate_window failed: %w", err)
		}
	case "linux":
		if _, err := s.run(ctx, "wmctrl", []string{"-a", name}, ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Linux desktop activate_window failed; install wmctrl and ensure an EWMH-compatible window manager: %w", err)
		}
	case "windows":
		if err := s.windowsPowerShell(ctx, windowsActivateWindowScript(name), ""); err != nil {
			return DesktopActionResult{}, fmt.Errorf("Windows desktop activate_window failed: %w", err)
		}
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	return DesktopActionResult{Status: "ok", Action: "activate_window", Target: name}, nil
}

func (s *DesktopService) GetClipboard(ctx context.Context) (DesktopClipboardResult, error) {
	var (
		out []byte
		err error
	)
	switch s.currentOS() {
	case "darwin":
		out, err = s.run(ctx, "pbpaste", nil, "")
	case "linux":
		out, err = s.linuxClipboardGet(ctx)
	case "windows":
		out, err = s.windowsPowerShellOutput(ctx, "Get-Clipboard -Raw")
	default:
		return DesktopClipboardResult{}, s.unsupported()
	}
	if err != nil {
		return DesktopClipboardResult{}, fmt.Errorf("get desktop clipboard: %w", err)
	}
	return DesktopClipboardResult{Text: string(out)}, nil
}

func (s *DesktopService) SetClipboard(ctx context.Context, text string) (DesktopActionResult, error) {
	var err error
	switch s.currentOS() {
	case "darwin":
		_, err = s.run(ctx, "pbcopy", nil, text)
	case "linux":
		err = s.linuxClipboardSet(ctx, text)
	case "windows":
		err = s.windowsPowerShell(ctx, "Set-Clipboard -Value ([Console]::In.ReadToEnd())", text)
	default:
		return DesktopActionResult{}, s.unsupported()
	}
	if err != nil {
		return DesktopActionResult{}, fmt.Errorf("set desktop clipboard: %w", err)
	}
	return DesktopActionResult{Status: "ok", Action: "clipboard_set"}, nil
}

func (s *DesktopService) ListWindows(ctx context.Context) (DesktopWindowsResult, error) {
	var (
		out []byte
		err error
	)
	switch s.currentOS() {
	case "darwin":
		script := `
tell application "System Events"
	set output to ""
	repeat with proc in (application processes whose background only is false)
		set procName to name of proc
		repeat with win in windows of proc
			set output to output & procName & tab & (name of win as text) & linefeed
		end repeat
	end repeat
	return output
end tell`
		out, err = s.run(ctx, "osascript", []string{"-e", script}, "")
	case "linux":
		out, err = s.run(ctx, "wmctrl", []string{"-l"}, "")
		if err == nil {
			return DesktopWindowsResult{Windows: parseLinuxWindows(string(out))}, nil
		}
		return DesktopWindowsResult{}, fmt.Errorf("list Linux desktop windows failed; install wmctrl: %w", err)
	case "windows":
		out, err = s.windowsPowerShellOutput(ctx, `Get-Process | Where-Object { $_.MainWindowTitle } | ForEach-Object { "$($_.ProcessName)`+"`t"+`$($_.MainWindowTitle)" }`)
	default:
		return DesktopWindowsResult{}, s.unsupported()
	}
	if err != nil {
		return DesktopWindowsResult{}, fmt.Errorf("list desktop windows: %w", err)
	}
	return DesktopWindowsResult{Windows: parseDesktopWindows(string(out))}, nil
}

func (s *DesktopService) OCR(ctx context.Context) (DesktopOCRResult, error) {
	return s.OCRWithLang(ctx, "")
}

func (s *DesktopService) OCRWithLang(ctx context.Context, lang string) (DesktopOCRResult, error) {
	screenshot, err := s.Screenshot(ctx)
	if err != nil {
		return DesktopOCRResult{}, err
	}
	backend := s.ensureOCRBackend()
	words, err := backend.OCR(ctx, screenshot.ArtifactPath, lang)
	if err != nil {
		return DesktopOCRResult{}, err
	}
	return DesktopOCRResult{
		Screenshot: screenshot,
		Engine:     backend.Name() + "-tsv" + tesseractLangSuffix(lang),
		Words:      words,
		Lines:      buildOCRLines(words),
	}, nil
}

func (s *DesktopService) FindText(ctx context.Context, query string, maxResults int) (DesktopFindTextResult, error) {
	return s.FindTextWithLang(ctx, query, maxResults, "")
}

func (s *DesktopService) FindTextWithLang(ctx context.Context, query string, maxResults int, lang string) (DesktopFindTextResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return DesktopFindTextResult{}, fmt.Errorf("desktop find_text requires text")
	}
	ocr, err := s.OCRWithLang(ctx, lang)
	if err != nil {
		return DesktopFindTextResult{}, err
	}
	return DesktopFindTextResult{
		Query:      query,
		Screenshot: ocr.Screenshot,
		Matches:    findOCRTextMatches(ocr.Lines, ocr.Words, query, boundedDesktopMaxResults(maxResults)),
	}, nil
}

func (s *DesktopService) ClickText(ctx context.Context, query string) (DesktopActionResult, error) {
	return s.ClickTextWithLang(ctx, query, "")
}

func (s *DesktopService) ClickTextWithLang(ctx context.Context, query, lang string) (DesktopActionResult, error) {
	found, err := s.FindTextWithLang(ctx, query, 1, lang)
	if err != nil {
		return DesktopActionResult{}, err
	}
	if len(found.Matches) == 0 {
		return DesktopActionResult{}, fmt.Errorf("desktop click_text found no match for %q", query)
	}
	match := found.Matches[0]
	if _, err := s.Click(ctx, match.CenterX, match.CenterY); err != nil {
		return DesktopActionResult{}, err
	}
	return DesktopActionResult{Status: "ok", Action: "click_text", X: match.CenterX, Y: match.CenterY, Target: match.Text}, nil
}

// DumpAccessibility reads the focused app's UI element tree (role, title,
// coordinates) on macOS - a non-vision, non-OCR observation channel. The
// structured elements let the model locate controls precisely; click/type can
// then target the element's coordinates. On non-macOS platforms it returns an
// explicit unsupported error so callers fall back to OCR.
func (s *DesktopService) DumpAccessibility(ctx context.Context) (DesktopAccessibilityResult, error) {
	if s.currentOS() != "darwin" {
		return DesktopAccessibilityResult{Engine: "macos-accessibility"}, fmt.Errorf("dump_accessibility is only supported on macOS (System Events accessibility tree)")
	}
	return s.dumpMacAccessibility(ctx)
}

func (s *DesktopService) ocrImage(ctx context.Context, path string) ([]DesktopOCRWord, error) {
	return s.ensureOCRBackend().OCR(ctx, path, "")
}

func (s *DesktopService) ocrImageWithLang(ctx context.Context, path, lang string) ([]DesktopOCRWord, error) {
	return s.ensureOCRBackend().OCR(ctx, path, lang)
}

func tesseractLangSuffix(lang string) string {
	if lang = strings.TrimSpace(lang); lang != "" {
		return "-" + lang
	}
	return ""
}

func (s *DesktopService) linuxScreenshot(ctx context.Context, path string) error {
	switch {
	case s.hasCommand("gnome-screenshot"):
		if _, err := s.run(ctx, "gnome-screenshot", []string{"-f", path}, ""); err != nil {
			return fmt.Errorf("capture Linux desktop screenshot with gnome-screenshot: %w", err)
		}
	case s.hasCommand("scrot"):
		if _, err := s.run(ctx, "scrot", []string{path}, ""); err != nil {
			return fmt.Errorf("capture Linux desktop screenshot with scrot: %w", err)
		}
	case s.hasCommand("import"):
		if _, err := s.run(ctx, "import", []string{"-window", "root", path}, ""); err != nil {
			return fmt.Errorf("capture Linux desktop screenshot with ImageMagick import: %w", err)
		}
	default:
		return fmt.Errorf("capture Linux desktop screenshot requires gnome-screenshot, scrot, or ImageMagick import")
	}
	return nil
}

func (s *DesktopService) linuxClipboardGet(ctx context.Context) ([]byte, error) {
	switch {
	case s.hasCommand("wl-paste"):
		return s.run(ctx, "wl-paste", nil, "")
	case s.hasCommand("xclip"):
		return s.run(ctx, "xclip", []string{"-selection", "clipboard", "-o"}, "")
	case s.hasCommand("xsel"):
		return s.run(ctx, "xsel", []string{"--clipboard", "--output"}, "")
	default:
		return nil, fmt.Errorf("Linux clipboard read requires wl-paste, xclip, or xsel")
	}
}

func (s *DesktopService) linuxClipboardSet(ctx context.Context, text string) error {
	switch {
	case s.hasCommand("wl-copy"):
		_, err := s.run(ctx, "wl-copy", nil, text)
		return err
	case s.hasCommand("xclip"):
		_, err := s.run(ctx, "xclip", []string{"-selection", "clipboard", "-i"}, text)
		return err
	case s.hasCommand("xsel"):
		_, err := s.run(ctx, "xsel", []string{"--clipboard", "--input"}, text)
		return err
	default:
		return fmt.Errorf("Linux clipboard write requires wl-copy, xclip, or xsel")
	}
}

func (s *DesktopService) windowsPowerShell(ctx context.Context, script, stdin string) error {
	_, err := s.windowsPowerShellOutputWithStdin(ctx, script, stdin)
	return err
}

func (s *DesktopService) windowsPowerShellOutput(ctx context.Context, script string) ([]byte, error) {
	return s.windowsPowerShellOutputWithStdin(ctx, script, "")
}

func (s *DesktopService) windowsPowerShellOutputWithStdin(ctx context.Context, script, stdin string) ([]byte, error) {
	bin, err := s.findPowerShell()
	if err != nil {
		return nil, err
	}
	return s.run(ctx, bin, []string{"-NoProfile", "-NonInteractive", "-Command", script}, stdin)
}

func (s *DesktopService) findPowerShell() (string, error) {
	for _, candidate := range []string{"powershell.exe", "powershell", "pwsh"} {
		if s.hasCommand(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("Windows desktop automation requires PowerShell")
}

func (s *DesktopService) currentOS() string {
	if s.osName == "" {
		s.osName = runtime.GOOS
	}
	return s.osName
}

func (s *DesktopService) unsupported() error {
	return fmt.Errorf("desktop automation v1 supports macOS, Linux, and Windows; current OS is %s", s.currentOS())
}

func (s *DesktopService) hasCommand(name string) bool {
	if s.lookPath == nil {
		s.lookPath = exec.LookPath
	}
	_, err := s.lookPath(name)
	return err == nil
}

func (s *DesktopService) missingGroups(groups [][]string) []string {
	missing := make([]string, 0)
	for _, group := range groups {
		found := false
		for _, name := range group {
			if s.hasCommand(name) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, strings.Join(group, "|"))
		}
	}
	return missing
}

func (s *DesktopService) effectiveTempDir() string {
	if strings.TrimSpace(s.tempDir) != "" {
		return s.tempDir
	}
	return filepath.Join(os.TempDir(), "godex")
}

func defaultDesktopRunner(ctx context.Context, name string, args []string, stdin string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

func appleScriptString(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	parts := strings.Split(value, "\n")
	for idx, part := range parts {
		part = strings.ReplaceAll(part, `\`, `\\`)
		part = strings.ReplaceAll(part, `"`, `\"`)
		parts[idx] = `"` + part + `"`
	}
	return strings.Join(parts, " & linefeed & ")
}

func parseDesktopWindows(output string) []DesktopWindow {
	windows := make([]DesktopWindow, 0)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		window := DesktopWindow{App: strings.TrimSpace(parts[0])}
		if len(parts) > 1 {
			window.Title = strings.TrimSpace(parts[1])
		}
		if window.App != "" {
			windows = append(windows, window)
		}
	}
	return windows
}

func parseLinuxWindows(output string) []DesktopWindow {
	windows := make([]DesktopWindow, 0)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		title := strings.TrimSpace(strings.Join(fields[3:], " "))
		if title != "" {
			windows = append(windows, DesktopWindow{App: "window", Title: title})
		}
	}
	return windows
}

func parseTesseractTSV(output string) []DesktopOCRWord {
	words := make([]DesktopOCRWord, 0)
	for idx, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if idx == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 12)
		if len(fields) < 12 {
			continue
		}
		text := strings.TrimSpace(fields[11])
		if text == "" {
			continue
		}
		conf, _ := strconv.ParseFloat(strings.TrimSpace(fields[10]), 64)
		if conf < 0 {
			conf = 0
		}
		word := DesktopOCRWord{
			Text:       text,
			Left:       parseDesktopInt(fields[6]),
			Top:        parseDesktopInt(fields[7]),
			Width:      parseDesktopInt(fields[8]),
			Height:     parseDesktopInt(fields[9]),
			Confidence: conf,
			LineKey:    strings.Join(fields[1:5], "."),
		}
		words = append(words, word)
	}
	return words
}

func buildOCRLines(words []DesktopOCRWord) []DesktopOCRLine {
	orderedKeys := make([]string, 0)
	grouped := make(map[string][]DesktopOCRWord)
	for _, word := range words {
		key := word.LineKey
		if key == "" {
			key = fmt.Sprintf("%d.%d", word.Top, word.Left)
		}
		if _, ok := grouped[key]; !ok {
			orderedKeys = append(orderedKeys, key)
		}
		grouped[key] = append(grouped[key], word)
	}
	lines := make([]DesktopOCRLine, 0, len(orderedKeys))
	for _, key := range orderedKeys {
		lineWords := grouped[key]
		if len(lineWords) == 0 {
			continue
		}
		line := DesktopOCRLine{
			Words: lineWords,
			Left:  lineWords[0].Left,
			Top:   lineWords[0].Top,
		}
		right := line.Left + lineWords[0].Width
		bottom := line.Top + lineWords[0].Height
		var confidence float64
		parts := make([]string, 0, len(lineWords))
		for _, word := range lineWords {
			parts = append(parts, word.Text)
			if word.Left < line.Left {
				line.Left = word.Left
			}
			if word.Top < line.Top {
				line.Top = word.Top
			}
			if word.Left+word.Width > right {
				right = word.Left + word.Width
			}
			if word.Top+word.Height > bottom {
				bottom = word.Top + word.Height
			}
			confidence += word.Confidence
		}
		line.Text = strings.Join(parts, " ")
		line.Width = right - line.Left
		line.Height = bottom - line.Top
		line.Confidence = confidence / float64(len(lineWords))
		lines = append(lines, line)
	}
	return lines
}

func findOCRTextMatches(lines []DesktopOCRLine, words []DesktopOCRWord, query string, maxResults int) []DesktopTextMatch {
	query = normalizeOCRText(query)
	if query == "" {
		return nil
	}
	matches := make([]DesktopTextMatch, 0)
	addMatch := func(text string, left, top, width, height int, confidence float64) {
		if len(matches) >= maxResults {
			return
		}
		matches = append(matches, DesktopTextMatch{
			Text:       text,
			Left:       left,
			Top:        top,
			Width:      width,
			Height:     height,
			CenterX:    left + width/2,
			CenterY:    top + height/2,
			Confidence: confidence,
		})
	}
	for _, line := range lines {
		if strings.Contains(normalizeOCRText(line.Text), query) {
			addMatch(line.Text, line.Left, line.Top, line.Width, line.Height, line.Confidence)
		}
	}
	for _, word := range words {
		if len(matches) >= maxResults {
			break
		}
		if strings.Contains(normalizeOCRText(word.Text), query) {
			addMatch(word.Text, word.Left, word.Top, word.Width, word.Height, word.Confidence)
		}
	}
	return matches
}

func boundedDesktopMaxResults(value int) int {
	if value <= 0 {
		return 10
	}
	if value > 50 {
		return 50
	}
	return value
}

func normalizeOCRText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

func parseDesktopInt(value string) int {
	parsed, _ := strconv.Atoi(strings.TrimSpace(value))
	return parsed
}

func windowsScreenshotScript(path string) string {
	return `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$bounds = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
$bitmap = New-Object System.Drawing.Bitmap $bounds.Width, $bounds.Height
$graphics = [System.Drawing.Graphics]::FromImage($bitmap)
$graphics.CopyFromScreen($bounds.Location, [System.Drawing.Point]::Empty, $bounds.Size)
$bitmap.Save(` + powerShellSingleQuoted(path) + `, [System.Drawing.Imaging.ImageFormat]::Png)
$graphics.Dispose()
$bitmap.Dispose()`
}

func windowsClickScript(x, y int) string {
	return fmt.Sprintf(`
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class GodexMouse {
	[DllImport("user32.dll")]
	public static extern bool SetCursorPos(int X, int Y);
	[DllImport("user32.dll")]
	public static extern void mouse_event(uint flags, uint dx, uint dy, uint data, UIntPtr extra);
}
"@
[GodexMouse]::SetCursorPos(%d, %d) | Out-Null
[GodexMouse]::mouse_event(0x0002, 0, 0, 0, [UIntPtr]::Zero)
[GodexMouse]::mouse_event(0x0004, 0, 0, 0, [UIntPtr]::Zero)`, x, y)
}

// windowsClickOptionsScript emits a PowerShell snippet for a specific button
// and click count. user32 mouse_event uses distinct down/up flags per button.
func windowsClickOptionsScript(x, y int, button string, clicks int) string {
	down, up := "0x0002", "0x0004" // LEFT
	switch button {
	case "right":
		down, up = "0x0008", "0x0010"
	case "middle":
		down, up = "0x0020", "0x0040"
	}
	return fmt.Sprintf(`
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class GodexMouseOpt {
	[DllImport("user32.dll")]
	public static extern bool SetCursorPos(int X, int Y);
	[DllImport("user32.dll")]
	public static extern void mouse_event(uint flags, uint dx, uint dy, uint data, UIntPtr extra);
}
"@
[GodexMouseOpt]::SetCursorPos(%d, %d) | Out-Null
for ($i = 0; $i -lt %d; $i++) {
	[GodexMouseOpt]::mouse_event(%s, 0, 0, 0, [UIntPtr]::Zero)
	[GodexMouseOpt]::mouse_event(%s, 0, 0, 0, [UIntPtr]::Zero)
	Start-Sleep -Milliseconds 60
}`, x, y, clicks, down, up)
}

// windowsDragScript emits a PowerShell snippet that presses the left button,
// walks the pointer to the destination, then releases it.
func windowsDragScript(fromX, fromY, toX, toY int) string {
	return fmt.Sprintf(`
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class GodexDrag {
	[DllImport("user32.dll")]
	public static extern bool SetCursorPos(int X, int Y);
	[DllImport("user32.dll")]
	public static extern void mouse_event(uint flags, uint dx, uint dy, uint data, UIntPtr extra);
}
"@
[GodexDrag]::SetCursorPos(%d, %d) | Out-Null
Start-Sleep -Milliseconds 60
[GodexDrag]::mouse_event(0x0002, 0, 0, 0, [UIntPtr]::Zero)
$steps = 16
for ($i = 1; $i -le $steps; $i++) {
	$x = [int](%d + (%d - %d) * $i / $steps)
	$y = [int](%d + (%d - %d) * $i / $steps)
	[GodexDrag]::SetCursorPos($x, $y) | Out-Null
	Start-Sleep -Milliseconds 20
}
Start-Sleep -Milliseconds 60
[GodexDrag]::mouse_event(0x0004, 0, 0, 0, [UIntPtr]::Zero)`,
		fromX, fromY, fromX, toX, fromX, fromY, toY, fromY)
}

func windowsSendKeysScript(keys string) string {
	return `Add-Type -AssemblyName System.Windows.Forms
[System.Windows.Forms.SendKeys]::SendWait(` + powerShellSingleQuoted(keys) + `)`
}

// macScrollJXA emits a JavaScript-for-Automation snippet that posts a
// CoreGraphics scroll-wheel event. amount > 0 scrolls up, amount < 0 down;
// each unit is one line. Requires accessibility permission for the host app.
// macClickJXA emits a JXA script that posts a click with a specific button,
// click count and modifier chord. Needed because AppleScript's `click at`
// cannot express right/middle clicks, double clicks, or held modifiers.
// Requires accessibility permission for the host app.
func macClickJXA(x, y int, button string, clicks int, modifiers []string) string {
	down, up := "$.kCGEventLeftMouseDown", "$.kCGEventLeftMouseUp"
	switch button {
	case "right":
		down, up = "$.kCGEventRightMouseDown", "$.kCGEventRightMouseUp"
	case "middle":
		down, up = "$.kCGEventOtherMouseDown", "$.kCGEventOtherMouseUp"
	}
	return fmt.Sprintf(`ObjC.import('CoreGraphics');
function godexPost(type, clickState, flags) {
  var ev = $.CGEventCreateMouseEvent(null, type, $.CGPointMake(%d, %d), 0);
  if (clickState > 1) { $.CGEventSetIntegerValueField(ev, $.kCGMouseEventClickState, clickState); }
  if (flags !== 0) { $.CGEventSetFlags(ev, flags); }
  $.CGEventPost($.kCGHIDEventTap, ev);
}
var flags = %s;
var clicks = %d;
for (var i = 1; i <= clicks; i++) {
  godexPost(%s, i, flags);
  godexPost(%s, i, flags);
  delay(0.04);
}`, x, y, jxaFlagExpression(modifiers), clicks, down, up)
}

// macDragJXA emits a JXA script that presses at the start point, moves through
// intermediate points, and releases at the destination. The intermediate moves
// matter: apps treat a zero-duration jump as a click or drop it entirely.
func macDragJXA(fromX, fromY, toX, toY int, button string, modifiers []string) string {
	down, up, dragged := "$.kCGEventLeftMouseDown", "$.kCGEventLeftMouseUp", "$.kCGEventLeftMouseDragged"
	if button == "right" {
		down, up, dragged = "$.kCGEventRightMouseDown", "$.kCGEventRightMouseUp", "$.kCGEventRightMouseDragged"
	}
	return fmt.Sprintf(`ObjC.import('CoreGraphics');
var flags = %s;
function godexPost(type, x, y) {
  var ev = $.CGEventCreateMouseEvent(null, type, $.CGPointMake(x, y), 0);
  if (flags !== 0) { $.CGEventSetFlags(ev, flags); }
  $.CGEventPost($.kCGHIDEventTap, ev);
}
var fx = %d, fy = %d, tx = %d, ty = %d;
godexPost($.kCGEventMouseMoved, fx, fy);
delay(0.05);
godexPost(%s, fx, fy);
delay(0.05);
var steps = 16;
for (var i = 1; i <= steps; i++) {
  godexPost(%s, fx + (tx - fx) * i / steps, fy + (ty - fy) * i / steps);
  delay(0.015);
}
delay(0.05);
godexPost(%s, tx, ty);`, jxaFlagExpression(modifiers),
		fromX, fromY, toX, toY, down, dragged, up)
}

// jxaFlagExpression builds a bitwise-or expression of CoreGraphics modifier
// flags, or "0" when no modifiers are held.
func jxaFlagExpression(modifiers []string) string {
	parts := make([]string, 0, len(modifiers))
	for _, m := range modifiers {
		switch m {
		case "cmd":
			parts = append(parts, "$.kCGEventFlagMaskCommand")
		case "shift":
			parts = append(parts, "$.kCGEventFlagMaskShift")
		case "alt":
			parts = append(parts, "$.kCGEventFlagMaskAlternate")
		case "ctrl":
			parts = append(parts, "$.kCGEventFlagMaskControl")
		}
	}
	if len(parts) == 0 {
		return "0"
	}
	return strings.Join(parts, " | ")
}

func macScrollJXA(amount int) string {
	return fmt.Sprintf(`ObjC.import('CoreGraphics');
const ev = $.CGEventCreateScrollWheelEvent(null, $.kCGScrollEventUnitLine, 1, %d, 0, 0);
$.CGEventPost($.kCGHIDEventTap, ev);`, amount)
}

// windowsScrollScript emits a PowerShell snippet that posts a mouse-wheel
// event via user32 mouse_event (WHEEL = 0x0800). delta > 0 scrolls up, delta
// < 0 down; each unit is one wheel tick (120 per notch).
func windowsScrollScript(amount int) string {
	delta := amount * 120
	return fmt.Sprintf(`
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class GodexScroll {
	[DllImport("user32.dll")]
	public static extern void mouse_event(uint flags, uint dx, uint dy, int data, UIntPtr extra);
}
"@
[GodexScroll]::mouse_event(0x0800, 0, 0, %d, [UIntPtr]::Zero)`, delta)
}

// windowsActivateWindowScript emits a PowerShell snippet that brings the first
// window whose process name matches name to the foreground. name is embedded
// with PowerShell single-quote escaping to prevent injection.
func windowsActivateWindowScript(name string) string {
	escaped := powerShellSingleQuoted(name) // "'name'"
	pattern := "'*" + strings.ReplaceAll(name, "'", "''") + "*'"
	return fmt.Sprintf(`
Add-Type @"
using System;
using System.Runtime.InteropServices;
public class GodexFocus {
	[DllImport("user32.dll")]
	public static extern bool SetForegroundWindow(IntPtr hWnd);
}
"@
$proc = Get-Process | Where-Object { $_.MainWindowTitle -and $_.ProcessName -like %s } | Select-Object -First 1
if ($proc) { [GodexFocus]::SetForegroundWindow($proc.MainWindowHandle) | Out-Null }
if (-not $proc) { throw "no window found for process matching %s" }`, pattern, escaped)
}

func powerShellSingleQuoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func escapeWindowsSendKeys(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var builder strings.Builder
	for _, r := range text {
		switch r {
		case '\n':
			builder.WriteString("{ENTER}")
		case '+', '^', '%', '~', '(', ')', '[', ']', '{', '}':
			builder.WriteString("{")
			builder.WriteRune(r)
			builder.WriteString("}")
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

var macKeyCodes = map[string]int{
	"enter":     36,
	"return":    36,
	"tab":       48,
	"space":     49,
	"escape":    53,
	"esc":       53,
	"delete":    51,
	"backspace": 51,
	"left":      123,
	"right":     124,
	"down":      125,
	"up":        126,
	"home":      115,
	"end":       119,
	"page_up":   116,
	"pageup":    116,
	"page_down": 121,
	"pagedown":  121,
}

var linuxKeyNames = map[string]string{
	"enter":     "Return",
	"return":    "Return",
	"tab":       "Tab",
	"space":     "space",
	"escape":    "Escape",
	"esc":       "Escape",
	"delete":    "Delete",
	"backspace": "BackSpace",
	"left":      "Left",
	"right":     "Right",
	"down":      "Down",
	"up":        "Up",
	"home":      "Home",
	"end":       "End",
	"page_up":   "Page_Up",
	"pageup":    "Page_Up",
	"page_down": "Page_Down",
	"pagedown":  "Page_Down",
}

var windowsKeyNames = map[string]string{
	"enter":     "{ENTER}",
	"return":    "{ENTER}",
	"tab":       "{TAB}",
	"space":     " ",
	"escape":    "{ESC}",
	"esc":       "{ESC}",
	"delete":    "{DEL}",
	"backspace": "{BACKSPACE}",
	"left":      "{LEFT}",
	"right":     "{RIGHT}",
	"down":      "{DOWN}",
	"up":        "{UP}",
	"home":      "{HOME}",
	"end":       "{END}",
	"page_up":   "{PGUP}",
	"pageup":    "{PGUP}",
	"page_down": "{PGDN}",
	"pagedown":  "{PGDN}",
}
