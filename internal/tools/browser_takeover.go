// godex-feature: browser
// 人机接管（hand-back 的另一半）：人和 Agent 共用同一个 Chromium 页面，没有显式
// 接管态时两边会互相打断——用户正在登录，Agent 的脚本把焦点点到别处；Agent 正在
// 填表，用户的滚轮把页面带走。
//
// 做法刻意保守：只做「显式开关 + 硬拦截」，不做隐式探测（猜「用户好像在用」一定
// 会猜错，且失败时无声）。状态按 (session, page) 维度记在 BrowserService 上，因为
// 页面本身就属于某个会话。
//
// 拦截范围：所有会改变页面状态的 Agent 动作。只读动作（快照/截图/查找）保持可用，
// Agent 才能在交还后立刻接上上下文，也才能在被拒时解释清楚发生了什么。
package tools

import (
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

// BrowserTakeover is the per-page manual-control state.
type BrowserTakeover struct {
	// Active is true while the human holds the page and Agent automation is
	// refused.
	Active bool `json:"active"`
	// Reason is the human-supplied note ("logging in", "paying"), shown to the
	// agent in the refusal so it can report something actionable.
	Reason string `json:"reason,omitempty"`
	// StartedAt is when control was taken (zero when not active).
	StartedAt time.Time `json:"started_at,omitempty"`
	// Notes lists the manual-input limitations, so the panel and the API state
	// the same thing (IME composition is the notable one).
	Notes string `json:"notes,omitempty"`
}

// takeoverKey scopes the state to a page. A page belongs to exactly one session,
// but the session is part of the key so a page ID reused in another session can
// never inherit someone else's takeover.
func takeoverKey(sessionID, pageID string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.TrimSpace(pageID)
}

// SetBrowserTakeover takes or releases manual control of a page.
//
// Taking control requires the page to exist in the session (same ownership gate as
// the frame stream): a takeover record for a page nobody owns would be a state
// leak. Releasing is idempotent — a double click on "hand back" is not an error.
func (s *BrowserService) SetBrowserTakeover(sessionID, pageID string, active bool, reason string) (BrowserTakeover, error) {
	sessionID = strings.TrimSpace(sessionID)
	pageID = strings.TrimSpace(pageID)
	if sessionID == "" {
		return BrowserTakeover{}, fmt.Errorf("browser takeover requires a session")
	}
	if pageID == "" {
		return BrowserTakeover{}, fmt.Errorf("browser takeover requires a page_id")
	}
	if err := s.ValidateFramePage(sessionID, pageID); err != nil {
		return BrowserTakeover{}, fmt.Errorf("browser takeover not allowed for this session/page: %w", err)
	}
	key := takeoverKey(sessionID, pageID)
	s.takeoverMu.Lock()
	defer s.takeoverMu.Unlock()
	if s.takeovers == nil {
		s.takeovers = make(map[string]BrowserTakeover)
	}
	if !active {
		delete(s.takeovers, key)
		return BrowserTakeover{Notes: browserInputNotes}, nil
	}
	state := BrowserTakeover{
		Active:    true,
		Reason:    strings.TrimSpace(reason),
		StartedAt: s.now(),
		Notes:     browserInputNotes,
	}
	s.takeovers[key] = state
	return state, nil
}

// BrowserTakeoverState reports the current manual-control state of a page.
func (s *BrowserService) BrowserTakeoverState(sessionID, pageID string) BrowserTakeover {
	s.takeoverMu.Lock()
	defer s.takeoverMu.Unlock()
	state := s.takeovers[takeoverKey(sessionID, pageID)]
	state.Notes = browserInputNotes
	return state
}

// takeoverActive reports whether the human holds the page (no error, no lookup
// side effect) — used to annotate results rather than to gate them.
func (s *BrowserService) takeoverActive(sessionID, pageID string) bool {
	s.takeoverMu.Lock()
	defer s.takeoverMu.Unlock()
	return s.takeovers[takeoverKey(sessionID, pageID)].Active
}

// clearTakeover forgets a page's takeover state (page closed / session gone).
func (s *BrowserService) clearTakeover(sessionID, pageID string) {
	s.takeoverMu.Lock()
	defer s.takeoverMu.Unlock()
	delete(s.takeovers, takeoverKey(sessionID, pageID))
}

// clearAllTakeovers drops every takeover (config swap / browser restart).
func (s *BrowserService) clearAllTakeovers() {
	s.takeoverMu.Lock()
	defer s.takeoverMu.Unlock()
	s.takeovers = make(map[string]BrowserTakeover)
}

// CheckAgentTakeover returns a readable error when a human holds the page, and nil
// otherwise. This is the refusal the Agent sees: it must say WHAT happened (the
// user took over) and WHAT to do (ask the user to hand the page back), because a
// silent no-op or a generic CDP timeout leaves the agent retrying blind.
func (s *BrowserService) CheckAgentTakeover(sessionID, pageID string) error {
	s.takeoverMu.Lock()
	state := s.takeovers[takeoverKey(sessionID, pageID)]
	s.takeoverMu.Unlock()
	if !state.Active {
		return nil
	}
	detail := ""
	if state.Reason != "" {
		detail = fmt.Sprintf(" (reason given by the user: %s)", state.Reason)
	}
	return fmt.Errorf("the user has manual control of browser page %q%s; automated browser actions are paused — ask the user to hand the page back (归还) before continuing", pageID, detail)
}

// agentPageState is pageState plus the takeover gate, for the Agent's mutating
// automation paths. Read-only helpers keep using pageState: an agent must still be
// able to look at a page the user is driving (that is how it reports what the user
// did), and the frame pump must never be gated or the picture dies mid-takeover.
func (s *BrowserService) agentPageState(sessionID, pageID string) (*browserPageState, config.BrowserConfig, error) {
	if err := s.CheckAgentTakeover(sessionID, pageID); err != nil {
		return nil, config.BrowserConfig{}, err
	}
	return s.pageState(sessionID, pageID)
}
