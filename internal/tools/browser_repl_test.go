package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

// fakeBrowserActor 是 browserActor 的假实现：只记录调用、返回可预期的值，
// 让 REPL 执行器的语义（参数翻译、步骤日志、失败定位）可以脱离真实浏览器测试。
type fakeBrowserActor struct {
	openedURL   string
	navigated   []string
	clicks      []BrowserLocator
	types       []string
	evals       []string
	waitTexts   []string
	waitTimes   []int
	snapCalls   int
	pages       []BrowserPage
	failOnClick bool
	evalResult  any
	// ops 记录新原语的调用轨迹（顺序不重要，断言用）。
	ops         []string
	elementText string
}

func newFakeBrowserActor() *fakeBrowserActor {
	return &fakeBrowserActor{
		pages: []BrowserPage{{PageID: "p1", URL: "https://example.com", Title: "Example"}},
	}
}

func (f *fakeBrowserActor) Open(_ context.Context, sessionID, rawURL string) (BrowserPage, error) {
	f.openedURL = rawURL
	f.pages = append(f.pages, BrowserPage{PageID: "p2", URL: rawURL, Title: "Opened"})
	return BrowserPage{PageID: "p2", URL: rawURL, Title: "Opened"}, nil
}

func (f *fakeBrowserActor) Navigate(_ context.Context, sessionID, pageID, rawURL string) (BrowserPage, error) {
	f.navigated = append(f.navigated, pageID+"|"+rawURL)
	return BrowserPage{PageID: pageID, URL: rawURL, Title: "Navigated"}, nil
}

func (f *fakeBrowserActor) Snapshot(_ context.Context, sessionID, pageID string, maxChars int) (BrowserSnapshot, error) {
	f.snapCalls++
	return BrowserSnapshot{
		PageID: pageID,
		URL:    "https://example.com/list",
		Title:  "List",
		Text:   "three rows",
		Elements: []BrowserElement{
			{Ref: "l1", Selector: "#row1", Tag: "tr", Text: "row one"},
			{Ref: "l2", Selector: "#row2", Tag: "tr", Text: "row two"},
		},
	}, nil
}

func (f *fakeBrowserActor) Find(_ context.Context, sessionID, pageID string, locator BrowserLocator, limit int) ([]BrowserElement, error) {
	return []BrowserElement{{Ref: "l9", Selector: ".hit", Text: locator.Text}}, nil
}

func (f *fakeBrowserActor) ClickTarget(_ context.Context, sessionID, pageID string, locator BrowserLocator) error {
	if f.failOnClick {
		return fmt.Errorf("element is not clickable")
	}
	f.clicks = append(f.clicks, locator)
	return nil
}

func (f *fakeBrowserActor) TypeTarget(_ context.Context, sessionID, pageID string, locator BrowserLocator, text string) error {
	f.types = append(f.types, locatorLabel(locator)+"="+text)
	return nil
}

func (f *fakeBrowserActor) Press(_ context.Context, sessionID, pageID, key string) error { return nil }

func (f *fakeBrowserActor) Wait(_ context.Context, sessionID, pageID, text string, timeMS int) error {
	f.waitTexts = append(f.waitTexts, text)
	f.waitTimes = append(f.waitTimes, timeMS)
	return nil
}

func (f *fakeBrowserActor) Screenshot(_ context.Context, sessionID, pageID string, fullPage bool) (string, error) {
	return "/tmp/fake-shot.png", nil
}

func (f *fakeBrowserActor) ListPages(sessionID string) []BrowserPage { return f.pages }

func (f *fakeBrowserActor) ActivatePage(_ context.Context, sessionID, pageID string) ([]BrowserPage, error) {
	return f.pages, nil
}

func (f *fakeBrowserActor) Close(sessionID, pageID string) error { return nil }

func (f *fakeBrowserActor) EvalJS(_ context.Context, sessionID, pageID, expr string) (any, error) {
	f.evals = append(f.evals, expr)
	if f.evalResult != nil {
		return f.evalResult, nil
	}
	return "eval-ok", nil
}

