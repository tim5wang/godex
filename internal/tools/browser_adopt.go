// godex-feature: browser
// 外部浏览器页面的「收养」：把不经由 godex 创建、但存在于同一个 Chromium 里的
// 页面纳管进会话，让内嵌小窗（帧流）能看见它们。
//
// 为什么需要这一层：
//
//	BrowserService 原本只认自己通过 Open() 创建的页面（s.pages 注册表）。
//	当主驱动换成第三方（playwright-mcp / agent-browser）时，页面是对方建的，
//	不在注册表里，于是 /browser/frames 会以「页面不属于本会话」拒掉，面板全黑。
//	收养就是把注册表从「只记自己建的」放宽成「也能纳入同一浏览器里已存在的」。
//
// 安全边界（刻意收窄）：只在「共用/外部浏览器」配置下启用（cdp_url 或
// cdp_listen 非空）。纯本地私有浏览器不收养，避免把无关页面拉进会话。
package tools

import (
	"context"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

// adoptableTarget is one page the shared browser currently has open. Page may be
// nil in tests that only exercise the registry bookkeeping.
type adoptableTarget struct {
	TargetID string
	Page     *rod.Page
}

// adoptableExternalBrowser reports whether this service is configured to share
// its Chromium with an external driver (the only case where foreign pages can
// legitimately appear).
//
// An injected enumerateTargets also satisfies this: tests drive adoption through
// that seam without a live browser, and the sharing intent is still expressed by
// the cdp_url / cdp_listen config.
func (s *BrowserService) adoptableExternalBrowser() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.cfg.Enabled {
		return false
	}
	shared := strings.TrimSpace(s.cfg.CDPURL) != "" || strings.TrimSpace(s.cfg.CDPListen) != ""
	if !shared {
		return false
	}
	return s.browser != nil || s.enumerateTargets != nil
}

// AdoptExternalPages registers pages that exist in the shared Chromium but are
// not in this session's registry yet, and returns the session's page list.
//
// Callers tick this before serving a frame stream or listing pages: it is the
// bridge that lets a third-party driver's pages show up in the built-in preview
// panel. Best-effort — enumeration failures leave the registry untouched.
//
// Ownership is deliberately first-come: whichever session asks for frames first
// claims the external pages it finds. Two sessions streaming the same shared
// Chromium therefore do not split pages — the first one wins and the second
// sees them as already-owned. That is a conscious scope decision, not an
// oversight: per-tab ownership tracking would need a stable identity for tabs a
// foreign driver creates and owns, which is more machinery than this preview
// layer justifies. Do not "fix" it without a concrete multi-session conflict.
func (s *BrowserService) AdoptExternalPages(ctx context.Context, sessionID string) []BrowserPage {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	if !s.adoptableExternalBrowser() {
		return s.ListPages(sessionID)
	}

	// Enumeration must happen OUTSIDE s.mu: the default enumerator round-trips to
	// Chrome, and holding the service lock across it would stall every other
	// session's browser call.
	s.mu.Lock()
	browser := s.browser
	enumerate := s.enumerateTargets
	s.mu.Unlock()
	if enumerate == nil {
		if browser == nil {
			return s.ListPages(sessionID)
		}
		enumerate = func() ([]adoptableTarget, error) {
			pages, err := browser.Pages()
			if err != nil {
				return nil, err
			}
			out := make([]adoptableTarget, 0, len(pages))
			for _, page := range pages {
				if page == nil {
					continue
				}
				out = append(out, adoptableTarget{TargetID: string(page.TargetID), Page: page})
			}
			return out, nil
		}
	}
	targets, err := enumerate()
	if err != nil {
		return s.ListPages(sessionID)
	}

	s.mu.Lock()
	sessionPages := s.pages[sessionID]
	if sessionPages == nil {
		sessionPages = make(map[string]*browserPageState)
		s.pages[sessionID] = sessionPages
	}
	// Existing target ids so a second tick does not duplicate the same page.
	known := make(map[string]struct{}, len(sessionPages))
	for _, state := range sessionPages {
		if id := strings.TrimSpace(state.targetID); id != "" {
			known[id] = struct{}{}
		}
	}
	adopted := make([]*browserPageState, 0, len(targets))
	for _, target := range targets {
		targetID := strings.TrimSpace(target.TargetID)
		if targetID == "" {
			continue
		}
		if _, ok := known[targetID]; ok {
			continue
		}
		known[targetID] = struct{}{}
		state := &browserPageState{
			page:     target.Page,
			targetID: targetID,
			pageInfo: BrowserPage{
				PageID:    s.nextPageIDLocked(),
				LastUsed:  s.now(),
				SessionID: sessionID,
			},
			refs: make(map[string]string),
		}
		sessionPages[state.pageInfo.PageID] = state
		adopted = append(adopted, state)
	}
	s.mu.Unlock()

	// Refresh URL/title outside the service lock (each call round-trips to CDP).
	// A nil Page only happens in tests exercising registry bookkeeping.
	for _, state := range adopted {
		if state.page == nil {
			continue
		}
		state.mu.Lock()
		s.refreshPageInfoLocked(state)
		state.mu.Unlock()
	}
	return s.ListPages(sessionID)
}

// adoptTickInterval throttles automatic adoption so a 1-2 fps frame stream does
// not enumerate every CDP target on every frame.
const adoptTickInterval = 2 * time.Second

// maybeAdoptBeforeFrame is the throttled variant used by the frame-stream read
// path: it re-checks for newly opened external pages often enough to follow a
// running agent, without paying for a CDP round-trip per frame.
func (s *BrowserService) maybeAdoptBeforeFrame(sessionID string) {
	now := s.now()
	s.adoptMu.Lock()
	last := s.lastAdoptAt[sessionID]
	if !last.IsZero() && now.Sub(last) < adoptTickInterval {
		s.adoptMu.Unlock()
		return
	}
	s.lastAdoptAt[sessionID] = now
	s.adoptMu.Unlock()
	// Background context: this runs on the frame path, not under a request.
	s.AdoptExternalPages(context.Background(), sessionID)
}
