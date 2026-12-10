// godex-feature: browser
// 脚本原语的服务层实现：历史导航、滚动、悬停、Cookie、选择器与上传下载。
//
// 命名对齐 OpenGCUA 的 tab/UI 词汇（goto / go_back / go_forward / reload /
// scroll / hover / cookies / upload / download），让模型在第三方实现与本实现
// 之间迁移时不必换一套心智模型。
package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// GoBack navigates to the previous history entry on the page.
func (s *BrowserService) GoBack(ctx context.Context, sessionID, pageID string) error {
	return s.withPage(ctx, sessionID, pageID, func(page *rod.Page) error {
		return page.NavigateBack()
	})
}

// GoForward navigates to the next history entry on the page.
func (s *BrowserService) GoForward(ctx context.Context, sessionID, pageID string) error {
	return s.withPage(ctx, sessionID, pageID, func(page *rod.Page) error {
		return page.NavigateForward()
	})
}

// Reload reloads the current page.
func (s *BrowserService) Reload(ctx context.Context, sessionID, pageID string) error {
	return s.withPage(ctx, sessionID, pageID, func(page *rod.Page) error {
		return page.Reload()
	})
}

// Hover moves the mouse over the element matching locator.
func (s *BrowserService) Hover(ctx context.Context, sessionID, pageID string, locator BrowserLocator) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)
	selector, err := s.resolveSelectorOnPageLocked(state, page, locator)
	if err != nil {
		return err
	}
	el, err := page.Element(selector)
	if err != nil {
		return err
	}
	if err := el.Hover(); err != nil {
		return err
	}
	s.touchPageLocked(state)
	return nil
}

// Scroll scrolls the viewport. direction is up/down/left/right; amount is in
// wheel "lines" (one line ≈ 100 CSS px in Chromium's default wheel delta).
// When locator is non-empty the viewport scrolls with the pointer over that
// element (needed for scrollable inner panes).
func (s *BrowserService) Scroll(ctx context.Context, sessionID, pageID, direction string, amount float64, locator BrowserLocator) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)

	if amount <= 0 {
		amount = 3
	}
	var dx, dy float64
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "", "down":
		dy = amount * 100
	case "up":
		dy = -amount * 100
	case "right":
		dx = amount * 100
	case "left":
		dx = -amount * 100
	default:
		return fmt.Errorf("scroll direction must be up|down|left|right, got %q", direction)
	}

	// Park the pointer over the target (or the viewport centre) first: wheel
	// events are delivered to whatever is under the cursor.
	if !isZeroLocator(locator) {
		selector, err := s.resolveSelectorOnPageLocked(state, page, locator)
		if err != nil {
			return err
		}
		el, err := page.Element(selector)
		if err != nil {
			return err
		}
		if err := el.Hover(); err != nil {
			return err
		}
	}
	if err := page.Mouse.Scroll(dx, dy, 1); err != nil {
		return err
	}
	s.touchPageLocked(state)
	return nil
}

// Cookies returns the cookies visible to the page (session + persistent).
func (s *BrowserService) Cookies(ctx context.Context, sessionID, pageID string) (any, error) {
	state, cfg, err := s.pageState(sessionID, pageID)
	if err != nil {
		return nil, err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)
	cookies, err := page.Cookies(nil)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(cookies))
	for _, cookie := range cookies {
		out = append(out, map[string]any{
			"name":     cookie.Name,
			"value":    cookie.Value,
			"domain":   cookie.Domain,
			"path":     cookie.Path,
			"httpOnly": cookie.HTTPOnly,
			"secure":   cookie.Secure,
		})
	}
	s.touchPageLocked(state)
	return out, nil
}

// SetCookies installs cookies on the page. Each entry needs at least name and
// value; domain/path default to the current page's origin.
func (s *BrowserService) SetCookies(ctx context.Context, sessionID, pageID string, cookies []map[string]any) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)

	params := make([]*proto.NetworkCookieParam, 0, len(cookies))
	for _, cookie := range cookies {
		name := stringFromMap(cookie, "name")
		value := stringFromMap(cookie, "value")
		if name == "" {
			return fmt.Errorf("cookie requires a name")
		}
		params = append(params, &proto.NetworkCookieParam{
			Name:     name,
			Value:    value,
			Domain:   stringFromMap(cookie, "domain"),
			Path:     stringFromMap(cookie, "path"),
			HTTPOnly: boolFromMap(cookie, "httpOnly", false),
			Secure:   boolFromMap(cookie, "secure", false),
		})
	}
	if err := page.SetCookies(params); err != nil {
		return err
	}
	s.touchPageLocked(state)
	return nil
}

// ClearCookies drops all cookies for the browser context.
func (s *BrowserService) ClearCookies(ctx context.Context, sessionID, pageID string) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)
	// nil cookies clears the whole jar (rod maps that to Network.clearBrowserCookies).
	if err := page.SetCookies(nil); err != nil {
		return err
	}
	s.touchPageLocked(state)
	return nil
}

// ElementText returns the visible text of the first element matching locator.
func (s *BrowserService) ElementText(ctx context.Context, sessionID, pageID string, locator BrowserLocator) (string, error) {
	state, cfg, err := s.pageState(sessionID, pageID)
	if err != nil {
		return "", err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)
	selector, err := s.resolveSelectorOnPageLocked(state, page, locator)
	if err != nil {
		return "", err
	}
	el, err := page.Element(selector)
	if err != nil {
		return "", err
	}
	text, err := el.Text()
	if err != nil {
		return "", err
	}
	s.touchPageLocked(state)
	return text, nil
}

// withPage runs fn against the page under the standard action timeout.
//
// It goes through the takeover gate: every current caller (go_back / go_forward /
// reload / input_text) mutates the page, and a user-driven page must not be
// navigated or typed into by the agent behind their cursor.
func (s *BrowserService) withPage(ctx context.Context, sessionID, pageID string, fn func(page *rod.Page) error) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := fn(state.page.Context(actionCtx)); err != nil {
		return err
	}
	s.touchPageLocked(state)
	return nil
}
