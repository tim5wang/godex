package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// BrowserFrame is one frame of a remote screen (today: a browser page) plus the
// identity/metadata that goes with it. Sent over the frame-stream WebSocket.
//
// The message shape is deliberately codec-agnostic: `codec` names the payload
// encoding and empty means jpeg (the only encoding produced today). The payload
// field keeps its historical name `jpeg` so existing clients stay compatible;
// a future HEVC/H.265 or AV1 transport can set codec and reuse the same field
// without changing the contract or the consumers.
type BrowserFrame struct {
	PageID string `json:"page_id"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Codec  string `json:"codec,omitempty"`
	JPEG   []byte `json:"jpeg"`
	// Width/Height are the page's REAL viewport size in CSS pixels (what the
	// page laid itself out against), NOT the size of the JPEG payload: captured
	// frames may be downsampled by the tier profile. A display surface needs the
	// ratio to lay the image out without letterboxing, and a future input channel
	// needs it to map pointer coordinates back onto the page (P2).
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

// frameCodecOrJPEG normalizes an empty codec to the current default. Callers
// that publish frames use it so an unset field never reaches the wire as "".
func frameCodecOrJPEG(codec string) string {
	if strings.TrimSpace(codec) == "" {
		return "jpeg"
	}
	return strings.TrimSpace(codec)
}

// Frame-viewport negotiation -------------------------------------------------
//
// The frame stream used to be a fixed 640px / q70 / 500ms pipeline, which made
// every surface — a 320px dock and a fullscreen window — look equally like a
// thumbnail. The fix is to let the CLIENT tell the server how large it displays
// the picture, and to make encoding follow that size instead of a constant.

// FrameViewport is a display size requested by a frame-stream client: the CSS
// pixel box the panel will render the page into.
type FrameViewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

const (
	// frameViewportMinWidth/Height reject degenerate boxes (a collapsed dock or a
	// client bug) that would otherwise relayout the page into a sliver.
	frameViewportMinWidth  = 320
	frameViewportMinHeight = 200
	frameViewportMaxWidth  = 3840
	frameViewportMaxHeight = 2400
	// frameViewportQuantum snaps requested sizes to a step. Resizing a window
	// fires a stream of sizes; each distinct size re-lays out the page (responsive
	// CSS re-evaluates). Snapping keeps a drag from triggering a relayout per
	// pixel — combined with the client's debounce and the pump's "changed" check,
	// only real tier moves reach CDP.
	frameViewportQuantum = 16
)

// defaultFrameViewport is the viewport a page is created with (and the fallback
// when a client has not negotiated a size yet): a desktop-sized surface, not the
// headless default, so the first frame already matches the panel.
func defaultFrameViewport() FrameViewport {
	return FrameViewport{Width: 1280, Height: 800}
}

// NormalizeFrameViewport clamps a client-requested viewport into the supported
// range and snaps it to frameViewportQuantum. Returns false for a degenerate
// request (missing/zero/negative dimensions), which callers treat as "keep the
// current size".
func NormalizeFrameViewport(width, height int) (FrameViewport, bool) {
	if width <= 0 || height <= 0 {
		return FrameViewport{}, false
	}
	return FrameViewport{
		Width:  quantizeViewportDim(width, frameViewportMinWidth, frameViewportMaxWidth),
		Height: quantizeViewportDim(height, frameViewportMinHeight, frameViewportMaxHeight),
	}, true
}

func quantizeViewportDim(value, min, max int) int {
	if value <= min {
		// Clamping produces the supported floor exactly, not a rounded-up value
		// (rounding 200 to 208 would make "the minimum" depend on the quantum).
		return min
	}
	if value >= max {
		return max
	}
	// Round to the nearest quantum, staying inside the supported range.
	q := (value + frameViewportQuantum/2) / frameViewportQuantum * frameViewportQuantum
	if q < min {
		q = min
	}
	if q > max {
		q = max
	}
	return q
}

// Frame encoding tiers -------------------------------------------------------
//
// A tier = one (maxWidth, quality, min interval) triple. Thresholds are on the
// DISPLAY width the client reports, because that is the only number that says
// how many pixels a human actually sees:
//
//	display width <= 800   -> small  : 640..960 q70  500ms  (~2 fps)  narrow dock
//	800 < width  < 1400    -> medium : 1280px q78  250ms  (~4 fps)  wide dock
//	display width >= 1400  -> large  : 1920px q82  130ms  (~7 fps)  fullscreen
//
// The dock tier encodes at the display width (not a flat 640), because
// downsampling an 800px panel to 640 throws away pixels the human can see and
// the resample is what made text look soft. It is capped at 960 so a wide dock
// still cannot outspend the medium tier. At/above 1400 nothing is downsampled
// further unless the page is wider than 1920 (a 4K device).
const (
	frameSmallMaxDisplayWidth = 800
	frameLargeMinDisplayWidth = 1400

	// The dock tier used to encode at a flat 640 no matter how wide the dock was,
	// so an 800px panel paid a resample for pixels it had room to show. Follow the
	// display instead, floored at the old width (narrow docks are unchanged) and
	// capped so a wide-but-still-small dock cannot run away.
	frameSmallMinWidth      = 640
	frameSmallAbsoluteWidth = 960
	frameSmallQuality       = 70
	frameSmallInterval      = 500 * time.Millisecond

	// Kept for the un-negotiated case and for callers that only need "the cheapest
	// budget": the small tier's floor.
	frameSmallMaxWidth = frameSmallMinWidth

	frameMediumMaxWidth = 1280
	frameMediumQuality  = 78
	frameMediumInterval = 250 * time.Millisecond

	frameLargeMaxWidth = 1920
	frameLargeQuality  = 82
	frameLargeInterval = 130 * time.Millisecond
)

// frameProfile is the encoding budget for one display tier.
type frameProfile struct {
	// MaxWidth is the screencast/screenshot downsampling target width in pixels.
	MaxWidth int
	// Quality is the JPEG quality passed to CDP and to downscaleJPEG.
	Quality int
	// MinInterval is the minimum interval between forwarded frames.
	MinInterval time.Duration
}

// frameProfileForDisplayWidth selects the tier for a display width. A zero or
// unknown width means "no client size yet" and gets the cheapest tier: the
// smallest cost on the CDP bus until a real surface asks for more.
func frameProfileForDisplayWidth(width int) frameProfile {
	switch {
	case width >= frameLargeMinDisplayWidth:
		return frameProfile{MaxWidth: frameLargeMaxWidth, Quality: frameLargeQuality, MinInterval: frameLargeInterval}
	case width > frameSmallMaxDisplayWidth:
		return frameProfile{MaxWidth: frameMediumMaxWidth, Quality: frameMediumQuality, MinInterval: frameMediumInterval}
	default:
		return frameProfile{MaxWidth: frameSmallWidthForDisplay(width), Quality: frameSmallQuality, MinInterval: frameSmallInterval}
	}
}

// frameSmallWidthForDisplay picks the dock tier's encode width from the display
// width: never narrower than the old 640, never wider than the small cap.
func frameSmallWidthForDisplay(displayWidth int) int {
	if displayWidth <= frameSmallMinWidth {
		return frameSmallMinWidth
	}
	if displayWidth > frameSmallAbsoluteWidth {
		return frameSmallAbsoluteWidth
	}
	return displayWidth
}

// defaultFrameIdleTimeout stops the capture loop when no subscriber has been
// attached for this long (idle auto-stop). Exposed as a var so tests can
// shorten it.
var defaultFrameIdleTimeout = 30 * time.Second

// framePump streams frames for one (session, page) pair to all attached
// subscribers. It prefers CDP screencast (Page.startScreencast, native JPEG
// frames) and falls back to a captureScreenshot loop when screencast is
// unavailable.
//
// The pump also owns the page's VIEWPORT: clients report the box they render
// into, the pump applies it through Emulation.setDeviceMetricsOverride and picks
// the matching encoding tier. Applying a new size relayouts the page (responsive
// CSS re-evaluates), so it happens only when the clamped/quantized size actually
// changes, and the capture loop is restarted to pick up the new tier — never per
// frame.
type framePump struct {
	service   *BrowserService
	sessionID string
	pageID    string

	mu         sync.Mutex
	subs       map[chan BrowserFrame]struct{}
	lastSent   time.Time
	lastActive time.Time
	started    bool
	done       chan struct{}

	// viewport is the display size currently requested by clients (zero =
	// not negotiated yet). appliedViewport is the size last pushed to CDP, so
	// the pump can skip redundant overrides; lastViewport caches the measured
	// page layout so frames do not cost an extra CDP call each; profile is the
	// encoding tier derived from viewport.Width.
	viewport        FrameViewport
	appliedViewport FrameViewport
	lastViewport    FrameViewport
	profile         frameProfile

	// restartCh wakes the capture loop when the encoding tier changes. Buffered
	// (size 1) so a burst of resizes collapses into one restart.
	restartCh chan struct{}
}

func (s *BrowserService) frameKey(sessionID, pageID string) string {
	return sessionID + "\x00" + pageID
}

// SetViewNotifier installs a callback that receives browser.view events
// (sessionID, pageID, url) whenever the browser tool operates on a page.
// The backend wires this to the session event stream for frontend
// auto-activation of the Browser panel.
func (s *BrowserService) SetViewNotifier(fn func(sessionID, pageID, url string)) {
	s.mu.Lock()
	s.viewNotifier = fn
	s.mu.Unlock()
}

// ValidateFramePage reports whether a page exists in a session. It is the
// session-ownership gate for the frame-stream WS endpoint: a page belongs to
// exactly one session, so requesting another session's page ID fails here and
// prevents cross-session peeking.
func (s *BrowserService) ValidateFramePage(sessionID, pageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.pageStateLocked(sessionID, pageID)
	return err
}

// NotifyView reports that the browser tool operated on a page. It is called
// by the tool layer after successful page-affecting actions; the notifier is
// optional (nil is a no-op).
func (s *BrowserService) NotifyView(sessionID, pageID, url string) {
	s.mu.Lock()
	fn := s.viewNotifier
	s.mu.Unlock()
	if fn != nil {
		fn(sessionID, pageID, url)
	}
}

// SetStepNotifier installs a callback that receives every executed browser
// script primitive (op, target, ok, ms). The backend wires this to the session
// event stream so the Browser panel can render a live action log rather than
// only the resulting frames.
func (s *BrowserService) SetStepNotifier(fn func(sessionID string, step BrowserStep)) {
	s.mu.Lock()
	s.stepNotifier = fn
	s.mu.Unlock()
}

// NotifyStep reports one executed script primitive. Satisfies browserStepSink
// so RunBrowserScript can stream progress without a nil check at every call
// site.
func (s *BrowserService) NotifyStep(sessionID string, step BrowserStep) {
	s.mu.Lock()
	fn := s.stepNotifier
	s.mu.Unlock()
	if fn != nil {
		fn(sessionID, step)
	}
}

// SubscribeFrames returns a channel of downsampled JPEG frames for a page in a
// session, plus a cancel func. The stream is per (session, page): the caller
// must already be authorized for the session (session ownership is enforced at
// the WS layer). Frames stop automatically when idle for frameIdleTimeout.
//
// No client viewport is announced: the pump keeps whatever size the page already
// has and encodes at the cheapest tier. Clients that know their display size
// should call SubscribeFramesWithViewport instead.
func (s *BrowserService) SubscribeFrames(sessionID, pageID string) (<-chan BrowserFrame, func()) {
	return s.SubscribeFramesWithViewport(sessionID, pageID, FrameViewport{})
}

// SubscribeFramesWithViewport is SubscribeFrames plus an initial display size
// (zero = unknown). The size is applied to the page viewport once, before the
// first frame is captured, so the very first frame already matches the panel.
func (s *BrowserService) SubscribeFramesWithViewport(sessionID, pageID string, viewport FrameViewport) (<-chan BrowserFrame, func()) {
	// Pull in pages an external driver (playwright-mcp over a shared CDP
	// endpoint) created, before resolving the page: without this the stream
	// 404s on exactly the setup the preview panel is meant to observe.
	s.maybeAdoptBeforeFrame(sessionID)

	s.mu.Lock()
	if _, err := s.pageStateLocked(sessionID, pageID); err != nil {
		s.mu.Unlock()
		// Invalid or unknown page: return a closed channel so consumers see
		// an immediate EOF instead of hanging.
		closed := make(chan BrowserFrame)
		close(closed)
		return closed, func() {}
	}
	s.mu.Unlock()

	key := s.frameKey(sessionID, pageID)
	s.frameMu.Lock()
	pump := s.framePumps[key]
	if pump != nil {
		select {
		case <-pump.done:
			pump = nil // stale pump (idle/closed): start a fresh one
		default:
		}
	}
	if pump == nil {
		pump = &framePump{
			service:   s,
			sessionID: sessionID,
			pageID:    pageID,
			subs:      make(map[chan BrowserFrame]struct{}),
			done:      make(chan struct{}),
			restartCh: make(chan struct{}, 1),
		}
		s.framePumps[key] = pump
	}
	ch := make(chan BrowserFrame, 4)
	pump.mu.Lock()
	pump.subs[ch] = struct{}{}
	pump.lastActive = time.Now()
	if viewport.Width > 0 && viewport.Height > 0 {
		pump.setViewportLocked(viewport)
	}
	start := !pump.started
	pump.started = true
	pump.mu.Unlock()
	if start {
		go pump.run()
	}
	s.frameMu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			s.frameMu.Lock()
			pump.mu.Lock()
			if _, ok := pump.subs[ch]; ok {
				delete(pump.subs, ch)
				close(ch)
			}
			pump.mu.Unlock()
			s.frameMu.Unlock()
		})
	}
	return ch, cancel
}

// setViewportLocked records a new requested display size and signals the
// capture loop when the encoding tier changed. Caller holds p.mu.
func (p *framePump) setViewportLocked(viewport FrameViewport) {
	if viewport.Width <= 0 || viewport.Height <= 0 {
		return
	}
	if p.viewport == viewport {
		return
	}
	oldProfile := p.profile
	p.viewport = viewport
	p.profile = frameProfileForDisplayWidth(viewport.Width)
	if p.started && oldProfile != p.profile {
		select {
		case p.restartCh <- struct{}{}:
		default:
		}
	}
}

// UpdateFrameViewport announces a new display size for a streaming page. It is
// the runtime half of the negotiation: the client's container changed (open,
// fullscreen, exit fullscreen, resize) and the server re-tiers without
// recreating the page or dropping subscribers.
//
// A page with no live pump is not an error: the size is stored on the pump when
// it is created, and a page that never streams simply keeps its current viewport
// (there is no subscriber to serve).
func (s *BrowserService) UpdateFrameViewport(sessionID, pageID string, viewport FrameViewport) error {
	viewport, ok := NormalizeFrameViewport(viewport.Width, viewport.Height)
	if !ok {
		return fmt.Errorf("invalid frame viewport %dx%d", viewport.Width, viewport.Height)
	}
	key := s.frameKey(sessionID, pageID)
	s.frameMu.Lock()
	pump := s.framePumps[key]
	s.frameMu.Unlock()
	if pump == nil {
		return nil
	}
	pump.mu.Lock()
	pump.setViewportLocked(viewport)
	pump.mu.Unlock()
	return nil
}

// targetViewport returns the viewport to apply and the encoding tier to use.
// With no negotiated size the page keeps its own viewport (returned as zero) and
// the cheapest tier is used.
func (p *framePump) targetViewport() (FrameViewport, frameProfile) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.viewport, frameProfileForDisplayWidth(p.viewport.Width)
}

// markViewportApplied records the viewport last pushed to CDP and reports
// whether it differs from the requested one (i.e. an override is needed).
func (p *framePump) needsViewportApply() (FrameViewport, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.viewport.Width <= 0 || p.viewport.Height <= 0 {
		return FrameViewport{}, false
	}
	if p.viewport == p.appliedViewport {
		return FrameViewport{}, false
	}
	return p.viewport, true
}

func (p *framePump) markViewportApplied(viewport FrameViewport) {
	p.mu.Lock()
	p.appliedViewport = viewport
	p.mu.Unlock()
}

// restartRequested reports whether the tier changed and consumes the signal.
func (p *framePump) restartRequested() bool {
	select {
	case <-p.restartCh:
		return true
	default:
		return false
	}
}

// applyNegotiatedViewport pushes the negotiated size to the page through CDP.
// It is called once per capture-loop iteration (not per frame) and is a no-op
// when the size has not changed.
func (p *framePump) applyNegotiatedViewport(page *rod.Page) {
	viewport, ok := p.needsViewportApply()
	if !ok {
		return
	}
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// DeviceScaleFactor 1 keeps CSS pixels == frame pixels, so the width/height
	// advertised on the wire map 1:1 onto page coordinates (the basis a future
	// input channel needs). Mobile stays false: this is a desktop page.
	err := page.Context(callCtx).SetViewport(&proto.EmulationSetDeviceMetricsOverride{
		Width:             viewport.Width,
		Height:            viewport.Height,
		DeviceScaleFactor: 1,
		Mobile:            false,
	})
	if err != nil {
		log.Printf("framePump %s: set device metrics %dx%d failed: %v", p.frameKey(), viewport.Width, viewport.Height, err)
		return
	}
	p.markViewportApplied(viewport)
	// Read the layout once, right after the override lands: the page may apply its
	// own scrolling/zoom rules, and the frames from here on reuse this value
	// instead of paying a CDP roundtrip per frame.
	p.refreshViewportSize(page)
}

// refreshViewportSize caches the page's real CSS viewport (what the page laid
// itself out against). Called when the viewport is applied and once per capture
// loop — never per frame: getLayoutMetrics is another CDP roundtrip and the frame
// pump exists to keep that bus quiet.
func (p *framePump) refreshViewportSize(page *rod.Page) {
	size := FrameViewport{}
	if page != nil {
		callCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		res, err := proto.PageGetLayoutMetrics{}.Call(page.Context(callCtx))
		cancel()
		if err == nil {
			if vp := res.CSSLayoutViewport; vp != nil && vp.ClientWidth > 0 && vp.ClientHeight > 0 {
				size = FrameViewport{Width: vp.ClientWidth, Height: vp.ClientHeight}
			} else if vp := res.LayoutViewport; vp != nil && vp.ClientWidth > 0 && vp.ClientHeight > 0 {
				size = FrameViewport{Width: vp.ClientWidth, Height: vp.ClientHeight}
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if size.Width > 0 && size.Height > 0 {
		p.lastViewport = size
	}
}

// ensureViewportSize measures the page layout only when nothing is cached yet.
func (p *framePump) ensureViewportSize(page *rod.Page) {
	p.mu.Lock()
	known := p.lastViewport.Width > 0 && p.lastViewport.Height > 0
	p.mu.Unlock()
	if known {
		return
	}
	p.refreshViewportSize(page)
}

// frameViewport returns the cached page viewport stamped on the frames. Fallback
// order: the last measured layout, then the size the pump applied, then the
// client-requested size. Never the JPEG size — the payload may be downsampled by
// the tier profile.
func (p *framePump) frameViewport() FrameViewport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastViewport.Width > 0 && p.lastViewport.Height > 0 {
		return p.lastViewport
	}
	if p.appliedViewport.Width > 0 && p.appliedViewport.Height > 0 {
		return p.appliedViewport
	}
	return p.viewport
}

// setPageViewport applies a display viewport to a page through CDP
// (Emulation.setDeviceMetricsOverride). Used both when a page is created (so the
// very first layout already matches the panel) and by the frame pump when the
// client negotiates a new size. DeviceScaleFactor stays 1 so CSS pixels and frame
// pixels are the same unit.
func setPageViewport(page *rod.Page, viewport FrameViewport) error {
	if page == nil || viewport.Width <= 0 || viewport.Height <= 0 {
		return fmt.Errorf("invalid viewport %dx%d", viewport.Width, viewport.Height)
	}
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return page.Context(callCtx).SetViewport(&proto.EmulationSetDeviceMetricsOverride{
		Width:             viewport.Width,
		Height:            viewport.Height,
		DeviceScaleFactor: 1,
		Mobile:            false,
	})
}

// run drives the frame pump until idle-stop, page close, or service shutdown.
func (p *framePump) run() {
	defer func() {
		// Remove from the registry first, then close the remaining subscriber
		// channels: a concurrent SubscribeFrames either sees the pump (stale,
		// via done) or creates a fresh one after the registry removal.
		p.service.frameMu.Lock()
		delete(p.service.framePumps, p.frameKey())
		p.service.frameMu.Unlock()
		p.mu.Lock()
		for ch := range p.subs {
			close(ch)
		}
		p.subs = make(map[chan BrowserFrame]struct{})
		p.mu.Unlock()
		close(p.done)
	}()

	for {
		// Prefer CDP screencast (native, low overhead, headless-friendly).
		switch p.runScreencast() {
		case screencastFinished:
			return
		case screencastRestart:
			// The encoding tier changed while streaming: startScreencast bakes
			// quality/maxWidth in, so the stream restarts with the new tier.
			// The page itself is NOT recreated.
			continue
		default:
			// Screencast unavailable: fall back to the screenshot loop.
			p.runScreenshotLoop()
			return
		}
	}
}

// screencastOutcome tells run() what to do after runScreencast returns.
type screencastOutcome int

const (
	// screencastUnavailable: screencast could not start (or died) — fall back.
	screencastUnavailable screencastOutcome = iota
	// screencastFinished: the stream ended for good (idle stop / page gone).
	screencastFinished
	// screencastRestart: the client changed the display tier; restart screencast.
	screencastRestart
)

func (p *framePump) frameKey() string { return p.service.frameKey(p.sessionID, p.pageID) }

// runScreencast starts Page.startScreencast and forwards native JPEG frames.
// Returns screencastFinished when the stream ran to completion (or stopped),
// screencastRestart when the display tier changed and the caller should start a
// new screencast with the new quality/width, and screencastUnavailable when
// screencast could not be started so the caller falls back to screenshots.
func (p *framePump) runScreencast() screencastOutcome {
	state, _, err := p.service.pageState(p.sessionID, p.pageID)
	if err != nil {
		return screencastUnavailable
	}
	state.mu.Lock()
	page := state.page
	state.mu.Unlock()
	if page == nil {
		return screencastUnavailable
	}

	// Apply the client's negotiated viewport BEFORE starting the screencast so
	// the first streamed frame already has the right layout, then encode at the
	// tier matching that size.
	p.applyNegotiatedViewport(page)
	// A stream that starts with no negotiated size (an old client, or a page no
	// panel has claimed yet) still has to report its real viewport: measure once
	// here, so the per-frame path never pays a CDP call.
	p.ensureViewportSize(page)
	_, profile := p.targetViewport()
	quality := profile.Quality
	maxWidth := profile.MaxWidth
	start := proto.PageStartScreencast{
		Format:   proto.PageStartScreencastFormatJpeg,
		Quality:  &quality,
		MaxWidth: &maxWidth,
	}
	// Bound the screencast start: rod calls without a deadline can hang on
	// some headless builds, which would stall the pump before the first-frame
	// guard below ever runs. Mirror the per-action timeout used by every other
	// browser operation (state.page.Context(actionCtx)).
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := start.Call(page.Context(callCtx)); err != nil {
		log.Printf("framePump %s: startScreencast failed: %v (fallback to screenshots)", p.frameKey(), err)
		return screencastUnavailable
	}
	defer func() { _ = proto.PageStopScreencast{}.Call(page) }()

	// Screencast frames arrive as Page.screencastFrame events. The channel is
	// closed by rod when the page is closed or the underlying browser session
	// ends, which is how we learn the page is gone.
	frameCh := page.Event()
	idleTicker := time.NewTicker(time.Second)
	defer idleTicker.Stop()
	// First-frame guard: some headless Chromium builds accept
	// Page.startScreencast but never deliver a single frame event. If the
	// first frame does not arrive within the grace period, stop screencast and
	// return false so the caller falls back to the screenshot loop — without
	// this guard the pump blocks forever and the frame stream never starts.
	firstFrameTimer := time.NewTimer(3 * time.Second)
	defer firstFrameTimer.Stop()
	for {
		select {
		case <-idleTicker.C:
			if p.idleExceeded() {
				log.Printf("framePump %s: screencast idle stop", p.frameKey())
				return screencastFinished
			}
		case <-firstFrameTimer.C:
			// No frame within the grace period: screencast is not producing
			// frames on this browser — fall back to captureScreenshot.
			log.Printf("framePump %s: screencast no first frame within 3s, falling back", p.frameKey())
			return screencastUnavailable
		case <-p.restartCh:
			// The client moved to another display tier (open / fullscreen /
			// exit fullscreen). quality and maxWidth are baked into
			// startScreencast, so restart it — the page keeps running.
			log.Printf("framePump %s: display tier changed, restarting screencast", p.frameKey())
			return screencastRestart
		case msg, ok := <-frameCh:
			if !ok {
				// Headless Chromium accepts Page.startScreencast but may never
				// deliver screencastFrame events — the rod event channel closes
				// immediately. That is NOT "page gone": treat it as screencast
				// unavailable and fall back to the screenshot loop (return false),
				// otherwise run() returns early and the frame stream dies with
				// a 1006 close right after the WS handshake.
				log.Printf("framePump %s: screencast event channel closed, falling back to screenshots", p.frameKey())
				return screencastUnavailable
			}
			var frame proto.PageScreencastFrame
			if !msg.Load(&frame) {
				continue
			}
			// Ack is required for Chrome to keep delivering frames.
			_ = proto.PageScreencastFrameAck{SessionID: frame.SessionID}.Call(page)
			viewport := p.frameViewport()
			p.forward(BrowserFrame{
				PageID: p.pageID,
				Codec:  frameCodecOrJPEG("jpeg"),
				JPEG:   frame.Data,
				Width:  viewport.Width,
				Height: viewport.Height,
			})
			// First frame delivered: screencast works, disarm the guard.
			if !firstFrameTimer.Stop() {
				select {
				case <-firstFrameTimer.C:
				default:
				}
			}
		}
	}
}

// runScreenshotLoop captures a downsampled screenshot at the tier's rate. The
// ticker is re-created when the client moves to another display tier, so the
// fallback path honours the same small/large split as screencast instead of being
// pinned to one interval.
func (p *framePump) runScreenshotLoop() {
	state, _, err := p.service.pageState(p.sessionID, p.pageID)
	if err != nil {
		log.Printf("framePump %s: screenshot loop pageState error: %v", p.frameKey(), err)
		return
	}
	state.mu.Lock()
	page := state.page
	state.mu.Unlock()
	if page == nil {
		log.Printf("framePump %s: screenshot loop page is nil", p.frameKey())
		return
	}

	ticker := time.NewTicker(p.currentProfile().MinInterval)
	defer ticker.Stop()
	var lastErrLog time.Time
	for {
		select {
		case <-p.restartCh:
			// Display tier changed: re-time the loop so the small tier keeps
			// its cheap ~2 fps and fullscreen gets a higher rate.
			p.mu.Lock()
			interval := p.profile.MinInterval
			p.mu.Unlock()
			if interval <= 0 {
				interval = frameSmallInterval
			}
			ticker.Reset(interval)
		case <-ticker.C:
			if p.idleExceeded() {
				return
			}
			// Re-apply the negotiated viewport before capturing: the page must
			// lay out at the size the client displays (this is a no-op unless the
			// client reported a new size).
			p.applyNegotiatedViewport(page)
			p.ensureViewportSize(page)
			profile := p.currentProfile()
			quality := profile.Quality
			// Bound each capture like every other browser operation; a bare
			// page has no deadline and a wedged CDP screenshot would stall
			// the pump forever with no frames forwarded.
			shotCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			data, err := page.Context(shotCtx).Screenshot(false, &proto.PageCaptureScreenshot{
				Format:  proto.PageCaptureScreenshotFormatJpeg,
				Quality: &quality,
			})
			cancel()
			if err != nil {
				// Log at most once per 5s so a persistent failure is visible
				// in the service log without spamming every 500ms.
				if time.Since(lastErrLog) > 5*time.Second {
					log.Printf("framePump %s: screenshot failed: %v", p.frameKey(), err)
					lastErrLog = time.Now()
				}
				continue
			}
			// Downsample to the tier's width rather than a hardcoded 640: a
			// fullscreen tier allows up to 1920 and skips the extra re-encode
			// when the capture is already within that width.
			down, err := downscaleJPEG(data, profile.MaxWidth, profile.Quality)
			if err != nil {
				continue
			}
			viewport := p.frameViewport()
			p.forward(BrowserFrame{
				PageID: p.pageID,
				Codec:  frameCodecOrJPEG("jpeg"),
				JPEG:   down,
				Width:  viewport.Width,
				Height: viewport.Height,
			})
		}
	}
}

// currentProfile returns the encoding tier for the current requested display
// size (the cheap tier when no client size has been negotiated).
func (p *framePump) currentProfile() frameProfile {
	p.mu.Lock()
	defer p.mu.Unlock()
	return frameProfileForDisplayWidth(p.viewport.Width)
}

// idleExceeded reports whether no subscriber has been attached for longer than
// the idle timeout (the pump should stop capturing).
func (p *framePump) idleExceeded() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.subs) > 0 {
		return false
	}
	return time.Since(p.lastActive) > defaultFrameIdleTimeout
}

// forward pushes a frame to subscribers if the rate limit allows it.
func (p *framePump) forward(frame BrowserFrame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.subs) == 0 {
		return
	}
	now := time.Now()
	interval := p.profile.MinInterval
	if interval <= 0 {
		interval = frameSmallInterval
	}
	if now.Sub(p.lastSent) < interval {
		return
	}
	p.lastSent = now
	p.lastActive = now
	for ch := range p.subs {
		select {
		case ch <- frame:
		default:
			// Slow consumer: drop this frame rather than block the pump.
		}
	}
}

// downscaleJPEG decodes a JPEG, scales it down to at most maxWidth (keeping
// aspect ratio) and re-encodes at the given quality. Returns the original
// bytes untouched when the image is already within the width limit.
func downscaleJPEG(data []byte, maxWidth, quality int) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	if bounds.Dx() <= maxWidth {
		return data, nil
	}
	height := bounds.Dy() * maxWidth / bounds.Dx()
	if height < 1 {
		height = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, maxWidth, height))
	// Box filter: average every source pixel that falls inside a destination pixel.
	// This replaced a nearest-neighbour sample, which is why downsampled text grew
	// jaggies — nearest keeps ONE pixel and throws the rest away, so thin glyph stems
	// land or vanish depending on rounding. Averaging is the standard way to shrink an
	// image without aliasing, and for a downscale it is also the cheapest correct
	// filter.
	sx := float64(bounds.Dx()) / float64(maxWidth)
	sy := float64(bounds.Dy()) / float64(height)
	for y := 0; y < height; y++ {
		y0 := int(float64(y) * sy)
		y1 := int(float64(y+1) * sy)
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < maxWidth; x++ {
			x0 := int(float64(x) * sx)
			x1 := int(float64(x+1) * sx)
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, a, n uint64
			for srcY := y0; srcY < y1; srcY++ {
				for srcX := x0; srcX < x1; srcX++ {
					sr, sg, sb, sa := img.At(bounds.Min.X+srcX, bounds.Min.Y+srcY).RGBA()
					r += uint64(sr)
					g += uint64(sg)
					b += uint64(sb)
					a += uint64(sa)
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			dst.Set(x, y, color.RGBA64{R: uint16(r / n), G: uint16(g / n), B: uint16(b / n), A: uint16(a / n)})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
