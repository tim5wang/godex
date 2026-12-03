package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
)

// 真实浏览器上的收养验证（默认跳过，GODEX_BROWSER_SMOKE=1 时执行）。
//
// 模拟的正是「第三方驱动 + godex 内嵌小窗」的拓扑：
//
//	服务 A（godex，带面板）：自己拉起 Chromium，并用 cdp_listen 固定调试端口
//	服务 B（扮演第三方驱动）：通过 cdp_url 连到同一个 Chromium，在其中新建页面
//	服务 A：调用收养，应当看见 B 建的页面，并让帧流通过会话归属校验
//
// 这是收养机制唯一的端到端证据：单元测试用注入的枚举器，证明不了真实 CDP
// 枚举与 rod 页面句柄能被纳管。
func TestBrowserAdoptExternalPagesSmoke(t *testing.T) {
	if os.Getenv("GODEX_BROWSER_SMOKE") == "" {
		t.Skip("set GODEX_BROWSER_SMOKE=1 to run rod-backed browser smoke test")
	}

	// 页面内容用于验证收养后确实能读到外部页面的元信息。
	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>External Page</title></head><body><h1>built by the other client</h1></body></html>`))
	}))
	defer pageSrv.Close()

	port := reserveLocalPort(t)

	// 服务 A：godex 自己拉起浏览器，并对外暴露固定 CDP 端口。
	owner := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 20,
		IdleTimeoutSeconds:   60,
		MaxPagesPerSession:   3,
		AllowPrivateHosts:    true,
		CDPListen:            fmt.Sprintf("127.0.0.1:%d", port),
	}, t.TempDir())
	defer func() {
		owner.mu.Lock()
		owner.stopLocked()
		owner.mu.Unlock()
	}()

	// A 打开一个自有页面，触发浏览器启动。
	if _, err := owner.Open(context.Background(), "panel-session", pageSrv.URL); err != nil {
		t.Fatalf("owner open: %v", err)
	}

	// 等调试端口可用。
	wsURL := waitForCDPWebSocketURL(t, port)

	// 服务 B：扮演第三方驱动，连同一个 Chromium 并新建页面。
	driver := NewBrowserService(config.BrowserConfig{
		Enabled:              true,
		Headless:             true,
		ActionTimeoutSeconds: 20,
		IdleTimeoutSeconds:   60,
		MaxPagesPerSession:   3,
		AllowPrivateHosts:    true,
		CDPURL:               wsURL,
	}, t.TempDir())
	defer func() {
		// 只断开连接，不关闭共享浏览器（那是 A 的）。
		driver.mu.Lock()
		driver.stopLocked()
		driver.mu.Unlock()
	}()

	externalPage, err := driver.Open(context.Background(), "driver-session", pageSrv.URL+"?from=external")
	if err != nil {
		t.Fatalf("driver open: %v", err)
	}
	t.Logf("driver created page %s (%s)", externalPage.PageID, externalPage.URL)

	// A 此时并不知道 B 建了页面：这正是第三方驱动场景下的原始状态。
	if pages := owner.ListPages("panel-session"); len(pages) != 1 {
		t.Fatalf("expected owner to know only its own page before adoption, got %d", len(pages))
	}

	// 收养：把同一 Chromium 里 A 不认识的页面纳管进会话。
	adopted := owner.AdoptExternalPages(context.Background(), "panel-session")
	if len(adopted) < 2 {
		t.Fatalf("expected adoption to add the external page, owner now sees %d page(s): %+v", len(adopted), adopted)
	}

	// 找出来自 B 的那一页：URL 带 from=external。
	var found *BrowserPage
	for i := range adopted {
		if strings.Contains(adopted[i].URL, "from=external") {
			found = &adopted[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("adopted pages do not include the external page: %+v", adopted)
	}
	if found.SessionID != "panel-session" {
		t.Fatalf("adopted page should belong to the asking session, got %q", found.SessionID)
	}

	// 关键断言：收养之后，帧流的会话归属校验必须放行——这正是之前 403 的那一步。
	if err := owner.ValidateFramePage("panel-session", found.PageID); err != nil {
		t.Fatalf("frame stream must accept the adopted page, got %v", err)
	}

	// 并且能真的读到外部页面的内容（证明纳管的页面句柄是活的，不是空壳）。
	snap, err := owner.Snapshot(context.Background(), "panel-session", found.PageID, 2000)
	if err != nil {
		t.Fatalf("snapshot adopted page: %v", err)
	}
	if !strings.Contains(snap.Title, "External Page") {
		t.Fatalf("expected to read the external page title, got %q", snap.Title)
	}

	// 幂等：再收养一次不应重复登记同一批页面。
	again := owner.AdoptExternalPages(context.Background(), "panel-session")
	if len(again) != len(adopted) {
		t.Fatalf("adoption should be idempotent: %d then %d", len(adopted), len(again))
	}
}

// reserveLocalPort 取一个当前空闲的本地端口交给 cdp_listen 使用。
func reserveLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return port
}

// waitForCDPWebSocketURL 轮询调试端口，返回 browser 级 WebSocket 地址。
// 必须用 browser 级（/devtools/browser/...）而非 page 级：后者看不到其它页面。
func waitForCDPWebSocketURL(t *testing.T, port int) string {
	t.Helper()
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get(endpoint)
		if err != nil {
			lastErr = err
			time.Sleep(200 * time.Millisecond)
			continue
		}
		var payload struct {
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&payload)
		_ = resp.Body.Close()
		if decodeErr != nil {
			lastErr = decodeErr
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if payload.WebSocketDebuggerURL != "" {
			return payload.WebSocketDebuggerURL
		}
		lastErr = fmt.Errorf("empty webSocketDebuggerUrl")
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("cdp endpoint on port %d never became ready: %v", port, lastErr)
	return ""
}