// ---- 方案 B 新增原语在假实现上的空壳：只在测试需要断言的项上记值。 ----

func (f *fakeBrowserActor) GoBack(_ context.Context, sessionID, pageID string) error {
	f.ops = append(f.ops, "go_back")
	return nil
}

func (f *fakeBrowserActor) GoForward(_ context.Context, sessionID, pageID string) error {
	f.ops = append(f.ops, "go_forward")
	return nil
}

func (f *fakeBrowserActor) Reload(_ context.Context, sessionID, pageID string) error {
	f.ops = append(f.ops, "reload")
	return nil
}

func (f *fakeBrowserActor) ElementText(_ context.Context, sessionID, pageID string, locator BrowserLocator) (string, error) {
	f.ops = append(f.ops, "text:"+locatorLabel(locator))
	return f.elementText, nil
}

func (f *fakeBrowserActor) Hover(_ context.Context, sessionID, pageID string, locator BrowserLocator) error {
	f.ops = append(f.ops, "hover:"+locatorLabel(locator))
	return nil
}

func (f *fakeBrowserActor) Scroll(_ context.Context, sessionID, pageID, direction string, amount float64, locator BrowserLocator) error {
	f.ops = append(f.ops, fmt.Sprintf("scroll:%s:%.0f", direction, amount))
	return nil
}

func (f *fakeBrowserActor) PressKey(_ context.Context, sessionID, pageID, key string, modifiers []string) error {
	f.ops = append(f.ops, "press:"+strings.Join(modifiers, "+")+"+"+key)
	return nil
}

func (f *fakeBrowserActor) InputText(_ context.Context, sessionID, pageID, text string) error {
	f.ops = append(f.ops, "input_text:"+text)
	return nil
}

func (f *fakeBrowserActor) WaitNetworkIdle(_ context.Context, sessionID, pageID string, idleMS int) error {
	f.ops = append(f.ops, "wait_idle")
	return nil
}

func (f *fakeBrowserActor) NetworkSnapshot(_ context.Context, sessionID, pageID string, maxEntries int) (BrowserNetworkSnapshot, error) {
	f.ops = append(f.ops, "network")
	return BrowserNetworkSnapshot{PageID: pageID}, nil
}

func (f *fakeBrowserActor) CapturePage(_ context.Context, sessionID, pageID, rawURL, waitText string, waitMS, idleMS int, fullPage bool, maxChars int) (BrowserCaptureResult, error) {
	f.ops = append(f.ops, "capture")
	return BrowserCaptureResult{Page: BrowserPage{PageID: pageID, URL: rawURL}}, nil
}

func (f *fakeBrowserActor) Download(_ context.Context, sessionID, pageID string, locator BrowserLocator, rawURL, fileName string) (BrowserDownloadResult, error) {
	f.ops = append(f.ops, "download")
	return BrowserDownloadResult{PageID: pageID, FileName: fileName, URL: rawURL}, nil
}

func (f *fakeBrowserActor) UploadFiles(_ context.Context, sessionID, pageID string, locator BrowserLocator, paths []string) error {
	f.ops = append(f.ops, fmt.Sprintf("upload:%d", len(paths)))
	return nil
}

func (f *fakeBrowserActor) Cookies(_ context.Context, sessionID, pageID string) (any, error) {
	f.ops = append(f.ops, "cookies")
	return []map[string]any{{"name": "sid", "value": "abc"}}, nil
}

func (f *fakeBrowserActor) SetCookies(_ context.Context, sessionID, pageID string, cookies []map[string]any) error {
	f.ops = append(f.ops, fmt.Sprintf("set_cookies:%d", len(cookies)))
	return nil
}

func (f *fakeBrowserActor) ClearCookies(_ context.Context, sessionID, pageID string) error {
	f.ops = append(f.ops, "clear_cookies")
	return nil
}

