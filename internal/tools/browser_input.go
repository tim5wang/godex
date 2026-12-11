// godex-feature: browser
// 浏览器面板的「手动干预」通道（P2）：把用户在图上的点击/滚动/按键换算成页面视口
// 坐标，再用 rod 的坐标级输入 API 发下去；同时提供「人机接管」硬闸门，接管期间
// Agent 的自动化调用一律拒绝，避免人和 Agent 抢同一个光标。
//
// 与 Agent 自动化的分工是刻意分开的：
//   - Agent 走 ref/选择器语义（browser_actions.go 的 Click/Type/Press、脚本原语），
//     它描述「点哪个元素」；
//   - 用户走坐标语义（本文件），它描述「点画面上的哪个像素」。
//
// 本文件只做坐标与接管，不实现输入法组合（IME）、多点触控、拖拽上传、剪贴板。
package tools

import (
	"context"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

// 输入批次的上限。一个批次是「一次用户动作触发的一串事件」（如一次滚轮可能带
// 多个 delta），不是任意长的事务：限制批次大小可以保证一次坏请求不会长时间占住
// 页面锁（帧泵读页面状态也要那把锁）。
const (
	maxBrowserInputActions  = 64
	maxBrowserInputTextLen  = 4000
	browserInputClickLevels = 3 // 单击 / 双击 / 三击
)

// BrowserInputAction 是用户手动操作的一项。坐标一律是「显示盒子」内的 CSS 像素
// （左上角为原点），由后端按盒子与页面视口的比例反算成页面坐标——用户在图上点，
// 图可能被缩放或留边，直接当页面坐标用就会点偏。
type BrowserInputAction struct {
	// Type is click | down | up | move | scroll | key | type. down/up are the raw
	// halves of a press: the page synthesizes `click`/`dblclick` from them, and a
	// drag is down + moves + up. `click` (down+up in one action) stays available for
	// callers that only want a click.
	Type string `json:"type"`
	// X/Y are display-box CSS pixels, origin at the box's top-left corner.
	// Used by click/move/scroll (scroll needs the pointer position because a
	// wheel event goes to whatever is under the cursor).
	X float64 `json:"x,omitempty"`
	Y float64 `json:"y,omitempty"`
	// Button is left | middle | right (click only; empty means left).
	Button string `json:"button,omitempty"`
	// ClickCount is the number of clicks for a press (1 single, 2 double).
	ClickCount int `json:"click_count,omitempty"`
	// DeltaX/DeltaY are wheel deltas in CSS pixels (positive Y scrolls down).
	DeltaX float64 `json:"delta_x,omitempty"`
	DeltaY float64 `json:"delta_y,omitempty"`
	// Key is a named key (Enter, Tab, Escape, Backspace, Delete, ArrowUp,
	// ArrowDown, ArrowLeft, ArrowRight, Home, End, PageUp, PageDown, Space) or
	// one printable ASCII character. key actions are keydown+keyup.
	Key string `json:"key,omitempty"`
	// Text is inserted as committed text (CDP Input.insertText). IME
	// composition (candidate selection) is NOT implemented: see browserInputNotes.
	Text string `json:"text,omitempty"`
}

// BrowserInputRequest is one batch of manual actions for one page.
type BrowserInputRequest struct {
	PageID string `json:"page_id,omitempty"`
	// Box is the size of the displayed picture box in CSS pixels (what the user
	// actually clicked on). Frame is the page's viewport in CSS pixels, as sent
	// with the frames; omitting it makes the server measure the page instead.
	Box     FrameViewport        `json:"box"`
	Frame   FrameViewport        `json:"frame"`
	Actions []BrowserInputAction `json:"actions"`
}

// BrowserInputResult reports what was dispatched.
type BrowserInputResult struct {
	PageID  string `json:"page_id"`
	Applied int    `json:"applied"`
	// Pointer reports the last mapped page coordinate, which is what makes a
	// mis-scaled click diagnosable from the client (the panel can log it).
	Pointer *BrowserPoint `json:"pointer,omitempty"`
	// Takeover reports whether the user currently holds the page. Input does not
	// require it (this is the human's own channel), but reporting it makes a
	// mismatched client visible instead of silent.
	Takeover bool `json:"takeover"`
}

// BrowserPoint is a point in PAGE viewport coordinates (CSS px).
type BrowserPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// browserInputNotes is the user-facing limitation list, kept next to the code so
// the UI and the API return the same words.
const browserInputNotes = "manual input supports pointer (click/move/wheel) and single-keystroke/keyboard text; IME composition, multi-touch, drag-and-drop file transfer and clipboard access are not supported"

// MapDisplayPointToPage converts a point in the displayed picture box to page
// viewport coordinates.
//
// The box is treated exactly like CSS `object-fit: contain`: the page is scaled
// by one uniform factor (min of the two axis ratios) and centred, and whatever is
// left over is padding. That single rule covers every case that matters:
//
//	box smaller than the page  -> scale < 1 (thumbnail)
//	box larger than the page   -> scale > 1 (fullscreen on a big monitor)
//	box with a different ratio -> equal padding on the limiting axis
//	point in the padding       -> rejected (false), never mapped to a corner
//
// DeviceScaleFactor is 1 on the page (P1 sets it), so no device-pixel-ratio term
// belongs here: CSS pixels on the box and CSS pixels on the page are the same unit
// and only the zoom factor converts between them.
func MapDisplayPointToPage(x, y float64, box FrameViewport, page FrameViewport) (BrowserPoint, bool) {
	if box.Width <= 0 || box.Height <= 0 || page.Width <= 0 || page.Height <= 0 {
		return BrowserPoint{}, false
	}
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return BrowserPoint{}, false
	}
	scale := math.Min(float64(box.Width)/float64(page.Width), float64(box.Height)/float64(page.Height))
	if scale <= 0 || math.IsInf(scale, 0) || math.IsNaN(scale) {
		return BrowserPoint{}, false
	}
	renderWidth := float64(page.Width) * scale
	renderHeight := float64(page.Height) * scale
	offsetX := (float64(box.Width) - renderWidth) / 2
	offsetY := (float64(box.Height) - renderHeight) / 2
	// Half-pixel tolerance so a click on the very edge line is still a page click.
	const edgeTolerance = 0.5
	if x < offsetX-edgeTolerance || y < offsetY-edgeTolerance ||
		x > offsetX+renderWidth+edgeTolerance || y > offsetY+renderHeight+edgeTolerance {
		return BrowserPoint{}, false
	}
	pageX := clampFloat((x-offsetX)/scale, 0, float64(page.Width))
	pageY := clampFloat((y-offsetY)/scale, 0, float64(page.Height))
	return BrowserPoint{X: round2(pageX), Y: round2(pageY)}, true
}

