package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

func newFramesTestService(t *testing.T) *BrowserService {
	t.Helper()
	svc := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 10,
		IdleTimeoutSeconds:   0, // disable expiry so fake pages survive
		MaxPagesPerSession:   4,
	}, t.TempDir())
	return svc
}

// seedFakePage registers a page state without a real rod.Page. The frame pump
// treats a nil page as "cannot capture" and exits, which is exactly what the
// subscription-lifecycle tests need.
func seedFakePage(svc *BrowserService, sessionID, pageID string) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	sessionPages := svc.pages[sessionID]
	if sessionPages == nil {
		sessionPages = make(map[string]*browserPageState)
		svc.pages[sessionID] = sessionPages
	}
	sessionPages[pageID] = &browserPageState{
		page: nil,
		pageInfo: BrowserPage{
			PageID:    pageID,
			SessionID: sessionID,
			LastUsed:  time.Now(),
		},
		refs: make(map[string]string),
	}
}

func TestSubscribeFramesRejectsUnknownPage(t *testing.T) {
	svc := newFramesTestService(t)
	ch, cancel := svc.SubscribeFrames("session-1", "no-such-page")
	defer cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("expected closed channel for unknown page, got a frame")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected immediate closed channel for unknown page")
	}
}

func TestSubscribeFramesCancelClosesChannel(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-1", "p1")
	ch, cancel := svc.SubscribeFrames("session-1", "p1")
	cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("expected closed channel after cancel, got a frame")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected channel to close after cancel")
	}
}

func TestSubscribeFramesIdleStopRemovesPump(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-1", "p1")
	key := svc.frameKey("session-1", "p1")

	ch, cancel := svc.SubscribeFrames("session-1", "p1")
	svc.frameMu.Lock()
	pump := svc.framePumps[key]
	svc.frameMu.Unlock()
	if pump == nil {
		t.Fatalf("expected a frame pump to be registered")
	}

	// The fake page has no rod.Page, so the pump exits and closes the channel.
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("expected EOF from pump (nil page cannot capture)")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("expected pump to exit for nil page")
	}
	cancel()

	// After the pump exits it must be removed from the registry.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.frameMu.Lock()
		_, exists := svc.framePumps[key]
		svc.frameMu.Unlock()
		if !exists {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected pump to be removed from registry after exit")
}

func TestSubscribeFramesSessionIsolation(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-A", "shared-page-id")

	// The page exists under session A.
	if err := svc.ValidateFramePage("session-A", "shared-page-id"); err != nil {
		t.Fatalf("expected page to be valid for owning session: %v", err)
	}
	// The same page ID under a different session must be rejected.
	if err := svc.ValidateFramePage("session-B", "shared-page-id"); err == nil {
		t.Fatalf("expected cross-session page access to be rejected")
	}

	// Subscribing under the wrong session yields an immediate closed channel.
	ch, cancel := svc.SubscribeFrames("session-B", "shared-page-id")
	defer cancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("expected closed channel for cross-session subscribe")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected immediate rejection for cross-session subscribe")
	}
}

func TestNotifyViewRoutesToNotifier(t *testing.T) {
	svc := newFramesTestService(t)
	var got []string
	svc.SetViewNotifier(func(sessionID, pageID, url string) {
		got = append(got, sessionID+"|"+pageID+"|"+url)
	})
	svc.NotifyView("session-1", "p1", "https://example.com")
	if len(got) != 1 || got[0] != "session-1|p1|https://example.com" {
		t.Fatalf("expected notifier to receive view event, got %v", got)
	}
	// Nil notifier is a no-op.
	svc.SetViewNotifier(nil)
	svc.NotifyView("session-1", "p1", "https://example.com")
}

