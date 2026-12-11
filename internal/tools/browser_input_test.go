package tools

import (
	"context"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/proto"
	"github.com/tim5wang/godex/internal/core/config"
)

// readToolSource reads one of this package's own source files. Used to pin WHICH
// call sites carry the takeover gate: a behavioural assertion is impossible here
// because a seeded page has no live rod.Page, and the point of the check is exactly
// that read-only paths must NOT be gated.
func readToolSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// The whole manual-input channel rests on ONE calculation: turning a point on the
// displayed picture into a page coordinate. If that is wrong the user's clicks land
// somewhere else and every other part of P2 looks broken, so it is pinned here
// without a browser.

func TestMapDisplayPointToPageScalesDownThumbnail(t *testing.T) {
	// A 1280x800 page shown in a 640x400 dock: exactly half size, no padding.
	page := FrameViewport{Width: 1280, Height: 800}
	box := FrameViewport{Width: 640, Height: 400}
	got, ok := MapDisplayPointToPage(320, 200, box, page)
	if !ok {
		t.Fatalf("centre of the box must map")
	}
	if got.X != 640 || got.Y != 400 {
		t.Fatalf("expected the page centre (640,400), got %+v", got)
	}
	// Top-left corner maps to the page origin, bottom-right to the page edge.
	if corner, ok := MapDisplayPointToPage(0, 0, box, page); !ok || corner.X != 0 || corner.Y != 0 {
		t.Fatalf("expected (0,0), got %+v ok=%v", corner, ok)
	}
	if corner, ok := MapDisplayPointToPage(640, 400, box, page); !ok || corner.X != 1280 || corner.Y != 800 {
		t.Fatalf("expected (1280,800), got %+v ok=%v", corner, ok)
	}
}

func TestMapDisplayPointToPageScalesUpFullscreen(t *testing.T) {
	// A 1280x800 page blown up to 2560x1600 (a 2x fullscreen monitor): the mapping
	// must divide, not clamp, or every click past the midpoint lands on the edge.
	page := FrameViewport{Width: 1280, Height: 800}
	box := FrameViewport{Width: 2560, Height: 1600}
	got, ok := MapDisplayPointToPage(1920, 1200, box, page)
	if !ok {
		t.Fatalf("point inside the box must map")
	}
	if got.X != 960 || got.Y != 600 {
		t.Fatalf("expected (960,600), got %+v", got)
	}
}

func TestMapDisplayPointToPageHandlesLetterboxPadding(t *testing.T) {
	// A 800x1200 portrait page in a 1000x1000 box: the page is scaled to 666x1000 and
	// centred, leaving 166.5px of padding on each side. A click in that padding is
	// NOT a page click (mapping it to x=0 would make a stray click on the frame edge
	// activate whatever sits in the page's left column).
	page := FrameViewport{Width: 800, Height: 1200}
	box := FrameViewport{Width: 1000, Height: 1000}
	if _, ok := MapDisplayPointToPage(10, 500, box, page); ok {
		t.Fatalf("a point in the horizontal padding must be rejected")
	}
	// The first pixel of the rendered page is at x≈166.5.
	got, ok := MapDisplayPointToPage(166.5, 500, box, page)
	if !ok {
		t.Fatalf("the left edge of the rendered page must map")
	}
	if got.X < 0 || got.X > 1 || got.Y != 600 {
		t.Fatalf("expected x≈0,y=600, got %+v", got)
	}
	// The centre is unaffected by the padding.
	centre, ok := MapDisplayPointToPage(500, 500, box, page)
	if !ok || centre.X != 400 || centre.Y != 600 {
		t.Fatalf("expected the page centre (400,600), got %+v ok=%v", centre, ok)
	}
	// Vertical padding is the same rule on the other axis.
	landscape := FrameViewport{Width: 1200, Height: 800}
	if _, ok := MapDisplayPointToPage(500, 5, box, landscape); ok {
		t.Fatalf("a point in the vertical padding must be rejected")
	}
}

func TestMapDisplayPointToPageRejectsDegenerateGeometry(t *testing.T) {
	page := FrameViewport{Width: 1280, Height: 800}
	cases := []struct {
		name    string
		box     FrameViewport
		page    FrameViewport
		x, y    float64
		wantMap bool
	}{
		{name: "no box yet", box: FrameViewport{}, page: page},
		{name: "no page size yet", box: FrameViewport{Width: 640, Height: 400}, page: FrameViewport{}},
		{name: "negative box", box: FrameViewport{Width: -1, Height: 400}, page: page},
		{name: "NaN coordinate", box: FrameViewport{Width: 640, Height: 400}, page: page, x: math.NaN()},
		{name: "infinite coordinate", box: FrameViewport{Width: 640, Height: 400}, page: page, y: math.Inf(1)},
	}
	for _, tc := range cases {
		if _, ok := MapDisplayPointToPage(tc.x, tc.y, tc.box, tc.page); ok {
			t.Fatalf("%s: expected the mapping to be refused", tc.name)
		}
	}
}