func clampFloat(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}

// plannedBrowserInput is one validated action with its page coordinates already
// resolved. Planning the WHOLE batch before dispatching keeps a bad coordinate in
// action 3 from leaving actions 1-2 already applied to the page.
type plannedBrowserInput struct {
	Action BrowserInputAction
	Point  BrowserPoint
	Button proto.InputMouseButton
}

// planBrowserInput validates every action and maps pointer coordinates onto the
// page. Pure function: no page, no browser, no clock — the only thing that can
// silently break (the scaling) is testable without a live Chromium.
func planBrowserInput(actions []BrowserInputAction, box, page FrameViewport) ([]plannedBrowserInput, error) {
	if len(actions) == 0 {
		return nil, fmt.Errorf("browser input requires at least one action")
	}
	if len(actions) > maxBrowserInputActions {
		return nil, fmt.Errorf("browser input accepts at most %d actions per batch, got %d", maxBrowserInputActions, len(actions))
	}
	planned := make([]plannedBrowserInput, 0, len(actions))
	for index, raw := range actions {
		action := BrowserInputAction{
			Type:       strings.ToLower(strings.TrimSpace(raw.Type)),
			X:          raw.X,
			Y:          raw.Y,
			Button:     strings.ToLower(strings.TrimSpace(raw.Button)),
			ClickCount: raw.ClickCount,
			DeltaX:     raw.DeltaX,
			DeltaY:     raw.DeltaY,
			Key:        strings.TrimSpace(raw.Key),
			Text:       raw.Text,
		}
		plan := plannedBrowserInput{Action: action}
		switch action.Type {
		case "click", "down", "up", "move", "scroll":
			point, ok := MapDisplayPointToPage(action.X, action.Y, box, page)
			if !ok {
				return nil, fmt.Errorf("action %d (%s) at (%.1f,%.1f) cannot be mapped: the displayed box is %dx%d and the page viewport is %dx%d",
					index+1, action.Type, action.X, action.Y, box.Width, box.Height, page.Width, page.Height)
			}
			plan.Point = point
			if action.Type == "move" || action.Type == "scroll" {
				break
			}
			button, err := inputMouseButton(action.Button)
			if err != nil {
				return nil, fmt.Errorf("action %d (%s): %w", index+1, action.Type, err)
			}
			plan.Button = button
			if action.ClickCount == 0 {
				plan.Action.ClickCount = 1
			}
			if plan.Action.ClickCount < 1 || plan.Action.ClickCount > browserInputClickLevels {
				return nil, fmt.Errorf("action %d (%s): click_count must be 1..%d, got %d", index+1, action.Type, browserInputClickLevels, action.ClickCount)
			}
		case "key":
			if _, ok := inputKeyForName(action.Key); !ok {
				return nil, fmt.Errorf("action %d (key): unsupported key %q; named keys are Enter/Tab/Escape/Backspace/Delete/ArrowUp/ArrowDown/ArrowLeft/ArrowRight/Home/End/PageUp/PageDown/Space plus single printable ASCII characters", index+1, action.Key)
			}
		case "type":
			if action.Text == "" {
				return nil, fmt.Errorf("action %d (type): text is required", index+1)
			}
			if len([]rune(action.Text)) > maxBrowserInputTextLen {
				return nil, fmt.Errorf("action %d (type): text is longer than %d characters", index+1, maxBrowserInputTextLen)
			}
		default:
			return nil, fmt.Errorf("action %d: unknown input type %q (want click, down, up, move, scroll, key or type)", index+1, action.Type)
		}
		planned = append(planned, plan)
	}
	return planned, nil
}