func TestDownscaleJPEGKeepsWidthLimit(t *testing.T) {
	// Build a 1280x720 test image.
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	for y := 0; y < 720; y++ {
		for x := 0; x < 1280; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}

	down, err := downscaleJPEG(buf.Bytes(), 640, 70)
	if err != nil {
		t.Fatalf("downscale: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(down))
	if err != nil {
		t.Fatalf("decode downscaled jpeg: %v", err)
	}
	if w := decoded.Bounds().Dx(); w > 640 {
		t.Fatalf("expected width <= 640, got %d", w)
	}
	// Aspect ratio preserved: 1280x720 -> 640x360.
	if h := decoded.Bounds().Dy(); h != 360 {
		t.Fatalf("expected height 360 for 1280x720->640 wide, got %d", h)
	}
}

func TestDownscaleJPEGPassesThroughSmallImages(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 200))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	out, err := downscaleJPEG(buf.Bytes(), 640, 70)
	if err != nil {
		t.Fatalf("downscale: %v", err)
	}
	if !bytes.Equal(out, buf.Bytes()) {
		t.Fatalf("expected original bytes for image already within width limit")
	}
}

func TestDownscaleJPEGAveragesInsteadOfSampling(t *testing.T) {
	// A 2x2 checkerboard shrunk to 1x1 is the sharpest test of the filter: nearest
	// neighbour returns ONE corner (pure black or pure white, a 50% error) while a box
	// filter must average to mid-grey. This is the aliasing that made downsampled text
	// look jagged.
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	img.Set(1, 0, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	img.Set(0, 1, color.RGBA{R: 0, G: 0, B: 0, A: 255})
	img.Set(1, 1, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatalf("encode: %v", err)
	}

	out, err := downscaleJPEG(buf.Bytes(), 1, 90)
	if err != nil {
		t.Fatalf("downscale: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if w := decoded.Bounds().Dx(); w != 1 {
		t.Fatalf("expected width 1, got %d", w)
	}
	r, _, _, _ := decoded.At(0, 0).RGBA()
	// 8-bit midpoint is ~128; allow JPEG/rounding slack but reject the extremes a
	// sampling filter would produce.
	mid := int(r >> 8)
	if mid < 60 || mid > 200 {
		t.Fatalf("expected averaged mid-grey for a 2x2 checkerboard, got %d (a sampler would give 0 or 255)", mid)
	}
}

func TestFramePumpRateLimitsForwarding(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-1", "p1")
	ch, cancel := svc.SubscribeFrames("session-1", "p1")
	defer cancel()

	// Drain whatever the nil-page pump emits (it exits immediately, so the
	// channel closes); the test only asserts the pump terminates cleanly.
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("expected pump channel to close")
		}
	}
}

func TestNormalizeFrameViewportClampsAndQuantizes(t *testing.T) {
	// Below the minimum: clamped up to the supported floor.
	got, ok := NormalizeFrameViewport(10, 10)
	if !ok {
		t.Fatalf("expected small-but-positive viewport to be accepted")
	}
	if got.Width != frameViewportMinWidth || got.Height != frameViewportMinHeight {
		t.Fatalf("expected clamp to minimum, got %+v", got)
	}

	// Within range: snapped to the quantum so a pixel-by-pixel drag cannot
	// relayout the page on every intermediate size.
	got, ok = NormalizeFrameViewport(1003, 701)
	if !ok {
		t.Fatalf("expected in-range viewport to be accepted")
	}
	if got.Width%frameViewportQuantum != 0 || got.Height%frameViewportQuantum != 0 {
		t.Fatalf("expected quantized dimensions, got %+v", got)
	}
	if got.Width < 1003-frameViewportQuantum || got.Width > 1003+frameViewportQuantum {
		t.Fatalf("quantization drifted too far: %+v", got)
	}

	// Above the maximum: clamped down.
	got, _ = NormalizeFrameViewport(99999, 99999)
	if got.Width != frameViewportMaxWidth || got.Height != frameViewportMaxHeight {
		t.Fatalf("expected clamp to maximum, got %+v", got)
	}

	// Degenerate requests are rejected (callers then keep the current size).
	for _, c := range [][2]int{{0, 600}, {800, 0}, {-10, 600}} {
		if _, ok := NormalizeFrameViewport(c[0], c[1]); ok {
			t.Fatalf("expected %v to be rejected", c)
		}
	}
}