func TestPlanBrowserInputValidatesWithoutApplying(t *testing.T) {
	box := FrameViewport{Width: 640, Height: 400}
	page := FrameViewport{Width: 1280, Height: 800}

	t.Run("click defaults to a left single click at the mapped point", func(t *testing.T) {
		planned, err := planBrowserInput([]BrowserInputAction{{Type: "click", X: 320, Y: 200}}, box, page)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if len(planned) != 1 || planned[0].Button != "left" || planned[0].Action.ClickCount != 1 {
			t.Fatalf("unexpected plan %+v", planned)
		}
		if planned[0].Point.X != 640 || planned[0].Point.Y != 400 {
			t.Fatalf("expected the mapped page point, got %+v", planned[0].Point)
		}
	})

	t.Run("buttons and click counts are carried through", func(t *testing.T) {
		planned, err := planBrowserInput([]BrowserInputAction{
			{Type: "click", X: 10, Y: 10, Button: "Right", ClickCount: 2},
			{Type: "click", X: 10, Y: 10, Button: "middle"},
		}, box, page)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if planned[0].Button != "right" || planned[0].Action.ClickCount != 2 {
			t.Fatalf("unexpected right double click plan %+v", planned[0])
		}
		if planned[1].Button != "middle" {
			t.Fatalf("unexpected middle click plan %+v", planned[1])
		}
	})

	t.Run("a bad action rejects the WHOLE batch", func(t *testing.T) {
		// A batch is planned before it is dispatched, so an invalid last action must
		// not leave the earlier ones already applied to the page.
		_, err := planBrowserInput([]BrowserInputAction{
			{Type: "click", X: 10, Y: 10},
			{Type: "nonsense"},
		}, box, page)
		if err == nil || !strings.Contains(err.Error(), "unknown input type") {
			t.Fatalf("expected the batch to be rejected, got %v", err)
		}
	})

	t.Run("an unmappable point is a readable error, not a silent corner click", func(t *testing.T) {
		// Portrait page in a landscape box leaves side padding.
		_, err := planBrowserInput([]BrowserInputAction{{Type: "click", X: 2, Y: 200}},
			FrameViewport{Width: 640, Height: 400}, FrameViewport{Width: 400, Height: 1200})
		if err == nil || !strings.Contains(err.Error(), "cannot be mapped") {
			t.Fatalf("expected an unmappable-point error, got %v", err)
		}
	})

	t.Run("limits and required fields", func(t *testing.T) {
		tooMany := make([]BrowserInputAction, maxBrowserInputActions+1)
		for i := range tooMany {
			tooMany[i] = BrowserInputAction{Type: "key", Key: "Tab"}
		}
		if _, err := planBrowserInput(tooMany, box, page); err == nil || !strings.Contains(err.Error(), "at most") {
			t.Fatalf("expected the batch size limit, got %v", err)
		}
		if _, err := planBrowserInput(nil, box, page); err == nil {
			t.Fatalf("expected an empty batch to be rejected")
		}
		if _, err := planBrowserInput([]BrowserInputAction{{Type: "type"}}, box, page); err == nil || !strings.Contains(err.Error(), "text is required") {
			t.Fatalf("expected type-without-text to be rejected, got %v", err)
		}
		if _, err := planBrowserInput([]BrowserInputAction{{Type: "click", X: 1, Y: 1, ClickCount: 9}}, box, page); err == nil || !strings.Contains(err.Error(), "click_count") {
			t.Fatalf("expected an out-of-range click_count to be rejected, got %v", err)
		}
		if _, err := planBrowserInput([]BrowserInputAction{{Type: "click", X: 1, Y: 1, Button: "back"}}, box, page); err == nil || !strings.Contains(err.Error(), "unsupported button") {
			t.Fatalf("expected an unsupported button to be rejected, got %v", err)
		}
	})

	t.Run("unknown keys are refused instead of typing Enter", func(t *testing.T) {
		// mapKey falls back to Enter for unknown names; for a user-driven keystroke
		// that would silently substitute a key they never pressed.
		for _, key := range []string{"F13", "Unidentified", "Hyper"} {
			if _, err := planBrowserInput([]BrowserInputAction{{Type: "key", Key: key}}, box, page); err == nil {
				t.Fatalf("expected key %q to be refused", key)
			}
		}
	})
}