func inputMouseButton(name string) (proto.InputMouseButton, error) {
	switch name {
	case "", "left":
		return proto.InputMouseButtonLeft, nil
	case "middle":
		return proto.InputMouseButtonMiddle, nil
	case "right":
		return proto.InputMouseButtonRight, nil
	default:
		return "", fmt.Errorf("unsupported button %q (want left, middle or right)", name)
	}
}

// inputKeyForName resolves a key name (or a single printable ASCII character) to
// rod's input.Key. Unlike mapKey it reports failure instead of defaulting to
// Enter: silently typing Enter because a key was unknown is worse than a readable
// error, and rod's Key.Info() panics on runes the layout does not define, so the
// lookup is guarded.
func inputKeyForName(raw string) (input.Key, bool) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return 0, false
	}
	switch name {
	case "Enter":
		return input.Enter, true
	case "Tab":
		return input.Tab, true
	case "Escape", "Esc":
		return input.Escape, true
	case "Backspace":
		return input.Backspace, true
	case "Delete":
		return input.Delete, true
	case "ArrowUp":
		return input.ArrowUp, true
	case "ArrowDown":
		return input.ArrowDown, true
	case "ArrowLeft":
		return input.ArrowLeft, true
	case "ArrowRight":
		return input.ArrowRight, true
	case "Home":
		return input.Home, true
	case "End":
		return input.End, true
	case "PageUp":
		return input.PageUp, true
	case "PageDown":
		return input.PageDown, true
	case "Space", " ":
		return input.Space, true
	}
	runes := []rune(name)
	if len(runes) != 1 {
		return 0, false
	}
	if runes[0] < 0x20 || runes[0] > 0x7e {
		// Non-ASCII belongs to text input (Input.insertText), not to a key code:
		// there is no key for it and rod panics instead of guessing.
		return 0, false
	}
	return safeInputKey(runes[0])
}

