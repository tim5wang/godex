// godex-feature: browser
// 浏览器自动化：headless Chrome 驱动、页面截图/帧流、CDP relay、下载与 handoff；
// 动态页面与反爬站点兜底。
// 入口：browser 工具、browser bundle
// 文档：docs/user-guide.md、README 核心特性
//
// 工具面刻意只有 6 个 action：驱动浏览器只有 run（写一段脚本）一条路，其余是
// 生命周期与「需要跨轮次挂起」的动作。逐步操作全部下沉为脚本原语
// （browser.goto / snap / click / type / scroll / ...，见 browser_repl.go），
// 与 OpenGCUA 的「单一 code 通道 + 脚本内丰富 API」一致：
// 界面只有一个入口，脚本里什么都有。
package tools

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type browserArgs struct {
	Action    string `json:"action"`
	PageID    string `json:"page_id,omitempty"`
	URL       string `json:"url,omitempty"`
	Reason    string `json:"reason,omitempty"`
	MaxChars  int    `json:"max_chars,omitempty"`
	Script    string `json:"script,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// browserToolActions is the complete tool-visible action set. Keep it short:
// anything that can run inside a script belongs in the script, not here.
var browserToolActions = []string{"run", "handoff", "resume", "status", "list_pages", "close"}

func NewBrowserTool(service *BrowserService, workspace string) Tool {
	return NewTypedTool(NewToolSpec("browser", "Drive a real browser by writing one short script per task: navigate, read the page, click, fill forms, loop over rows and assert the result in a single call. Scripts run synchronously in-process against browser.* primitives and can use loops and conditions, so a whole flow costs one tool call instead of one call per click.", map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{
				"type":        "string",
				"description": "run (write a script: the normal way to drive the browser) | handoff (hand the page to the user for login/captcha/payment) | resume (take the page back) | status | list_pages | close",
				"enum":        browserToolActions,
			},
			"script": map[string]interface{}{
				"type": "string",
				"description": "For action=run: synchronous script body (like a function body). " +
					"Navigation: goto(url), go_back(), go_forward(), reload(), new_tab(url), use(pageId), pages(), close(pageId). " +
					"Observation: snap({max_chars}) returns {page_id,url,title,text,elements:[{ref,tag,text,role,aria_label,href}]}, find(target,{limit}), text(target), evalJS(expr), network({max_entries}), cookies(), status(). " +
					"Interaction: click(target), type(target,text), press(key[,modifiers]), hover(target), scroll({direction,amount,target}), input_text(text), upload(target,paths), download({url|target,file_name}), wait({text,ms}), wait_idle(ms), sleep(ms). " +
					"Output: shot({full_page}) returns an artifact path, capture({url,text,network_idle_ms,full_page,max_chars}). " +
					"target is \"@e3\" (ref from snap/find), a css selector, plain visible text, or {ref|selector|text|label|placeholder|tag}. " +
					"Failures throw with the failing step. Return a small value (final snap, extracted rows); never the whole page HTML.",
			},
			"timeout_ms": map[string]interface{}{
				"type":        "integer",
				"description": "For action=run: whole-script budget in ms (default 120000, max 600000).",
			},
			"page_id": map[string]interface{}{
				"type":        "string",
				"description": "Optional page to start from (run) or to hand off/resume/close.",
			},
			"url": map[string]interface{}{
				"type":        "string",
				"description": "For handoff: URL to open in a visible browser when there is no page_id.",
			},
			"reason": map[string]interface{}{
				"type":        "string",
				"description": "For handoff: one short line on why the user is needed (login, captcha, payment).",
			},
			"max_chars": map[string]interface{}{
				"type":        "integer",
				"description": "For handoff/resume: body text budget of the returned snapshot.",
			},
		},
		"required": []string{"action"},
	}, nil), func(ctx context.Context, args browserArgs) (ToolResult, error) {
		if service == nil {
			return ToolResult{}, fmt.Errorf("browser service is unavailable")
		}
		sessionID := SessionIDFromContext(ctx)
		if sessionID == "" {
			sessionID = strings.TrimSpace(SessionContextFromContext(ctx).SessionID)
		}
		action := strings.TrimSpace(args.Action)
		payload, err := executeBrowserAction(ctx, service, sessionID, workspace, action, args)
		if err != nil {
			return ToolResult{}, err
		}
		// Event linkage: report the page the agent just operated on so the
		// frontend can auto-activate/follow the Browser panel.
		if viewPageID := browserViewPageID(action, args, payload); viewPageID != "" {
			service.NotifyView(sessionID, viewPageID, browserViewURL(action, args, payload))
		}
		result := ToolResult{Structured: payload}
		// With the atomic actions gone, artifacts produced inside a script
		// (shot/download/capture) must surface here or the UI loses attachments.
		if run, ok := payload.(BrowserRunResult); ok && len(run.Artifacts) > 0 {
			result.ArtifactPaths = append([]string(nil), run.Artifacts...)
		}
		return result, nil
	})
}

func executeBrowserAction(
	ctx context.Context,
	service *BrowserService,
	sessionID, workspace, action string,
	args browserArgs,
) (any, error) {
	switch action {
	case "run":
		return RunBrowserScript(
			ctx, service, sessionID, args.PageID, workspace, args.Script,
			time.Duration(args.TimeoutMS)*time.Millisecond,
		)
	case "handoff":
		return service.Handoff(ctx, sessionID, args.PageID, args.URL, args.Reason, args.MaxChars)
	case "resume":
		return service.ResumeHandoff(ctx, sessionID, args.PageID, args.MaxChars)
	case "status":
		return service.Status(), nil
	case "list_pages":
		return service.ListPages(sessionID), nil
	case "close":
		if err := service.Close(sessionID, args.PageID); err != nil {
			return nil, err
		}
		return map[string]string{"status": "ok"}, nil
	default:
		return nil, fmt.Errorf("unknown browser action %q (valid: %s)", action, strings.Join(browserToolActions, ", "))
	}
}

// browserViewPageID extracts the page the browser tool just operated on from
// the action result (falls back to the requested page_id).
func browserViewPageID(action string, args browserArgs, payload any) string {
	switch v := payload.(type) {
	case BrowserHandoffResult:
		if v.Page.PageID != "" {
			return v.Page.PageID
		}
	case BrowserResumeResult:
		if v.Page.PageID != "" {
			return v.Page.PageID
		}
	case BrowserRunResult:
		if v.PageID != "" {
			return v.PageID
		}
	}
	return strings.TrimSpace(args.PageID)
}

// browserViewURL extracts the page URL for the browser.view event (falls back
// to the requested URL when the result carries no page metadata).
func browserViewURL(action string, args browserArgs, payload any) string {
	switch v := payload.(type) {
	case BrowserHandoffResult:
		if v.Page.URL != "" {
			return v.Page.URL
		}
	case BrowserResumeResult:
		if v.Page.URL != "" {
			return v.Page.URL
		}
	case BrowserRunResult:
		if v.URL != "" {
			return v.URL
		}
	}
	return strings.TrimSpace(args.URL)
}