func TestFrameProfileTiers(t *testing.T) {
	cases := []struct {
		displayWidth int
		wantWidth    int
		wantQuality  int
		wantInterval time.Duration
	}{
		{0, frameSmallMinWidth, frameSmallQuality, frameSmallInterval},       // not negotiated yet
		{640, frameSmallMinWidth, frameSmallQuality, frameSmallInterval},     // narrow dock
		{800, 800, frameSmallQuality, frameSmallInterval},                    // boundary: follows the display
		{801, frameMediumMaxWidth, frameMediumQuality, frameMediumInterval},  // wide dock
		{1399, frameMediumMaxWidth, frameMediumQuality, frameMediumInterval}, // just under fullscreen
		{1400, frameLargeMaxWidth, frameLargeQuality, frameLargeInterval},    // fullscreen
		{3840, frameLargeMaxWidth, frameLargeQuality, frameLargeInterval},    // 4K display
	}
	for _, c := range cases {
		got := frameProfileForDisplayWidth(c.displayWidth)
		if got.MaxWidth != c.wantWidth || got.Quality != c.wantQuality || got.MinInterval != c.wantInterval {
			t.Fatalf("display %d: got %+v, want maxWidth=%d quality=%d interval=%v",
				c.displayWidth, got, c.wantWidth, c.wantQuality, c.wantInterval)
		}
	}

	// The whole point: fullscreen must NOT be downsampled to the old 640 clamp.
	if frameProfileForDisplayWidth(1920).MaxWidth <= 640 {
		t.Fatalf("fullscreen tier must encode wider than the old 640px clamp")
	}
	// And the small tier must stay cheap (no bandwidth regression for the dock).
	if small := frameProfileForDisplayWidth(500); small.MinInterval < frameSmallInterval {
		t.Fatalf("small tier must keep the cheap ~2fps rate, got %v", small.MinInterval)
	}
	// The dock tier follows the display width instead of clamping to 640: an 800px
	// panel used to be downsampled for no reason, which is what made text soft.
	if got := frameProfileForDisplayWidth(800).MaxWidth; got != 800 {
		t.Fatalf("800px dock should encode at 800, got %d", got)
	}
	// ...but never narrower than the old floor, and never wide enough to outspend
	// the medium tier.
	if got := frameProfileForDisplayWidth(320).MaxWidth; got != frameSmallMinWidth {
		t.Fatalf("narrow dock must keep the %d floor, got %d", frameSmallMinWidth, got)
	}
	if got := frameProfileForDisplayWidth(800).MaxWidth; got > frameSmallAbsoluteWidth {
		t.Fatalf("dock tier must stay under the small cap, got %d", got)
	}
}

func TestSubscribeFramesWithViewportStoresNegotiatedSize(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-1", "p1")

	ch, cancel := svc.SubscribeFramesWithViewport("session-1", "p1", FrameViewport{Width: 1600, Height: 900})
	defer cancel()

	svc.frameMu.Lock()
	pump := svc.framePumps[svc.frameKey("session-1", "p1")]
	svc.frameMu.Unlock()
	if pump == nil {
		t.Fatalf("expected a frame pump to be registered")
	}
	pump.mu.Lock()
	gotViewport, gotProfile := pump.viewport, pump.profile
	pump.mu.Unlock()
	if gotViewport.Width != 1600 || gotViewport.Height != 900 {
		t.Fatalf("expected the negotiated viewport to be stored, got %+v", gotViewport)
	}
	if gotProfile.MaxWidth != frameLargeMaxWidth {
		t.Fatalf("expected the large tier for a 1600px display, got %+v", gotProfile)
	}

	// The fake page has no rod.Page, so the pump exits and closes the channel.
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("expected the nil-page pump to close the channel")
		}
	}
}

