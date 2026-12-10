// godex-feature: browser
// 浏览器程序化执行（REPL / code-action）：模型写一段脚本，一次工具调用跑完整段流程。
//
// 设计参考 2026 年 GCUA 路线（OpenGCUA / browser-use 1.0）：把「逐帧选像素 +
// 一串原子工具调用」换成「让模型写代码操作浏览器」——循环、条件、断言都写在
// 同一段脚本里，宿主只提供同步语义的窄原语。这样 N 次工具往返压成 1 次，
// 每次往返的 schema/历史开销、以及每一步都要重新看页面的成本都被消掉。
//
// 与 OpenGCUA 的对应关系：
//   - code_executor.py  → 这里的 goja VM（进程内执行，无子进程、无新依赖）
//   - code_runtime.py   → browser 全局对象上的原语（goto/snap/click/type/...）
//   - action_journal.py → runBrowserScript 里的 step 日志
//   - action_feedback.py→ BrowserRunResult（ok/logs/steps/page/url + 错误定位）
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/go-rod/rod/lib/proto"
)

// 默认脚本预算。脚本里的一次 Go 调用仍受 tools.browser.action_timeout_seconds
// 约束，这里只兜住「脚本自己死循环」这一层。
const (
	defaultBrowserRunTimeout = 120 * time.Second
	maxBrowserRunTimeout     = 600 * time.Second
	maxBrowserRunLogs        = 200
	maxBrowserRunSteps       = 500
)

// browserActor 是脚本可用到的浏览器能力集合。声明成接口是为了让脚本执行器
// 可以在没有真实浏览器的单元测试里注入假实现（与 browserFrameProvider 同风格）。
//
// 命名对齐 OpenGCUA 的 tab / ui.AX / ui.Input / Cookies 词汇（goto / go_back /
// go_forward / reload / observe / click / set_text / press_key / scroll / upload /
// cookies），这样模型在第三方实现与本实现之间迁移时不必换一套心智模型。
type browserActor interface {
	Open(ctx context.Context, sessionID, rawURL string) (BrowserPage, error)
	Navigate(ctx context.Context, sessionID, pageID, rawURL string) (BrowserPage, error)
	GoBack(ctx context.Context, sessionID, pageID string) error
	GoForward(ctx context.Context, sessionID, pageID string) error
	Reload(ctx context.Context, sessionID, pageID string) error
	Snapshot(ctx context.Context, sessionID, pageID string, maxChars int) (BrowserSnapshot, error)
	Find(ctx context.Context, sessionID, pageID string, locator BrowserLocator, limit int) ([]BrowserElement, error)
	ElementText(ctx context.Context, sessionID, pageID string, locator BrowserLocator) (string, error)
	ClickTarget(ctx context.Context, sessionID, pageID string, locator BrowserLocator) error
	TypeTarget(ctx context.Context, sessionID, pageID string, locator BrowserLocator, text string) error
	Hover(ctx context.Context, sessionID, pageID string, locator BrowserLocator) error
	Scroll(ctx context.Context, sessionID, pageID, direction string, amount float64, locator BrowserLocator) error
	Press(ctx context.Context, sessionID, pageID, key string) error
	PressKey(ctx context.Context, sessionID, pageID, key string, modifiers []string) error
	InputText(ctx context.Context, sessionID, pageID, text string) error
	FillForm(ctx context.Context, sessionID, pageID string, fields []BrowserFormField) (BrowserFillFormResult, error)
	SearchAndOpen(ctx context.Context, sessionID, pageID, rawURL, query string, idleMS, maxChars int) (BrowserSearchResult, error)
	Wait(ctx context.Context, sessionID, pageID, text string, timeMS int) error
	WaitNetworkIdle(ctx context.Context, sessionID, pageID string, idleMS int) error
	NetworkSnapshot(ctx context.Context, sessionID, pageID string, maxEntries int) (BrowserNetworkSnapshot, error)
	Screenshot(ctx context.Context, sessionID, pageID string, fullPage bool) (string, error)
	CapturePage(ctx context.Context, sessionID, pageID, rawURL, waitText string, waitMS, idleMS int, fullPage bool, maxChars int) (BrowserCaptureResult, error)
	Download(ctx context.Context, sessionID, pageID string, locator BrowserLocator, rawURL, fileName string) (BrowserDownloadResult, error)
	UploadFiles(ctx context.Context, sessionID, pageID string, locator BrowserLocator, paths []string) error
	Cookies(ctx context.Context, sessionID, pageID string) (any, error)
	SetCookies(ctx context.Context, sessionID, pageID string, cookies []map[string]any) error
	ClearCookies(ctx context.Context, sessionID, pageID string) error
	ListPages(sessionID string) []BrowserPage
	ActivatePage(ctx context.Context, sessionID, pageID string) ([]BrowserPage, error)
	Close(sessionID, pageID string) error
	Status() BrowserStatus
	EvalJS(ctx context.Context, sessionID, pageID, expr string) (any, error)
}