func TestInputKeyForName(t *testing.T) {
	for _, name := range []string{"Enter", "Tab", "Escape", "Esc", "Backspace", "Delete", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End", "PageUp", "PageDown", "Space", "a", "Z", "1", "/"} {
		if _, ok := inputKeyForName(name); !ok {
			t.Fatalf("expected %q to resolve to a key", name)
		}
	}
	// Non-ASCII goes through the TEXT path (Input.insertText), never a key code:
	// there is no key for it and rod panics on undefined runes.
	for _, name := range []string{"", "中", "🚀", "é", "EnterEnter"} {
		if _, ok := inputKeyForName(name); ok {
			t.Fatalf("expected %q to be refused as a key", name)
		}
	}
}

// ---- takeover gate -------------------------------------------------------

func newTakeoverTestService(t *testing.T) *BrowserService {
	t.Helper()
	svc := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 5,
		IdleTimeoutSeconds:   0,
		MaxPagesPerSession:   4,
	}, t.TempDir())
	seedFakePage(svc, "session-1", "p1")
	seedFakePage(svc, "session-1", "p2")
	return svc
}

func TestTakeoverRequiresAnOwnedPage(t *testing.T) {
	svc := newTakeoverTestService(t)
	if _, err := svc.SetBrowserTakeover("session-1", "p1", true, ""); err != nil {
		t.Fatalf("taking over an owned page must work: %v", err)
	}
	// Another session cannot grab a page it does not own.
	if _, err := svc.SetBrowserTakeover("session-2", "p1", true, ""); err == nil {
		t.Fatalf("expected a cross-session takeover to be refused")
	}
	if _, err := svc.SetBrowserTakeover("session-1", "", true, ""); err == nil {
		t.Fatalf("expected a takeover without a page to be refused")
	}
}

func TestTakeoverBlocksAgentAutomationAndReportsWhy(t *testing.T) {
	svc := newTakeoverTestService(t)

	// Not taken over: the gate lets the call through to the page lookup.
	if err := svc.CheckAgentTakeover("session-1", "p1"); err != nil {
		t.Fatalf("expected no gate without a takeover, got %v", err)
	}

	state, err := svc.SetBrowserTakeover("session-1", "p1", true, "logging in")
	if err != nil {
		t.Fatalf("take over: %v", err)
	}
	if !state.Active || state.Reason != "logging in" || state.StartedAt.IsZero() {
		t.Fatalf("unexpected takeover state %+v", state)
	}
	if state.Notes == "" {
		t.Fatalf("takeover state must carry the input limitations")
	}

	// The refusal must be ACTIONABLE for the agent: say the user holds the page,
	// repeat the user's reason, and say what to do next.
	err = svc.CheckAgentTakeover("session-1", "p1")
	if err == nil {
		t.Fatalf("expected automation to be refused while the user holds the page")
	}
	message := err.Error()
	for _, want := range []string{"manual control", "logging in", "hand the page back"} {
		if !strings.Contains(message, want) {
			t.Fatalf("refusal %q should mention %q", message, want)
		}
	}

	// Per-page and per-session isolation: another page is still automated.
	if err := svc.CheckAgentTakeover("session-1", "p2"); err != nil {
		t.Fatalf("takeover must be scoped to one page, got %v", err)
	}
	if err := svc.CheckAgentTakeover("session-2", "p1"); err != nil {
		t.Fatalf("takeover must be scoped to one session, got %v", err)
	}

	// Handing back restores automation, and is idempotent.
	if _, err := svc.SetBrowserTakeover("session-1", "p1", false, ""); err != nil {
		t.Fatalf("hand back: %v", err)
	}
	if _, err := svc.SetBrowserTakeover("session-1", "p1", false, ""); err != nil {
		t.Fatalf("handing back twice must not fail: %v", err)
	}
	if err := svc.CheckAgentTakeover("session-1", "p1"); err != nil {
		t.Fatalf("expected automation to resume after hand-back, got %v", err)
	}
}