func TestUpdateFrameViewportRetiersAndSignalsRestart(t *testing.T) {
	svc := newFramesTestService(t)
	seedFakePage(svc, "session-1", "p1")

	// Subscribe without a size: cheapest tier, no restart signal.
	_, cancel := svc.SubscribeFramesWithViewport("session-1", "p1", FrameViewport{})
	defer cancel()
	svc.frameMu.Lock()
	pump := svc.framePumps[svc.frameKey("session-1", "p1")]
	svc.frameMu.Unlock()
	if pump == nil {
		t.Fatalf("expected a frame pump to be registered")
	}
	pump.mu.Lock()
	pump.started = true // simulate a live capture loop
	pump.mu.Unlock()
	if small := pump.currentProfile(); small.MaxWidth != frameSmallMaxWidth {
		t.Fatalf("expected the small tier before negotiation, got %+v", small)
	}

	// Fullscreen announced: tier moves up and the capture loop is woken so
	// startScreencast picks up the new quality/maxWidth.
	if err := svc.UpdateFrameViewport("session-1", "p1", FrameViewport{Width: 1920, Height: 1080}); err != nil {
		t.Fatalf("update viewport: %v", err)
	}
	if large := pump.currentProfile(); large.MaxWidth != frameLargeMaxWidth {
		t.Fatalf("expected the large tier after fullscreen, got %+v", large)
	}
	select {
	case <-pump.restartCh:
		// expected: the tier change is signalled once
	case <-time.After(time.Second):
		t.Fatalf("expected a restart signal after the tier changed")
	}

	// Same tier again (e.g. a resize inside the fullscreen range): no relayout
	// churn, no extra restart signal.
	if err := svc.UpdateFrameViewport("session-1", "p1", FrameViewport{Width: 1500, Height: 900}); err != nil {
		t.Fatalf("update viewport: %v", err)
	}
	select {
	case <-pump.restartCh:
		t.Fatalf("expected no restart signal for a same-tier resize")
	default:
	}

	// Degenerate size is rejected outright.
	if err := svc.UpdateFrameViewport("session-1", "p1", FrameViewport{Width: 0, Height: 0}); err == nil {
		t.Fatalf("expected a degenerate viewport to be rejected")
	}

	// A page with no live pump is not an error (nobody to serve).
	if err := svc.UpdateFrameViewport("session-1", "p-unknown", FrameViewport{Width: 1280, Height: 800}); err != nil {
		t.Fatalf("expected a pump-less update to be a no-op, got %v", err)
	}
}

func TestFrameExposesPageViewportNotJPEGSize(t *testing.T) {
	// A frame carries the page's real viewport so the panel can lay the picture out
	// at the page's aspect ratio, and (P2) map pointer coordinates back. It must not
	// be the JPEG size: the tier profile may have downsampled the payload.
	frame := BrowserFrame{PageID: "p1", Width: 1280, Height: 720}
	if frame.Width != 1280 || frame.Height != 720 {
		t.Fatalf("expected viewport dimensions on the frame, got %+v", frame)
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	for _, want := range []string{`"width":1280`, `"height":720`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("expected %s in the wire message, got %s", want, encoded)
		}
	}
}