// BrowserStep 是脚本里一次原语调用的记录（对应 OpenGCUA 的 action journal）。
type BrowserStep struct {
	Index  int    `json:"i"`
	Op     string `json:"op"`
	Target string `json:"target,omitempty"`
	OK     bool   `json:"ok"`
	MS     int64  `json:"ms"`
	Error  string `json:"error,omitempty"`
}

// browserStepSink is the optional live channel for executed steps. BrowserService
// implements it; a fake actor that does not is simply never notified.
type browserStepSink interface {
	NotifyStep(sessionID string, step BrowserStep)
}

// BrowserRunResult 是 run 动作的返回：脚本结果 + 执行反馈。
type BrowserRunResult struct {
	OK         bool          `json:"ok"`
	Result     any           `json:"result,omitempty"`
	Logs       []string      `json:"logs,omitempty"`
	Steps      []BrowserStep `json:"steps,omitempty"`
	PageID     string        `json:"page_id,omitempty"`
	URL        string        `json:"url,omitempty"`
	Title      string        `json:"title,omitempty"`
	DurationMS int64         `json:"duration_ms"`
	FailedStep int           `json:"failed_step,omitempty"`
	Error      string        `json:"error,omitempty"`
	// Artifacts collects screenshot/download paths produced inside the script.
	// With the atomic actions gone, this is the only way file output reaches the
	// UI as attachments, so shot()/download()/capture() must record here.
	Artifacts []string `json:"artifacts,omitempty"`
}