func (f *fakeBrowserActor) Status() BrowserStatus {
	return BrowserStatus{Enabled: true, Running: true}
}

func (f *fakeBrowserActor) FillForm(_ context.Context, sessionID, pageID string, fields []BrowserFormField) (BrowserFillFormResult, error) {
	f.ops = append(f.ops, fmt.Sprintf("fill_form:%d", len(fields)))
	return BrowserFillFormResult{PageID: pageID, FilledFields: len(fields)}, nil
}

func (f *fakeBrowserActor) SearchAndOpen(_ context.Context, sessionID, pageID, rawURL, query string, idleMS, maxChars int) (BrowserSearchResult, error) {
	f.ops = append(f.ops, "search_and_open:"+query)
	return BrowserSearchResult{Page: BrowserPage{PageID: pageID, URL: rawURL}, Query: query}, nil
}

func TestBrowserRunScriptExecutesWholeFlowInOneCall(t *testing.T) {
	actor := newFakeBrowserActor()
	script := `
browser.goto("https://example.com/list");
const s = browser.snap({max_chars: 800});
const rows = s.elements.filter(e => e.tag === "tr");
for (const row of rows) { browser.click("@" + row.ref); }
browser.type("#q", "hello");
browser.wait({text: "Done", ms: 0});
console.log("rows", rows.length);
return { rows: rows.length, url: browser.url() };
`
	result, err := RunBrowserScript(context.Background(), actor, "sess-1", "", "/ws", script, 5*time.Second)
	if err != nil {
		t.Fatalf("run script: %v", err)
	}
	if !result.OK {
		t.Fatalf("expected ok run, got error %q", result.Error)
	}
	// goto 没有页面时走 Open；之后复用同一页面。
	if actor.openedURL != "https://example.com/list" {
		t.Fatalf("expected open with target url, got %q", actor.openedURL)
	}
	if len(actor.clicks) != 2 {
		t.Fatalf("expected 2 loop clicks, got %d", len(actor.clicks))
	}
	if actor.clicks[0].Ref != "l1" || actor.clicks[1].Ref != "l2" {
		t.Fatalf("expected refs l1/l2 from snap, got %+v", actor.clicks)
	}
	if len(actor.types) != 1 || actor.types[0] != "#q=hello" {
		t.Fatalf("expected css selector type, got %+v", actor.types)
	}
	if len(actor.waitTexts) != 1 || actor.waitTexts[0] != "Done" {
		t.Fatalf("expected wait by text, got %+v", actor.waitTexts)
	}
	payload, ok := result.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", result.Result)
	}
	if payload["rows"] != int64(2) {
		t.Fatalf("expected rows=2, got %#v", payload["rows"])
	}
	if payload["url"] != "https://example.com/list" {
		t.Fatalf("expected last url, got %#v", payload["url"])
	}
	if len(result.Logs) != 1 {
		t.Fatalf("expected one console log, got %+v", result.Logs)
	}
	// 步骤日志：goto snap click click type wait —— 循环里的每一步都记。
	if len(result.Steps) != 6 {
		t.Fatalf("expected 6 recorded steps, got %d (%+v)", len(result.Steps), result.Steps)
	}
	if result.PageID != "p2" || result.URL != "https://example.com/list" {
		t.Fatalf("expected run to report page/url, got %q %q", result.PageID, result.URL)
	}
}

