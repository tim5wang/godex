package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/mcp"
)

// 真实第三方驱动 POC（GODEX_BROWSER_POC=1 时执行）。
//
// 这是「第三方 browser-use 做主线 + godex 内嵌小窗做观察层」这条路线唯一的
// 端到端证据。前面的收养冒烟测试里「第三方」是 godex 第二个 BrowserService，
// 同构但不等于真实第三方；这里换成真的 @playwright/mcp，走真的 MCP 协议。
//
// 拓扑：
//
//	godex BrowserService ── 拉起 Chromium（cdp_listen 固定端口，面板从这里取帧）
//	        ▲
//	        │ 同一个 Chromium
//	        │
//	playwright-mcp（stdio，--cdp-endpoint 指向该端口）── 由 godex 的 MCP 客户端拉起
//
// 验收：
//  1. MCP 握手成功、能列出 playwright 的工具
//  2. 通过 MCP 调 browser_navigate，由第三方在共享 Chromium 里建页
//  3. godex 收养后能看见该页面，且帧流会话归属校验放行
//  4. 能读到该页面的真实内容（证明看的是同一个活页面）
func TestPlaywrightMCPExternalDriverPOC(t *testing.T) {
	if os.Getenv("GODEX_BROWSER_POC") == "" {
		t.Skip("set GODEX_BROWSER_POC=1 to run the real playwright-mcp POC")
	}

	// 目标页面：内容用于验证「godex 与第三方看的是同一个活页面」。
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>POC Target</title></head>
<body><h1 id="marker">driven by playwright-mcp</h1></body></html>`))
	}))
	defer pageSrv.Close()

	port := reserveLocalPort(t)

	// godex 侧：自己拉起 Chromium，并固定 CDP 端口供第三方接入。
	panel := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 30,
		IdleTimeoutSeconds:   120,
		MaxPagesPerSession:   5,
		AllowPrivateHosts:    true,
		CDPListen:            fmt.Sprintf("127.0.0.1:%d", port),
	}, t.TempDir())
	defer func() {
		panel.mu.Lock()
		panel.stopLocked()
		panel.mu.Unlock()
	}()
	if _, err := panel.Open(context.Background(), "panel-session", pageSrv.URL+"?owned=godex"); err != nil {
		t.Fatalf("panel open: %v", err)
	}
	wsURL := waitForCDPWebSocketURL(t, port)
	t.Logf("shared Chromium CDP endpoint: %s", wsURL)

	// 第三方侧：真实的 playwright-mcp，经 godex 的 MCP 客户端以 stdio 拉起。
	manager := mcp.NewManager("", t.TempDir(), t.TempDir())
	defer manager.Close()

	server := mcp.ServerConfig{
		Name:    "playwright",
		Type:    mcp.ServerTypeStdio,
		Command: "npx",
		Args: []string{
			"-y", "@playwright/mcp@latest",
			"--cdp-endpoint", wsURL,
			"--vision",
			"--isolated",
		},
		Env: map[string]string{
			// npx 需要能定位 node 与自身缓存。
			"PATH": os.Getenv("PATH"),
			"HOME": os.Getenv("HOME"),
		},
	}
	if err := manager.UpsertTransientServer(server); err != nil {
		t.Fatalf("register playwright-mcp: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// 1) MCP 握手 + 工具发现。
	toolsList, err := manager.ListServerTools(ctx, "playwright")
	if err != nil {
		t.Fatalf("list playwright-mcp tools (MCP handshake): %v", err)
	}
	if len(toolsList) == 0 {
		t.Fatalf("playwright-mcp exposed no tools")
	}
	names := make([]string, 0, len(toolsList))
	hasNavigate := false
	for _, tool := range toolsList {
		names = append(names, tool.Name)
		if tool.Name == "browser_navigate" {
			hasNavigate = true
		}
	}
	t.Logf("playwright-mcp exposed %d tools: %s", len(names), strings.Join(names, ", "))
	if !hasNavigate {
		t.Fatalf("expected browser_navigate among playwright-mcp tools, got %v", names)
	}

	// 收养之前：godex 只知道自己建的页面（第三方页面此时对它不可见）。
	before := panel.ListPages("panel-session")
	t.Logf("pages known to godex before adoption: %d", len(before))

	// 2) 通过 MCP 让第三方在共享 Chromium 里打开页面。
	callCtx, callCancel := context.WithTimeout(ctx, 120*time.Second)
	defer callCancel()
	result, err := manager.CallTool(callCtx, "playwright", "browser_navigate", map[string]any{
		"url": pageSrv.URL + "?owned=playwright",
	})
	if err != nil {
		t.Fatalf("call browser_navigate: %v", err)
	}
	if result.IsError {
		t.Fatalf("browser_navigate returned an error: %s", result.Text)
	}
	t.Logf("browser_navigate ok: %s", truncateForStep(result.Text))

	// 3) 收养：把第三方建的页面纳管进 godex 会话。
	adopted := panel.AdoptExternalPages(context.Background(), "panel-session")
	t.Logf("pages known to godex after adoption: %d", len(adopted))

	var external *BrowserPage
	for i := range adopted {
		if strings.Contains(adopted[i].URL, "owned=playwright") {
			external = &adopted[i]
			break
		}
	}
	if external == nil {
		urls := make([]string, 0, len(adopted))
		for _, page := range adopted {
			urls = append(urls, page.URL)
		}
		t.Fatalf("playwright-mcp's page was not adopted; godex sees: %v", urls)
	}
	if external.SessionID != "panel-session" {
		t.Fatalf("adopted page belongs to %q, want panel-session", external.SessionID)
	}

	// 帧流的会话归属校验必须放行——这是小窗能不能出画面的那道闸。
	if err := panel.ValidateFramePage("panel-session", external.PageID); err != nil {
		t.Fatalf("frame stream rejected the playwright-mcp page: %v", err)
	}

	// 4) 读到真实内容：证明 godex 看的是第三方正在操作的那个活页面。
	snap, err := panel.Snapshot(context.Background(), "panel-session", external.PageID, 2000)
	if err != nil {
		t.Fatalf("snapshot the externally driven page: %v", err)
	}
	if !strings.Contains(snap.Title, "POC Target") {
		t.Fatalf("expected the page title from the externally driven page, got %q", snap.Title)
	}
	if !strings.Contains(snap.Text, "driven by playwright-mcp") {
		t.Fatalf("expected the page body from the externally driven page, got %q", snap.Text)
	}

	// 帧流本身也要能订阅（不实际读帧，只确认订阅不立即 EOF）。
	frames, stop := panel.SubscribeFrames("panel-session", external.PageID)
	defer stop()
	select {
	case frame, ok := <-frames:
		if !ok {
			t.Fatalf("frame stream closed immediately for the adopted page")
		}
		t.Logf("first frame received: %d bytes, codec=%q", len(frame.JPEG), frame.Codec)
	case <-time.After(45 * time.Second):
		t.Fatalf("no frame arrived within 45s for the adopted page")
	}
}