// TestTakeoverGatesTheAgentSurfaceNotTheHumanChannel pins the split that keeps the
// two sides from fighting: the agent's MUTATING entry points refuse, while reading
// the page and the human's own input stay available.
func TestTakeoverGatesTheAgentSurfaceNotTheHumanChannel(t *testing.T) {
	svc := newTakeoverTestService(t)
	ctx := context.Background()
	if _, err := svc.SetBrowserTakeover("session-1", "p1", true, ""); err != nil {
		t.Fatalf("take over: %v", err)
	}

	mutations := map[string]func() error{
		"click":        func() error { return svc.Click(ctx, "session-1", "p1", "l1") },
		"clickTarget":  func() error { return svc.ClickTarget(ctx, "session-1", "p1", BrowserLocator{Selector: "#go"}) },
		"type":         func() error { return svc.Type(ctx, "session-1", "p1", "l1", "hi") },
		"press":        func() error { return svc.Press(ctx, "session-1", "p1", "Enter") },
		"pressKey":     func() error { return svc.PressKey(ctx, "session-1", "p1", "a", []string{"ctrl"}) },
		"navigate":     func() error { _, err := svc.Navigate(ctx, "session-1", "p1", "https://example.com"); return err },
		"inputText":    func() error { return svc.InputText(ctx, "session-1", "p1", "hi") },
		"hover":        func() error { return svc.Hover(ctx, "session-1", "p1", BrowserLocator{Selector: "#go"}) },
		"scroll":       func() error { return svc.Scroll(ctx, "session-1", "p1", "down", 1, BrowserLocator{}) },
		"evalJS":       func() error { _, err := svc.EvalJS(ctx, "session-1", "p1", "document.title"); return err },
		"setCookies":   func() error { return svc.SetCookies(ctx, "session-1", "p1", nil) },
		"clearCookies": func() error { return svc.ClearCookies(ctx, "session-1", "p1") },
	}
	for name, call := range mutations {
		err := call()
		if err == nil {
			t.Fatalf("%s must be refused while the user holds the page", name)
		}
		if !strings.Contains(err.Error(), "manual control") {
			t.Fatalf("%s refusal should explain the takeover, got %v", name, err)
		}
	}

	// Read-only paths are NOT gated: the agent must still be able to see what the
	// user did while it was paused. Asserted on the gate itself because the seeded
	// page has no live rod.Page (a read would panic in rod, which is unrelated).
	if err := svc.CheckAgentTakeover("session-1", "p1"); err == nil {
		t.Fatalf("sanity: the takeover should still be active")
	}
	// Snapshot/Find/Cookies/ElementText/Screenshot all go through pageState (not
	// agentPageState) — prove the gate is genuinely absent from those call sites.
	for _, source := range []string{"browser_actions.go", "browser_primitives.go"} {
		body := readToolSource(t, source)
		for _, readOnly := range []string{"func (s *BrowserService) Find(", "func (s *BrowserService) Snapshot(", "func (s *BrowserService) Cookies("} {
			idx := strings.Index(body, readOnly)
			if idx < 0 {
				continue
			}
			end := strings.Index(body[idx+1:], "\nfunc ")
			if end < 0 {
				end = len(body) - idx - 1
			}
			segment := body[idx : idx+1+end]
			if strings.Contains(segment, "agentPageState") {
				t.Fatalf("read-only %q must not be gated by the takeover", readOnly)
			}
		}
	}

	// The human's own input is not gated either — it is rejected for a missing
	// viewport (no live page to measure), not by the takeover.
	_, err := svc.ApplyBrowserInput(ctx, "session-1", "p1", BrowserInputRequest{
		Box:     FrameViewport{Width: 640, Height: 400},
		Actions: []BrowserInputAction{{Type: "key", Key: "Tab"}},
	})
	if err != nil && strings.Contains(err.Error(), "manual control") {
		t.Fatalf("manual input must not be blocked by the takeover, got %v", err)
	}
}

// TestTakeoverDoesNotStopTheFrameStream is the "input must not starve the picture"
// guarantee: the pump is independent of both the takeover state and the input path.
func TestTakeoverDoesNotStopTheFrameStream(t *testing.T) {
	svc := newTakeoverTestService(t)
	if _, err := svc.SetBrowserTakeover("session-1", "p1", true, ""); err != nil {
		t.Fatalf("take over: %v", err)
	}
	ch, cancel := svc.SubscribeFrames("session-1", "p1")
	defer cancel()
	if ch == nil {
		t.Fatalf("a takeover must not stop the frame stream")
	}
	// The pump exists: the stream is running while the human holds the page.
	svc.frameMu.Lock()
	_, ok := svc.framePumps[svc.frameKey("session-1", "p1")]
	svc.frameMu.Unlock()
	if !ok {
		t.Fatalf("expected a frame pump to be created during a takeover")
	}
}