// EvalJS 在页面里求值一段 JS。先按表达式求值（`return (expr)`），失败再按语句块
// 求值（脚本自己 return），这样 evalJS("document.title") 和
// evalJS("const a=1; return a+1") 都能用。
func (s *BrowserService) EvalJS(ctx context.Context, sessionID, pageID, expr string) (any, error) {
	state, cfg, err := s.agentPageState(sessionID, pageID)
	if err != nil {
		return nil, err
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	actionCtx, cancel := context.WithTimeout(ctx, cfgTimeout(cfg.ActionTimeoutSeconds))
	defer cancel()
	page := state.page.Context(actionCtx)
	res, err := page.Eval(wrapPageJS(expr, true))
	if err != nil {
		res, err = page.Eval(wrapPageJS(expr, false))
		if err != nil {
			return nil, err
		}
	}
	s.touchPageLocked(state)
	return decodeEvalAny(res), nil
}

func wrapPageJS(expr string, asExpression bool) string {
	if asExpression {
		return "() => { return (" + expr + "); }"
	}
	return "() => { " + expr + " }"
}

func decodeEvalAny(result *proto.RuntimeRemoteObject) any {
	if result == nil {
		return nil
	}
	// gson.JSON 是值类型，用 Nil() 判断「没有 value」而不是与 nil 比较。
	if result.Value.Nil() {
		return nil
	}
	val := result.Value.Val()
	if val == nil {
		return nil
	}
	if s, ok := val.(string); ok && s == "undefined" {
		return nil
	}
	return val
}

// RunBrowserScript 在一次工具调用里执行模型写的浏览器脚本。
//
// 脚本形态（闭包体，可以自由使用 return / 循环 / 条件）：
//
//	return browser.goto("https://example.com").then(() => {...})  // 不支持，保持同步
//
// 实际是同步的：
//
//	browser.goto("https://example.com");
//	const s = browser.snap();
//	for (const row of s.elements.filter(e => e.tag === "td")) { ... }
//	browser.click({text: "Sign in"});
//	return browser.snap({max_chars: 800});
func RunBrowserScript(ctx context.Context, actor browserActor, sessionID, pageID, workspace, script string, timeout time.Duration) (BrowserRunResult, error) {
	started := time.Now()
	result := BrowserRunResult{OK: false}
	if actor == nil {
		return result, fmt.Errorf("browser service is unavailable")
	}
	if strings.TrimSpace(sessionID) == "" {
		return result, fmt.Errorf("browser run requires a session-scoped context")
	}
	if strings.TrimSpace(script) == "" {
		return result, fmt.Errorf("browser run requires a non-empty script")
	}
	if timeout <= 0 {
		timeout = defaultBrowserRunTimeout
	}
	if timeout > maxBrowserRunTimeout {
		timeout = maxBrowserRunTimeout
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	currentPage := strings.TrimSpace(pageID)
	var (
		steps     []BrowserStep
		logs      []string
		artifacts []string
		lastURL   string
		lastTitl  string
	)

	// addArtifact 去重记录脚本产出的附件路径。
	addArtifact := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		for _, existing := range artifacts {
			if existing == path {
				return
			}
		}
		artifacts = append(artifacts, path)
	}

	record := func(op, target string, fn func() error) error {
		if len(steps) >= maxBrowserRunSteps {
			return fmt.Errorf("script exceeded %d browser steps", maxBrowserRunSteps)
		}
		step := BrowserStep{Index: len(steps) + 1, Op: op, Target: target}
		begin := time.Now()
		err := fn()
		step.MS = time.Since(begin).Milliseconds()
		step.OK = err == nil
		if err != nil {
			step.Error = err.Error()
		}
		steps = append(steps, step)
		// 实时上报：面板据此显示「正在做什么」，而不是等整段脚本跑完才
		// 一次性拿到结果（长流程里那意味着几十秒的黑屏）。通过接口断言
		// 取能力，假 actor 不实现它就是无操作，不影响测试。
		if sink, ok := actor.(browserStepSink); ok {
			sink.NotifyStep(sessionID, step)
		}
		return err
	}

	// requirePage 解析脚本当前操作的页面：显式 use/goto 过就用它，否则取会话里
	// 最近使用的页面（和 frame 流的默认页一致）。
	requirePage := func() (string, error) {
		if currentPage != "" {
			return currentPage, nil
		}
		pages := actor.ListPages(sessionID)
		if len(pages) == 0 {
			return "", fmt.Errorf("no browser page in this session; call browser.goto(url) first")
		}
		currentPage = pages[0].PageID
		return currentPage, nil
	}

	vm := goja.New()
	vm.SetFieldNameMapper(nil)

	pushLog := func(prefix, msg string) {
		if len(logs) >= maxBrowserRunLogs {
			return
		}
		logs = append(logs, prefix+msg)
	}
	_ = vm.Set("console", map[string]any{
		"log": func(call goja.FunctionCall) goja.Value {
			pushLog("", joinArgs(call.Arguments))
			return goja.Undefined()
		},
		"warn": func(call goja.FunctionCall) goja.Value {
			pushLog("warn: ", joinArgs(call.Arguments))
			return goja.Undefined()
		},
		"error": func(call goja.FunctionCall) goja.Value {
			pushLog("error: ", joinArgs(call.Arguments))
			return goja.Undefined()
		},
	})

	// runSimple 包装「解析当前页 → 执行 → 记录步骤」这一最常见形态。
	// 定义在 vm 之后，因为它需要 vm 来抛错。
	runSimple := func(op, target string, fn func(pageID string) error) goja.Value {
		err := record(op, target, func() error {
			pageID, err := requirePage()
			if err != nil {
				return err
			}
			return fn(pageID)
		})
		if err != nil {
			panic(vm.ToValue(err.Error()))
		}
		return goja.Undefined()
	}

	// JSON 往返：把 Go 结构体变成脚本眼里的纯对象（避免暴露 Go 结构体字段名）。
	api := map[string]any{
		"goto": func(call goja.FunctionCall) goja.Value {
			url := strings.TrimSpace(call.Argument(0).String())
			if url == "" {
				panic(vm.ToValue("browser.goto requires a url"))
			}
			var page BrowserPage
			err := record("goto", url, func() error {
				if strings.TrimSpace(currentPage) == "" {
					opened, err := actor.Open(runCtx, sessionID, url)
					if err != nil {
						return err
					}
					page = opened
					currentPage = opened.PageID
					lastURL, lastTitl = opened.URL, opened.Title
					return nil
				}
				navigated, err := actor.Navigate(runCtx, sessionID, currentPage, url)
				if err != nil {
					return err
				}
				page = navigated
				lastURL, lastTitl = navigated.URL, navigated.Title
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(pageToMap(page))
		},
		"use": func(call goja.FunctionCall) goja.Value {
			target := strings.TrimSpace(call.Argument(0).String())
			if target == "" {
				panic(vm.ToValue("browser.use requires a page id"))
			}
			var pages []BrowserPage
			err := record("use", target, func() error {
				activated, err := actor.ActivatePage(runCtx, sessionID, target)
				if err != nil {
					return err
				}
				pages = activated
				currentPage = target
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(pagesToSlice(pages))
		},
		"pages": func() []map[string]any {
			return pagesToSlice(actor.ListPages(sessionID))
		},
		"snap": func(call goja.FunctionCall) goja.Value {
			maxChars := 4000
			if opts, ok := asObject(call.Argument(0)); ok {
				maxChars = intFromMap(opts, "max_chars", maxChars)
			}
			var snapshot BrowserSnapshot
			err := record("snap", "", func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.Snapshot(runCtx, sessionID, pageID, maxChars)
				if err != nil {
					return err
				}
				snapshot = got
				lastURL, lastTitl = got.URL, got.Title
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(toMap(snapshot))
		},
		"find": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			limit := 20
			if opts, ok := asObject(call.Argument(1)); ok {
				limit = intFromMap(opts, "limit", limit)
			}
			var elements []BrowserElement
			err := record("find", locatorLabel(locator), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.Find(runCtx, sessionID, pageID, locator, limit)
				if err != nil {
					return err
				}
				elements = got
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(toAnySlice(elements))
		},
		"click": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			if isZeroLocator(locator) {
				panic(vm.ToValue("browser.click requires a target: \"@e1\", a css selector, or {text|selector|label|placeholder}"))
			}
			err := record("click", locatorLabel(locator), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				return actor.ClickTarget(runCtx, sessionID, pageID, locator)
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return goja.Undefined()
		},
		"type": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			text := call.Argument(1).String()
			if isZeroLocator(locator) {
				panic(vm.ToValue("browser.type requires a target: \"@e1\", a css selector, or {text|selector|label|placeholder}"))
			}
			err := record("type", locatorLabel(locator), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				return actor.TypeTarget(runCtx, sessionID, pageID, locator, text)
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return goja.Undefined()
		},
		"press": func(call goja.FunctionCall) goja.Value {
			key := strings.TrimSpace(call.Argument(0).String())
			// 第二参可选：修饰键数组（"ctrl+" 之类）或 {modifiers:[...]}。
			// 保留这一形态后，OpenGCUA 的 press_key(key, modifiers) 可直接别名到它。
			var modifiers []string
			if arg := call.Argument(1); arg != nil && !goja.IsUndefined(arg) && !goja.IsNull(arg) {
				if exported := arg.Export(); exported != nil {
					switch v := exported.(type) {
					case []any:
						for _, item := range v {
							modifiers = append(modifiers, fmt.Sprint(item))
						}
					case map[string]any:
						if raw, ok := v["modifiers"]; ok {
							if list, ok := raw.([]any); ok {
								for _, item := range list {
									modifiers = append(modifiers, fmt.Sprint(item))
								}
							}
						}
					case string:
						for _, part := range strings.Split(v, "+") {
							if trimmed := strings.TrimSpace(part); trimmed != "" {
								modifiers = append(modifiers, trimmed)
							}
						}
					}
				}
			}
			label := key
			if len(modifiers) > 0 {
				label = strings.Join(modifiers, "+") + "+" + key
			}
			err := record("press", label, func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				if len(modifiers) > 0 {
					return actor.PressKey(runCtx, sessionID, pageID, key, modifiers)
				}
				return actor.Press(runCtx, sessionID, pageID, key)
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return goja.Undefined()
		},
		"wait": func(call goja.FunctionCall) goja.Value {
			text := ""
			timeMS := 0
			arg := call.Argument(0)
			if opts, ok := asObject(arg); ok {
				text = stringFromMap(opts, "text")
				timeMS = intFromMap(opts, "ms", 0)
			} else if goja.IsNumber(arg) || goja.IsString(arg) {
				// wait(500) 或 wait("Sign in")：按类型分辨，省一次快照往返。
				if n, ok := arg.Export().(int64); ok {
					timeMS = int(n)
				} else {
					timeMS = int(arg.ToInteger())
					if timeMS == 0 {
						text = arg.String()
					}
				}
			}
			err := record("wait", firstNonEmpty(text, fmt.Sprintf("%dms", timeMS)), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				return actor.Wait(runCtx, sessionID, pageID, text, timeMS)
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return goja.Undefined()
		},
		"evalJS": func(call goja.FunctionCall) goja.Value {
			expr := call.Argument(0).String()
			var out any
			err := record("evalJS", truncateForStep(expr), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				value, err := actor.EvalJS(runCtx, sessionID, pageID, expr)
				if err != nil {
					return err
				}
				out = value
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			if out == nil {
				return goja.Null()
			}
			return vm.ToValue(out)
		},
		"shot": func(call goja.FunctionCall) goja.Value {
			fullPage := false
			if opts, ok := asObject(call.Argument(0)); ok {
				fullPage = boolFromMap(opts, "full_page", false)
			}
			var path string
			err := record("shot", "", func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.Screenshot(runCtx, sessionID, pageID, fullPage)
				if err != nil {
					return err
				}
				path = got
				addArtifact(got)
				return nil
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(path)
		},
		"close": func(call goja.FunctionCall) goja.Value {
			target := strings.TrimSpace(call.Argument(0).String())
			if target == "" {
				target = currentPage
			}
			err := record("close", target, func() error {
				if target == "" {
					return fmt.Errorf("browser.close requires a page id")
				}
				return actor.Close(sessionID, target)
			})
			if err != nil {
				panic(vm.ToValue(err.Error()))
			}
			if target == currentPage {
				currentPage = ""
			}
			return goja.Undefined()
		},
		"sleep": func(call goja.FunctionCall) goja.Value {
			ms := call.Argument(0).ToInteger()
			if ms > 0 {
				select {
				case <-time.After(time.Duration(ms) * time.Millisecond):
				case <-runCtx.Done():
					panic(vm.ToValue(runCtx.Err().Error()))
				}
			}
			return goja.Undefined()
		},
		"url": func() string {
			return lastURL
		},
		"title": func() string {
			return lastTitl
		},
		"workspace": func() string {
			return workspace
		},
		// ---- 以下是按 OpenGCUA 命名对齐的原语（tab / ui.AX / ui.Input / Cookies） ----
		"go_back": func(call goja.FunctionCall) goja.Value {
			return runSimple("go_back", "", func(pageID string) error {
				return actor.GoBack(runCtx, sessionID, pageID)
			})
		},
		"go_forward": func(call goja.FunctionCall) goja.Value {
			return runSimple("go_forward", "", func(pageID string) error {
				return actor.GoForward(runCtx, sessionID, pageID)
			})
		},
		"reload": func(call goja.FunctionCall) goja.Value {
			return runSimple("reload", "", func(pageID string) error {
				return actor.Reload(runCtx, sessionID, pageID)
			})
		},
		"hover": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			return runSimple("hover", locatorLabel(locator), func(pageID string) error {
				return actor.Hover(runCtx, sessionID, pageID, locator)
			})
		},
		"scroll": func(call goja.FunctionCall) goja.Value {
			direction := "down"
			amount := 3.0
			var locator BrowserLocator
			arg := call.Argument(0)
			if opts, ok := asObject(arg); ok {
				if v := stringFromMap(opts, "direction"); v != "" {
					direction = v
				}
				if v := floatFromMap(opts, "amount", 3); v > 0 {
					amount = v
				}
				if target, ok := opts["target"]; ok {
					locator = toLocator(vm.ToValue(target))
				}
			} else if arg != nil && !goja.IsUndefined(arg) && !goja.IsNull(arg) {
				direction = strings.TrimSpace(arg.String())
				if n := call.Argument(1); n != nil && !goja.IsUndefined(n) {
					amount = float64(n.ToInteger())
				}
			}
			label := fmt.Sprintf("%s x%.0f", direction, amount)
			return runSimple("scroll", label, func(pageID string) error {
				return actor.Scroll(runCtx, sessionID, pageID, direction, amount, locator)
			})
		},
		"text": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			var out string
			if err := record("text", locatorLabel(locator), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.ElementText(runCtx, sessionID, pageID, locator)
				if err != nil {
					return err
				}
				out = got
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
		"cookies": func(call goja.FunctionCall) goja.Value {
			var out any
			if err := record("cookies", "", func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.Cookies(runCtx, sessionID, pageID)
				if err != nil {
					return err
				}
				out = got
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			if out == nil {
				return goja.Null()
			}
			return vm.ToValue(out)
		},
		"set_cookies": func(call goja.FunctionCall) goja.Value {
			var cookies []map[string]any
			if arg := call.Argument(0); arg != nil && !goja.IsUndefined(arg) {
				if list, ok := arg.Export().([]any); ok {
					for _, item := range list {
						if obj, ok := item.(map[string]any); ok {
							cookies = append(cookies, obj)
						}
					}
				}
			}
			return runSimple("set_cookies", fmt.Sprintf("%d", len(cookies)), func(pageID string) error {
				return actor.SetCookies(runCtx, sessionID, pageID, cookies)
			})
		},
		"clear_cookies": func(call goja.FunctionCall) goja.Value {
			return runSimple("clear_cookies", "", func(pageID string) error {
				return actor.ClearCookies(runCtx, sessionID, pageID)
			})
		},
		"wait_idle": func(call goja.FunctionCall) goja.Value {
			idleMS := 500
			if arg := call.Argument(0); arg != nil && !goja.IsUndefined(arg) {
				if n := int(arg.ToInteger()); n > 0 {
					idleMS = n
				}
			}
			return runSimple("wait_idle", fmt.Sprintf("%dms", idleMS), func(pageID string) error {
				return actor.WaitNetworkIdle(runCtx, sessionID, pageID, idleMS)
			})
		},
		"network": func(call goja.FunctionCall) goja.Value {
			maxEntries := 20
			if opts, ok := asObject(call.Argument(0)); ok {
				maxEntries = intFromMap(opts, "max_entries", maxEntries)
			}
			var out any
			if err := record("network", "", func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.NetworkSnapshot(runCtx, sessionID, pageID, maxEntries)
				if err != nil {
					return err
				}
				out = toMap(got)
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
		"upload": func(call goja.FunctionCall) goja.Value {
			locator := toLocator(call.Argument(0))
			var raw []string
			if arg := call.Argument(1); arg != nil && !goja.IsUndefined(arg) {
				switch v := arg.Export().(type) {
				case string:
					raw = append(raw, v)
				case []any:
					for _, item := range v {
						raw = append(raw, fmt.Sprint(item))
					}
				}
			}
			return runSimple("upload", locatorLabel(locator), func(pageID string) error {
				paths, err := resolveBrowserUploadPaths(workspace, "", raw)
				if err != nil {
					return err
				}
				return actor.UploadFiles(runCtx, sessionID, pageID, locator, paths)
			})
		},
		"download": func(call goja.FunctionCall) goja.Value {
			first := call.Argument(0)
			locator := toLocator(first)
			rawURL := ""
			fileName := ""
			if opts, ok := asObject(first); ok {
				rawURL = stringFromMap(opts, "url")
				fileName = stringFromMap(opts, "file_name")
			} else if first != nil && !goja.IsUndefined(first) && !goja.IsNull(first) {
				// 字符串形态：URL 与文本目标视为不同情形
				txt := strings.TrimSpace(first.String())
				if strings.HasPrefix(txt, "http://") || strings.HasPrefix(txt, "https://") {
					rawURL = txt
					locator = BrowserLocator{}
				}
			}
			var out map[string]any
			if err := record("download", firstNonEmpty(rawURL, locatorLabel(locator)), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.Download(runCtx, sessionID, pageID, locator, rawURL, fileName)
				if err != nil {
					return err
				}
				addArtifact(got.ArtifactPath)
				out = toMap(got)
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
		"capture": func(call goja.FunctionCall) goja.Value {
			url := ""
			waitText := ""
			waitMS := 0
			idleMS := 500
			fullPage := false
			maxChars := 4000
			if opts, ok := asObject(call.Argument(0)); ok {
				url = stringFromMap(opts, "url")
				waitText = stringFromMap(opts, "text")
				waitMS = intFromMap(opts, "time_ms", 0)
				idleMS = intFromMap(opts, "network_idle_ms", idleMS)
				fullPage = boolFromMap(opts, "full_page", false)
				maxChars = intFromMap(opts, "max_chars", maxChars)
			}
			var out any
			if err := record("capture", firstNonEmpty(url, "current"), func() error {
				// 带 url 时不要先拿页面：CapturePage 在 page_id 为空时会自己开页
				// （旧 capture_page action 就是这个语义，先 requirePage 会把它堵死）。
				pageID := currentPage
				if strings.TrimSpace(url) == "" {
					resolved, err := requirePage()
					if err != nil {
						return err
					}
					pageID = resolved
				}
				got, err := actor.CapturePage(runCtx, sessionID, pageID, url, waitText, waitMS, idleMS, fullPage, maxChars)
				if err != nil {
					return err
				}
				if got.Page.PageID != "" {
					currentPage = got.Page.PageID
					lastURL, lastTitl = got.Page.URL, got.Page.Title
				}
				addArtifact(got.Screenshot.ArtifactPath)
				out = toMap(got)
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
		"status": func() map[string]any {
			return toMap(actor.Status())
		},
		"new_tab": func(call goja.FunctionCall) goja.Value {
			url := strings.TrimSpace(call.Argument(0).String())
			var page BrowserPage
			if err := record("new_tab", url, func() error {
				opened, err := actor.Open(runCtx, sessionID, url)
				if err != nil {
					return err
				}
				page = opened
				currentPage = opened.PageID
				lastURL, lastTitl = opened.URL, opened.Title
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(pageToMap(page))
		},
		"list_tabs": func() []map[string]any {
			return pagesToSlice(actor.ListPages(sessionID))
		},
		"input_text": func(call goja.FunctionCall) goja.Value {
			text := call.Argument(0).String()
			return runSimple("input_text", truncateForStep(text), func(pageID string) error {
				return actor.InputText(runCtx, sessionID, pageID, text)
			})
		},
		"fill_form": func(call goja.FunctionCall) goja.Value {
			// 入参：[{selector|ref|label|placeholder, value}, ...] —— 批量填表，
			// 比一个字段一次 click+type 便宜得多（网络表单的常见形态）。
			var fields []BrowserFormField
			if arg := call.Argument(0); arg != nil && !goja.IsUndefined(arg) && !goja.IsNull(arg) {
				if list, ok := arg.Export().([]any); ok {
					for _, item := range list {
						obj, ok := item.(map[string]any)
						if !ok {
							continue
						}
						fields = append(fields, BrowserFormField{
							Ref:         stringFromMap(obj, "ref"),
							Selector:    stringFromMap(obj, "selector"),
							Text:        stringFromMap(obj, "text"),
							Placeholder: stringFromMap(obj, "placeholder"),
							Label:       stringFromMap(obj, "label"),
							Tag:         stringFromMap(obj, "tag"),
							InputType:   stringFromMap(obj, "input_type"),
							Value:       stringFromMap(obj, "value"),
						})
					}
				}
			}
			var out map[string]any
			if err := record("fill_form", fmt.Sprintf("%d fields", len(fields)), func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.FillForm(runCtx, sessionID, pageID, fields)
				if err != nil {
					return err
				}
				out = toMap(got)
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
		"search_and_open": func(call goja.FunctionCall) goja.Value {
			// 一次调用完成「找搜索框 → 输入 → 提交 → 等结果」。
			query := ""
			rawURL := ""
			idleMS := 500
			maxChars := 4000
			if opts, ok := asObject(call.Argument(0)); ok {
				query = stringFromMap(opts, "query")
				rawURL = stringFromMap(opts, "url")
				idleMS = intFromMap(opts, "network_idle_ms", idleMS)
				maxChars = intFromMap(opts, "max_chars", maxChars)
			} else {
				query = strings.TrimSpace(call.Argument(0).String())
			}
			if query == "" {
				panic(vm.ToValue("browser.search_and_open requires a query"))
			}
			var out map[string]any
			if err := record("search_and_open", query, func() error {
				pageID, err := requirePage()
				if err != nil {
					return err
				}
				got, err := actor.SearchAndOpen(runCtx, sessionID, pageID, rawURL, query, idleMS, maxChars)
				if err != nil {
					return err
				}
				if got.Page.PageID != "" {
					currentPage = got.Page.PageID
					lastURL, lastTitl = got.Page.URL, got.Page.Title
				}
				out = toMap(got)
				return nil
			}); err != nil {
				panic(vm.ToValue(err.Error()))
			}
			return vm.ToValue(out)
		},
	}
	if err := vm.Set("browser", api); err != nil {
		return result, fmt.Errorf("bind browser api: %w", err)
	}

	// 硬超时：脚本自身死循环时打断 VM（与 workflow_flow_function.go 同手法）。
	done := make(chan struct{})
	var (
		scriptVal goja.Value
		scriptErr error
	)
	go func() {
		defer close(done)
		scriptVal, scriptErr = vm.RunString("(function(){" + script + "})()")
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		vm.Interrupt(errors.New("browser script timeout"))
		<-done
		scriptErr = fmt.Errorf("browser script exceeded %s", timeout)
	case <-ctx.Done():
		vm.Interrupt(ctx.Err())
		<-done
		scriptErr = ctx.Err()
	}

	result.DurationMS = time.Since(started).Milliseconds()
	result.Logs = logs
	result.Steps = steps
	result.Artifacts = artifacts
	result.PageID = currentPage
	result.URL = lastURL
	result.Title = lastTitl

	// 失败步定位：最后一条失败记录就是脚本挂掉的地方。
	for _, step := range steps {
		if !step.OK && result.FailedStep == 0 {
			result.FailedStep = step.Index
		}
	}

	if scriptErr != nil {
		result.Error = scriptErr.Error()
		return result, nil
	}
	if scriptVal != nil && !goja.IsUndefined(scriptVal) && !goja.IsNull(scriptVal) {
		result.Result = scriptVal.Export()
	}
	result.OK = true
	return result, nil
}

// ---- 小工具 ----

func joinArgs(args []goja.Value) string {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		exported := arg.Export()
		switch v := exported.(type) {
		case string:
			parts = append(parts, v)
		default:
			if data, err := json.Marshal(v); err == nil {
				parts = append(parts, string(data))
			} else {
				parts = append(parts, arg.String())
			}
		}
	}
	return strings.Join(parts, " ")
}

func toMap(v any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]any{"raw": string(data)}
	}
	return out
}

func pageToMap(page BrowserPage) map[string]any { return toMap(page) }

func pagesToSlice(pages []BrowserPage) []map[string]any {
	out := make([]map[string]any, 0, len(pages))
	for _, page := range pages {
		out = append(out, pageToMap(page))
	}
	return out
}

func toAnySlice(elements []BrowserElement) []map[string]any {
	out := make([]map[string]any, 0, len(elements))
	for _, element := range elements {
		out = append(out, toMap(element))
	}
	return out
}

func asObject(v goja.Value) (map[string]any, bool) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, false
	}
	obj, ok := v.Export().(map[string]any)
	if !ok {
		return nil, false
	}
	return obj, true
}

func intFromMap(m map[string]any, key string, fallback int) int {
	raw, ok := m[key]
	if !ok {
		return fallback
	}
	switch v := raw.(type) {
	case int64:
		return int(v)
	case float64:
		return int(v)
	case int:
		return v
	}
	return fallback
}

func floatFromMap(m map[string]any, key string, fallback float64) float64 {
	raw, ok := m[key]
	if !ok {
		return fallback
	}
	switch v := raw.(type) {
	case int64:
		return float64(v)
	case float64:
		return v
	case int:
		return float64(v)
	}
	return fallback
}

func stringFromMap(m map[string]any, key string) string {
	raw, ok := m[key]
	if !ok {
		return ""
	}
	if s, ok := raw.(string); ok {
		return s
	}
	return ""
}

func boolFromMap(m map[string]any, key string, fallback bool) bool {
	raw, ok := m[key]
	if !ok {
		return fallback
	}
	if b, ok := raw.(bool); ok {
		return b
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func truncateForStep(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// toLocator 把脚本里的目标值转成定位器。约定尽量少让人猜：
//   - "@e3"          → ref（snap()/find() 返回的元素引用）
//   - "#id"/".cls"/"[name=x]"/"div > a"/"button" → CSS 选择器
//   - 其它字符串      → 按可见文本匹配
//   - 对象            → {ref, selector, text, placeholder, label, tag, href_contains}
func toLocator(v goja.Value) BrowserLocator {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return BrowserLocator{}
	}
	if obj, ok := asObject(v); ok {
		return BrowserLocator{
			Ref:          stringFromMap(obj, "ref"),
			Selector:     stringFromMap(obj, "selector"),
			Text:         stringFromMap(obj, "text"),
			Placeholder:  stringFromMap(obj, "placeholder"),
			Label:        stringFromMap(obj, "label"),
			Tag:          stringFromMap(obj, "tag"),
			HrefContains: stringFromMap(obj, "href_contains"),
		}
	}
	raw := strings.TrimSpace(v.String())
	if raw == "" {
		return BrowserLocator{}
	}
	if strings.HasPrefix(raw, "@") {
		return BrowserLocator{Ref: strings.TrimPrefix(raw, "@")}
	}
	if looksLikeSelector(raw) {
		return BrowserLocator{Selector: raw}
	}
	return BrowserLocator{Text: raw}
}

func looksLikeSelector(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '#', '.', '[', '*', '>', ':':
		return true
	}
	if strings.ContainsAny(s, ">[]") {
		return true
	}
	// 纯小写标识符（button / input / a）当作标签名，比文本匹配更稳。
	for i, r := range s {
		if r >= 'a' && r <= 'z' {
			continue
		}
		if (r >= '0' && r <= '9' || r == '-') && i > 0 {
			continue
		}
		return false
	}
	return true
}

func isZeroLocator(locator BrowserLocator) bool {
	return strings.TrimSpace(locator.Ref) == "" &&
		strings.TrimSpace(locator.Selector) == "" &&
		strings.TrimSpace(locator.Text) == "" &&
		strings.TrimSpace(locator.Placeholder) == "" &&
		strings.TrimSpace(locator.Label) == "" &&
		strings.TrimSpace(locator.Tag) == "" &&
		strings.TrimSpace(locator.HrefContains) == ""
}

func locatorLabel(locator BrowserLocator) string {
	switch {
	case strings.TrimSpace(locator.Ref) != "":
		return "@" + strings.TrimSpace(locator.Ref)
	case strings.TrimSpace(locator.Selector) != "":
		return strings.TrimSpace(locator.Selector)
	case strings.TrimSpace(locator.Text) != "":
		return "text=" + strings.TrimSpace(locator.Text)
	case strings.TrimSpace(locator.Placeholder) != "":
		return "placeholder=" + strings.TrimSpace(locator.Placeholder)
	case strings.TrimSpace(locator.Label) != "":
		return "label=" + strings.TrimSpace(locator.Label)
	case strings.TrimSpace(locator.Tag) != "":
		return "tag=" + strings.TrimSpace(locator.Tag)
	default:
		return "href~" + strings.TrimSpace(locator.HrefContains)
	}
}

// sortStepsByIndex 只用于测试断言的稳定输出。
func sortStepsByIndex(steps []BrowserStep) {
	sort.Slice(steps, func(i, j int) bool { return steps[i].Index < steps[j].Index })
}