// safeInputKey converts a rune to rod's key without letting an undefined rune
// panic the process (Key.Info panics for characters the US layout lacks).
func safeInputKey(r rune) (key input.Key, ok bool) {
	defer func() {
		if recover() != nil {
			key, ok = 0, false
		}
	}()
	key = input.Key(r)
	_ = key.Info()
	return key, true
}

// ApplyBrowserInput dispatches one batch of manual user actions to a page.
//
// This is the HUMAN channel, so the takeover gate does not apply to it: the user
// owns these bytes. It deliberately does NOT touch the frame pump (no frameMu, no
// restart signal), so a bad batch can never stall or kill the picture, and it
// takes the page mutex only for the duration of the batch — the same lock every
// agent action takes, which is exactly the serialization that keeps a click and a
// screenshot from interleaving mid-gesture.
func (s *BrowserService) ApplyBrowserInput(ctx context.Context, sessionID, pageID string, req BrowserInputRequest) (BrowserInputResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return BrowserInputResult{}, fmt.Errorf("browser input requires a session")
	}
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		pageID = strings.TrimSpace(req.PageID)
	}
	state, cfg, err := s.pageState(sessionID, pageID)
	if err != nil {
		return BrowserInputResult{}, err
	}

	// Geometry is resolved BEFORE the page mutex is taken: a fallback CDP layout
	// measurement must never hold up an agent action (or the frame pump) that is
	// waiting for the same page.
	needsGeometry := false
	for _, action := range req.Actions {
		switch strings.ToLower(strings.TrimSpace(action.Type)) {
		case "click", "down", "up", "move", "scroll":
			needsGeometry = true
		}
	}
	box := req.Box
	pageViewport := req.Frame
	if needsGeometry && (pageViewport.Width <= 0 || pageViewport.Height <= 0) {
		pageViewport = s.PageFrameViewport(sessionID, pageID)
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	if state.page == nil {
		return BrowserInputResult{}, fmt.Errorf("browser page %q is not running", pageID)
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	page := state.page.Context(actionCtx)

	if needsGeometry && (pageViewport.Width <= 0 || pageViewport.Height <= 0) {
		measured, ok := measurePageCSSViewport(page)
		if !ok {
			return BrowserInputResult{}, fmt.Errorf("cannot map pointer input: the page viewport size is unknown; reconnect the panel so it can negotiate a display size")
		}
		pageViewport = measured
	}
	planned, err := planBrowserInput(req.Actions, box, pageViewport)
	if err != nil {
		// A rejected batch is a client/geometry bug, not a stream failure: log it
		// and return, leaving the frame pump untouched.
		log.Printf("browser input %s/%s rejected: %v", sessionID, pageID, err)
		return BrowserInputResult{}, err
	}

	result := BrowserInputResult{PageID: pageID, Takeover: s.takeoverActive(sessionID, pageID)}
	for index, plan := range planned {
		if err := applyBrowserInputAction(page, plan); err != nil {
			return result, fmt.Errorf("action %d (%s) failed: %w", index+1, plan.Action.Type, err)
		}
		result.Applied++
		if plan.Action.Type == "click" || plan.Action.Type == "down" || plan.Action.Type == "up" || plan.Action.Type == "move" || plan.Action.Type == "scroll" {
			point := plan.Point
			result.Pointer = &point
		}
	}
	s.touchPageLocked(state)
	return result, nil
}

// pointerAlreadyAt reports whether a MoveTo to target would be a no-op.
//
// Pure on purpose: it decides whether a scroll costs ONE CDP round trip or TWO, and
// that decision is worth pinning without a live Chromium. rod's Mouse tracks the
// position it last dispatched, so this compares the tracked point with the planned one.
func pointerAlreadyAt(current proto.Point, target proto.Point) bool {
	return current.X == target.X && current.Y == target.Y
}

// applyBrowserInputAction dispatches one planned action through rod's LOW-level
// pointer/keyboard API. Element-level helpers (Element.Click and friends) are
// deliberately not used: they are selector semantics and would re-resolve the DOM
// under the user's cursor instead of clicking where the user clicked.
func applyBrowserInputAction(page *rod.Page, plan plannedBrowserInput) error {
	switch plan.Action.Type {
	case "click":
		if err := page.Mouse.MoveTo(proto.Point{X: plan.Point.X, Y: plan.Point.Y}); err != nil {
			return err
		}
		// One press carrying clickCount, not N presses: Chromium fires `dblclick`
		// when a press reports clickCount 2, so N separate presses would emit an
		// extra click before the double click.
		return page.Mouse.Click(plan.Button, plan.Action.ClickCount)
	case "down":
		if err := page.Mouse.MoveTo(proto.Point{X: plan.Point.X, Y: plan.Point.Y}); err != nil {
			return err
		}
		return page.Mouse.Down(plan.Button, plan.Action.ClickCount)
	case "up":
		if err := page.Mouse.MoveTo(proto.Point{X: plan.Point.X, Y: plan.Point.Y}); err != nil {
			return err
		}
		return page.Mouse.Up(plan.Button, plan.Action.ClickCount)
	case "move":
		return page.Mouse.MoveTo(proto.Point{X: plan.Point.X, Y: plan.Point.Y})
	case "scroll":
		target := proto.Point{X: plan.Point.X, Y: plan.Point.Y}
		// The wheel goes to whatever is under the pointer (scrollable inner panes),
		// so the pointer has to be parked there first — but NOT once per event of the
		// same gesture: the position is unchanged, and every MoveTo is a full CDP
		// round trip on the lock the whole batch holds.
		if !pointerAlreadyAt(page.Mouse.Position(), target) {
			if err := page.Mouse.MoveTo(target); err != nil {
				return err
			}
		}
		return page.Mouse.Scroll(plan.Action.DeltaX, plan.Action.DeltaY, 1)
	case "key":
		key, ok := inputKeyForName(plan.Action.Key)
		if !ok {
			return fmt.Errorf("unsupported key %q", plan.Action.Key)
		}
		return page.Keyboard.Type(key)
	case "type":
		// InsertText is a committed-text insert (no IME composition, no keydown per
		// character); it is the only path that can carry non-ASCII text.
		return page.InsertText(plan.Action.Text)
	default:
		return fmt.Errorf("unknown input type %q", plan.Action.Type)
	}
}

// PageFrameViewport reports the page's last measured CSS viewport from the frame
// pump cache (zero when nothing has been negotiated or measured yet). Used as the
// fallback geometry for pointer input when the client did not send one.
func (s *BrowserService) PageFrameViewport(sessionID, pageID string) FrameViewport {
	s.frameMu.Lock()
	pump := s.framePumps[s.frameKey(sessionID, pageID)]
	s.frameMu.Unlock()
	if pump == nil {
		return FrameViewport{}
	}
	return pump.frameViewport()
}

// measurePageCSSViewport reads the page's real CSS viewport once. It duplicates a
// few lines of the frame pump's measurement on purpose: the pump caches per-stream
// state, while the input channel needs an answer for a page that may not be
// streaming at all, and coupling the two would make input depend on the stream.
func measurePageCSSViewport(page *rod.Page) (FrameViewport, bool) {
	callCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := proto.PageGetLayoutMetrics{}.Call(page.Context(callCtx))
	if err != nil {
		return FrameViewport{}, false
	}
	if vp := res.CSSLayoutViewport; vp != nil && vp.ClientWidth > 0 && vp.ClientHeight > 0 {
		return FrameViewport{Width: vp.ClientWidth, Height: vp.ClientHeight}, true
	}
	if vp := res.LayoutViewport; vp != nil && vp.ClientWidth > 0 && vp.ClientHeight > 0 {
		return FrameViewport{Width: vp.ClientWidth, Height: vp.ClientHeight}, true
	}
	return FrameViewport{}, false
}