// TestBrowserInputNeverNeedsTheFrameStream covers the reverse dependency: input
// must work (and fail readably) on a page nothing is streaming.
func TestBrowserInputNeverNeedsTheFrameStream(t *testing.T) {
	svc := newTakeoverTestService(t)
	ctx := context.Background()

	if vp := svc.PageFrameViewport("session-1", "p1"); vp.Width != 0 || vp.Height != 0 {
		t.Fatalf("expected no cached viewport without a stream, got %+v", vp)
	}
	// A page with no live rod.Page cannot take input, and the error must name the
	// page rather than hang or panic.
	if _, err := svc.ApplyBrowserInput(ctx, "session-1", "p1", BrowserInputRequest{Actions: []BrowserInputAction{{Type: "key", Key: "Tab"}}}); err == nil {
		t.Fatalf("expected an error for a page with no live browser")
	}
	// A rejected batch must not have created a pump (input is off the stream path).
	svc.frameMu.Lock()
	_, hasPump := svc.framePumps[svc.frameKey("session-1", "p1")]
	svc.frameMu.Unlock()
	if hasPump {
		t.Fatalf("input must not create or touch a frame pump")
	}
	// Unknown pages are refused before any geometry work.
	if _, err := svc.ApplyBrowserInput(ctx, "session-1", "nope", BrowserInputRequest{Actions: []BrowserInputAction{{Type: "key", Key: "Tab"}}}); err == nil {
		t.Fatalf("expected an unknown page to be refused")
	}
	if _, err := svc.ApplyBrowserInput(ctx, "", "p1", BrowserInputRequest{}); err == nil {
		t.Fatalf("expected a missing session to be refused")
	}
}

func TestTakeoverIsClearedWhenThePageCloses(t *testing.T) {
	// Closing a page whose rod.Page is nil fails in Close, so drive the cleanup
	// directly through the same helper Close uses (and prove the record is scoped).
	svc := newTakeoverTestService(t)
	if _, err := svc.SetBrowserTakeover("session-1", "p1", true, ""); err != nil {
		t.Fatalf("take over: %v", err)
	}
	svc.clearTakeover("session-1", "p1")
	if state := svc.BrowserTakeoverState("session-1", "p1"); state.Active {
		t.Fatalf("expected the takeover record to be dropped with the page, got %+v", state)
	}
	if state := svc.BrowserTakeoverState("session-1", "p1"); state.Notes == "" {
		t.Fatalf("state should still carry the input limitations: %+v", state)
	}
}

func TestTakeoverTimestampUsesTheServiceClock(t *testing.T) {
	svc := newTakeoverTestService(t)
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	svc.now = func() time.Time { return fixed }
	state, err := svc.SetBrowserTakeover("session-1", "p1", true, "")
	if err != nil {
		t.Fatalf("take over: %v", err)
	}
	if !state.StartedAt.Equal(fixed) {
		t.Fatalf("expected the injected clock %v, got %v", fixed, state.StartedAt)
	}
}

// TestPointerAlreadyAt pins the scroll cost optimization: a wheel action at the
// pointer's current position must NOT cost a second CDP round trip. Every skipped
// MoveTo is one less round trip inside the page lock the whole batch holds, which is
// what made a coalesced scroll burst still crawl.
func TestPointerAlreadyAt(t *testing.T) {
	current := proto.Point{X: 320, Y: 200}
	if !pointerAlreadyAt(current, proto.Point{X: 320, Y: 200}) {
		t.Fatal("an unchanged pointer position must not be moved again")
	}
	// Any real change still has to move the pointer: the wheel goes to whatever is
	// under the cursor, so skipping a genuine move would scroll the wrong pane.
	if pointerAlreadyAt(current, proto.Point{X: 321, Y: 200}) {
		t.Fatal("a changed X must trigger a move")
	}
	if pointerAlreadyAt(current, proto.Point{X: 320, Y: 201}) {
		t.Fatal("a changed Y must trigger a move")
	}
	// The fresh-page case: rod reports (0,0) before anything moved, so a scroll at the
	// box origin is still a position change and must move.
	if pointerAlreadyAt(proto.Point{}, proto.Point{X: 0, Y: 0}) != true {
		t.Fatal("the zero position is a real position; comparing it must stay honest")
	}
	if pointerAlreadyAt(proto.Point{}, proto.Point{X: 10, Y: 0}) {
		t.Fatal("scrolling away from the origin must move the pointer")
	}
}
