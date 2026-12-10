// godex-feature: browser
// 键盘原语：带修饰键的按键与「输入到当前焦点」。
//
// 对应 OpenGCUA 的 ui.Input.press_key(key, modifiers) 与 ui.Input.text(text)。
package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
)

// PressKey presses key, optionally holding modifiers (ctrl/shift/alt/meta) for
// the duration — the OpenGCUA ui.Input.press_key shape. Combo keys press the
// modifier(s) down first and release in reverse order, which is what rod's
// low-level Keyboard exposes.
func (s *BrowserService) PressKey(ctx context.Context, sessionID, pageID, key string, modifiers []string) error {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return err
	}
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	state.mu.Lock()
	defer state.mu.Unlock()
	page := state.page.Context(actionCtx)

	held := make([]input.Key, 0, len(modifiers))
	for _, raw := range modifiers {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "ctrl", "control":
			held = append(held, input.ControlLeft)
		case "shift":
			held = append(held, input.ShiftLeft)
		case "alt", "option":
			held = append(held, input.AltLeft)
		case "meta", "cmd", "command", "win":
			held = append(held, input.MetaLeft)
		case "":
			// ignore empty entries
		default:
			return fmt.Errorf("unknown modifier %q (want ctrl|shift|alt|meta)", raw)
		}
	}
	for _, mod := range held {
		if err := page.Keyboard.Press(mod); err != nil {
			return err
		}
	}
	pressErr := page.Keyboard.Press(mapKey(key))
	for i := len(held) - 1; i >= 0; i-- {
		_ = page.Keyboard.Release(held[i])
	}
	if pressErr != nil {
		return pressErr
	}
	s.touchPageLocked(state)
	return nil
}

// InputText types text into the currently focused element (no target needed).
// It goes through CDP InsertText, so non-ASCII text works too.
func (s *BrowserService) InputText(ctx context.Context, sessionID, pageID, text string) error {
	return s.withPage(ctx, sessionID, pageID, func(page *rod.Page) error {
		return page.InsertText(text)
	})
}
