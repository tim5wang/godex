package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

// TestBrowserRunScriptSmoke 用真实 Chromium 验证 run 动作端到端可用：
// 一次工具调用内完成 goto → type → click → wait → evalJS 读取结果。
// 默认跳过（需要下载/启动浏览器），GODEX_BROWSER_SMOKE=1 时执行。
func TestBrowserRunScriptSmoke(t *testing.T) {
	if os.Getenv("GODEX_BROWSER_SMOKE") == "" {
		t.Skip("set GODEX_BROWSER_SMOKE=1 to run rod-backed browser smoke test")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Counter</title></head><body>
<h1 id="title">Counter</h1>
<input id="name" placeholder="Your name">
<button id="go" onclick="document.getElementById('out').textContent='Hello '+document.getElementById('name').value;">Go</button>
<p id="out">waiting</p>
</body></html>`))
	}))
	defer server.Close()

	service := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 20,
		IdleTimeoutSeconds:   60,
		MaxPagesPerSession:   2,
		AllowPrivateHosts:    true,
	}, t.TempDir())
	defer func() {
		service.mu.Lock()
		service.stopLocked()
		service.mu.Unlock()
	}()

	script := `
browser.goto("` + server.URL + `");
browser.type("#name", "godex");
browser.click("#go");
browser.wait({text: "Hello godex", ms: 0});
const out = browser.evalJS("document.getElementById('out').textContent");
const title = browser.title();
console.log("out=" + out);
return { out: out, title: title, steps: "ok" };
`
	// 冒烟里不预开页面：第一个 goto 需要自己 Open，顺带验证 open 分支。
	result, err := RunBrowserScript(context.Background(), service, "session-run", "", t.TempDir(), script, 90*time.Second)
	if err != nil {
		t.Fatalf("run script: %v", err)
	}
	if !result.OK {
		t.Fatalf("expected ok run, got error %q (steps=%+v logs=%+v)", result.Error, result.Steps, result.Logs)
	}
	payload, ok := result.Result.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T (%#v)", result.Result, result.Result)
	}
	if payload["out"] != "Hello godex" {
		t.Fatalf("expected DOM read to show clicked result, got %#v", payload["out"])
	}
	if !strings.Contains(strings.ToLower(asString(payload["title"])), "counter") {
		t.Fatalf("expected page title, got %#v", payload["title"])
	}
	// goto/type/click/wait/evalJS = 5 步，全部成功。
	if len(result.Steps) != 5 {
		t.Fatalf("expected 5 steps, got %d (%+v)", len(result.Steps), result.Steps)
	}
	for _, step := range result.Steps {
		if !step.OK {
			t.Fatalf("step %d (%s) failed: %s", step.Index, step.Op, step.Error)
		}
	}
	if strings.TrimSpace(result.PageID) == "" {
		t.Fatalf("expected run to report the page it operated on")
	}
	if !strings.HasPrefix(result.URL, "http://127.0.0.1") {
		t.Fatalf("expected run to report the page url, got %q", result.URL)
	}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