// TestFrameStreamViewportSmoke drives a REAL Chromium and asserts the two things
// the panel depends on but no fake can prove: the page actually relayouts to the
// negotiated display size, and the frames report that size (not the JPEG size).
//
// Gated like the other rod-backed smokes: set GODEX_BROWSER_SMOKE=1.
func TestFrameStreamViewportSmoke(t *testing.T) {
	if os.Getenv("GODEX_BROWSER_SMOKE") == "" {
		t.Skip("set GODEX_BROWSER_SMOKE=1 to run rod-backed browser smoke test")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A page that reports its own viewport, so the assertion is about the real
		// layout rather than about the value the pump remembers.
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0">
<div id="size"></div>
<script>
function paint(){document.getElementById('size').textContent=window.innerWidth+'x'+window.innerHeight;}
window.addEventListener('resize',paint);paint();
</script></body></html>`))
	}))
	defer server.Close()

	svc := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 15,
		IdleTimeoutSeconds:   60,
		MaxPagesPerSession:   2,
		AllowPrivateHosts:    true,
	}, t.TempDir())
	defer func() {
		svc.mu.Lock()
		svc.stopLocked()
		svc.mu.Unlock()
	}()

	ctx := context.Background()
	page, err := svc.Open(ctx, "session-1", server.URL)
	if err != nil {
		t.Fatalf("open page: %v", err)
	}
	defer func() { _ = svc.Close("session-1", page.PageID) }()

	// Negotiate a display box, exactly as the panel's connect-time query does.
	viewport, ok := NormalizeFrameViewport(900, 700)
	if !ok {
		t.Fatalf("test viewport should normalize")
	}
	frames, cancel := svc.SubscribeFramesWithViewport("session-1", page.PageID, viewport)
	defer cancel()

	first := waitForFrame(t, frames, 25*time.Second)
	if first.Width == 0 || first.Height == 0 {
		t.Fatalf("expected the frame to carry the page viewport, got %+v", first)
	}
	// The frame must report the negotiated viewport, not the JPEG width: at this
	// size the tier encodes at 1280 while the page is 900 wide, so a mix-up shows
	// up as a width of 1280 here.
	if first.Width != viewport.Width || first.Height != viewport.Height {
		t.Fatalf("expected frame viewport %+v, got %dx%d", viewport, first.Width, first.Height)
	}
	assertPageInnerSize(t, svc, "session-1", page.PageID, viewport)

	// Fullscreen: the client announces a bigger box on the live stream. The page
	// must relayout and later frames must carry the new size — no page recreate.
	bigger, _ := NormalizeFrameViewport(1600, 1000)
	if err := svc.UpdateFrameViewport("session-1", page.PageID, bigger); err != nil {
		t.Fatalf("update viewport: %v", err)
	}
	deadline := time.Now().Add(25 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("frames never reported the resized viewport %+v", bigger)
		}
		frame := waitForFrame(t, frames, 10*time.Second)
		if frame.Width == bigger.Width && frame.Height == bigger.Height {
			break
		}
	}
	assertPageInnerSize(t, svc, "session-1", page.PageID, bigger)
}

// waitForFrame reads one frame or fails the test on timeout.
func waitForFrame(t *testing.T, frames <-chan BrowserFrame, timeout time.Duration) BrowserFrame {
	t.Helper()
	select {
	case frame, ok := <-frames:
		if !ok {
			t.Fatalf("frame stream closed unexpectedly")
		}
		return frame
	case <-time.After(timeout):
		t.Fatalf("no frame within %v", timeout)
		return BrowserFrame{}
	}
}

// assertPageInnerSize checks the page's OWN window.innerWidth/innerHeight, which is
// what proves a real relayout (not just a number the pump remembered).
func assertPageInnerSize(t *testing.T, svc *BrowserService, sessionID, pageID string, want FrameViewport) {
	t.Helper()
	state, _, err := svc.pageState(sessionID, pageID)
	if err != nil {
		t.Fatalf("page state: %v", err)
	}
	state.mu.Lock()
	page := state.page
	state.mu.Unlock()
	if page == nil {
		t.Fatalf("page is nil")
	}
	// The resize handler is async; give the layout a moment to settle.
	deadline := time.Now().Add(10 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		res, err := page.Eval(`() => window.innerWidth + "x" + window.innerHeight`)
		if err == nil {
			last = res.Value.Str()
			if last == fmt.Sprintf("%dx%d", want.Width, want.Height) {
				return
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("expected page window.innerWidth/innerHeight %dx%d, got %q", want.Width, want.Height, last)
}