func TestBrowserRunScriptLocatorInference(t *testing.T) {
	cases := []struct {
		script string
		want   BrowserLocator
	}{
		{`browser.click("@e7");`, BrowserLocator{Ref: "e7"}},
		{`browser.click("#submit");`, BrowserLocator{Selector: "#submit"}},
		{`browser.click("div.row > a");`, BrowserLocator{Selector: "div.row > a"}},
		{`browser.click("button");`, BrowserLocator{Selector: "button"}},
		{`browser.click("Sign in");`, BrowserLocator{Text: "Sign in"}},
		{`browser.click({text: "Sign in"});`, BrowserLocator{Text: "Sign in"}},
		{`browser.click({placeholder: "Email"});`, BrowserLocator{Placeholder: "Email"}},
	}
	for _, tc := range cases {
		actor := newFakeBrowserActor()
		result, err := RunBrowserScript(context.Background(), actor, "sess", "p1", "/ws", tc.script, 3*time.Second)
		if err != nil {
			t.Fatalf("run %q: %v", tc.script, err)
		}
		if !result.OK {
			t.Fatalf("script %q failed: %s", tc.script, result.Error)
		}
		if len(actor.clicks) != 1 {
			t.Fatalf("script %q: expected one click, got %d", tc.script, len(actor.clicks))
		}
		if actor.clicks[0] != tc.want {
			t.Fatalf("script %q: locator %+v, want %+v", tc.script, actor.clicks[0], tc.want)
		}
	}
}

func TestBrowserRunScriptReportsFailureStep(t *testing.T) {
	actor := newFakeBrowserActor()
	actor.failOnClick = true
	script := `
browser.goto("https://example.com");
const s = browser.snap();
browser.click("@" + s.elements[0].ref);
return "unreachable";
`
	result, err := RunBrowserScript(context.Background(), actor, "sess", "", "/ws", script, 5*time.Second)
	if err != nil {
		t.Fatalf("run script returned error instead of a failed result: %v", err)
	}
	if result.OK {
		t.Fatalf("expected failed run")
	}
	if result.Error == "" {
		t.Fatalf("expected error message on failed run")
	}
	// goto=1 snap=2 click=3：失败步应指向 click。
	if result.FailedStep != 3 {
		t.Fatalf("expected failed step 3, got %d", result.FailedStep)
	}
	if len(result.Steps) != 3 {
		t.Fatalf("expected 3 steps, got %d", len(result.Steps))
	}
	if result.Steps[2].OK {
		t.Fatalf("expected last step marked failed, got %+v", result.Steps[2])
	}
}

func TestBrowserRunScriptTimeoutInterruptsVM(t *testing.T) {
	actor := newFakeBrowserActor()
	started := time.Now()
	result, err := RunBrowserScript(context.Background(), actor, "sess", "p1", "/ws", `while (true) {}`, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("expected timeout to be reported in the result, got error %v", err)
	}
	if result.OK {
		t.Fatalf("expected timeout to fail the run")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timeout was not enforced promptly: %s", elapsed)
	}
}

func TestBrowserRunScriptRequiresSessionAndScript(t *testing.T) {
	actor := newFakeBrowserActor()
	if _, err := RunBrowserScript(context.Background(), actor, "", "p1", "/ws", `return 1;`, time.Second); err == nil {
		t.Fatalf("expected missing session error")
	}
	if _, err := RunBrowserScript(context.Background(), actor, "sess", "p1", "/ws", "   ", time.Second); err == nil {
		t.Fatalf("expected empty script error")
	}
}

func TestNewBrowserToolSchemaExposesRunAction(t *testing.T) {
	tool := NewBrowserTool(NewBrowserService(config.BrowserConfig{
		Enabled: true,
	}, t.TempDir()), t.TempDir())
	spec := tool.Spec()
	props, ok := spec.InputSchema["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected properties map, got %#v", spec.InputSchema["properties"])
	}
	actionSchema, ok := props["action"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected action schema map, got %#v", props["action"])
	}
	enums, ok := actionSchema["enum"].([]string)
	if !ok {
		if raw, okAny := actionSchema["enum"].([]interface{}); okAny {
			enums = make([]string, 0, len(raw))
			for _, item := range raw {
				if value, ok := item.(string); ok {
					enums = append(enums, value)
				}
			}
		}
	}
	if !containsString(enums, "run") {
		t.Fatalf("expected run in browser action enum, got %v", enums)
	}
	for _, field := range []string{"script", "timeout_ms"} {
		if _, ok := props[field]; !ok {
			t.Fatalf("expected %q property for action=run", field)
		}
	}
}

// --- 步骤流（browser.step）验证 ---
//
// 面板的「正在做什么」完全依赖这条实时通道；只验证 run 能跑通并不能证明
// 步骤真的发出去了，所以这里直接断言通知器的收包内容。

// stepSinkActor 在 fakeBrowserActor 之上实现 browserStepSink，记录实时上报。
type stepSinkActor struct {
	*fakeBrowserActor
	notified []BrowserStep
}

func (s *stepSinkActor) NotifyStep(sessionID string, step BrowserStep) {
	s.notified = append(s.notified, step)
}

func TestBrowserRunScriptEmitsEachStepToNotifier(t *testing.T) {
	actor := &stepSinkActor{fakeBrowserActor: newFakeBrowserActor()}
	script := `
browser.goto("https://example.com");
const s = browser.snap();
browser.click("@" + s.elements[0].ref);
return "done";
`
	result, err := RunBrowserScript(context.Background(), actor, "sess", "", "/ws", script, 5*time.Second)
	if err != nil {
		t.Fatalf("run script: %v", err)
	}
	if !result.OK {
		t.Fatalf("expected ok run, got %q", result.Error)
	}
	// goto / snap / click 三条原语都应实时上报，且 index 连续。
	wantOps := []string{"goto", "snap", "click"}
	if len(actor.notified) != len(wantOps) {
		t.Fatalf("expected %d notified steps, got %d (%+v)", len(wantOps), len(actor.notified), actor.notified)
	}
	for i, want := range wantOps {
		if actor.notified[i].Op != want {
			t.Fatalf("step %d: expected op %q, got %q", i, want, actor.notified[i].Op)
		}
		if actor.notified[i].Index != i+1 {
			t.Fatalf("step %d: expected index %d, got %d", i, i+1, actor.notified[i].Index)
		}
		if !actor.notified[i].OK {
			t.Fatalf("step %d (%s): expected ok, got error %q", i, want, actor.notified[i].Error)
		}
	}
	// 上报步数必须与最终结果一致，否则面板进度会和实际执行对不上。
	if len(actor.notified) != len(result.Steps) {
		t.Fatalf("notified %d steps but result carries %d", len(actor.notified), len(result.Steps))
	}
}

func TestBrowserRunScriptNotifiesFailedStep(t *testing.T) {
	actor := &stepSinkActor{fakeBrowserActor: newFakeBrowserActor()}
	actor.failOnClick = true
	script := `
browser.goto("https://example.com");
browser.click("#missing");
return "unreachable";
`
	if _, err := RunBrowserScript(context.Background(), actor, "sess", "", "/ws", script, 5*time.Second); err != nil {
		t.Fatalf("run script: %v", err)
	}
	if len(actor.notified) != 2 {
		t.Fatalf("expected 2 notified steps, got %d", len(actor.notified))
	}
	last := actor.notified[len(actor.notified)-1]
	// 失败步必须带 ok=false 与错误文本到达前端，否则面板无法指出卡在哪一步。
	if last.OK {
		t.Fatalf("expected failed step to be reported as not ok")
	}
	if last.Error == "" {
		t.Fatalf("expected failed step to carry an error message")
	}
}

// actorWithoutStepSink 确认不实现 browserStepSink 的 actor 仍能正常跑脚本
// （接口断言取能力，不能因此要求所有实现都实现它）。
func TestBrowserRunScriptWorksWithoutStepSink(t *testing.T) {
	actor := newFakeBrowserActor()
	result, err := RunBrowserScript(context.Background(), actor, "sess", "", "/ws", `browser.goto("https://example.com"); return 1;`, 5*time.Second)
	if err != nil {
		t.Fatalf("run script: %v", err)
	}
	if !result.OK {
		t.Fatalf("expected ok run without a step sink, got %q", result.Error)
	}
}
