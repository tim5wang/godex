package tools

import (
	"context"
	"fmt"
	"testing"

	"github.com/tim5wang/godex/internal/core/config"
)

// 收养机制的行为测试：不依赖真实浏览器，通过 enumerateTargets 注入 CDP 目标。
// 这层是「第三方驱动 + 内嵌小窗」的桥：它不成立，面板在第三方场景下必然全黑。

func newAdoptTestService(t *testing.T, cfg config.BrowserConfig, targets []adoptableTarget) (*BrowserService, *int) {
	t.Helper()
	service := NewBrowserService(cfg, t.TempDir())
	calls := 0
	service.enumerateTargets = func() ([]adoptableTarget, error) {
		calls++
		return targets, nil
	}
	return service, &calls
}

func sharedCfg() config.BrowserConfig {
	// cdp_listen 表示「本浏览器对外暴露，别人可以连」，正是第三方共用的场景。
	return config.BrowserConfig{Enabled: true, Headless: true, CDPListen: "127.0.0.1:9222"}
}

func TestAdoptExternalPagesRegistersForeignPages(t *testing.T) {
	service, _ := newAdoptTestService(t, sharedCfg(), []adoptableTarget{
		{TargetID: "target-a"},
		{TargetID: "target-b"},
	})

	pages := service.AdoptExternalPages(context.Background(), "sess-1")
	if len(pages) != 2 {
		t.Fatalf("expected 2 adopted pages, got %d (%+v)", len(pages), pages)
	}
	// 收养进来的页面必须归属到发起收养的会话，否则帧流的会话归属校验仍会拒绝。
	for _, page := range pages {
		if page.SessionID != "sess-1" {
			t.Fatalf("adopted page %s has session %q, want sess-1", page.PageID, page.SessionID)
		}
		if page.PageID == "" {
			t.Fatalf("adopted page is missing a page id: %+v", page)
		}
	}
	// 关键断言：收养后 ValidateFramePage 必须放行——这正是之前 403 的那一步。
	for _, page := range pages {
		if err := service.ValidateFramePage("sess-1", page.PageID); err != nil {
			t.Fatalf("expected frame stream to accept adopted page %s, got %v", page.PageID, err)
		}
	}
}

func TestAdoptExternalPagesIsIdempotent(t *testing.T) {
	service, _ := newAdoptTestService(t, sharedCfg(), []adoptableTarget{
		{TargetID: "target-a"},
	})

	first := service.AdoptExternalPages(context.Background(), "sess-1")
	second := service.AdoptExternalPages(context.Background(), "sess-1")
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("expected 1 page both times, got %d then %d", len(first), len(second))
	}
	// 同一个 CDP target 不能被重复登记（帧流会按 page_id 订阅，重复会导致画面错乱）。
	if first[0].PageID != second[0].PageID {
		t.Fatalf("adoption duplicated the page: %s then %s", first[0].PageID, second[0].PageID)
	}
}

func TestAdoptExternalPagesPicksUpNewlyOpenedPages(t *testing.T) {
	targets := []adoptableTarget{{TargetID: "target-a"}}
	service, _ := newAdoptTestService(t, sharedCfg(), targets)

	if pages := service.AdoptExternalPages(context.Background(), "sess-1"); len(pages) != 1 {
		t.Fatalf("expected 1 page initially, got %d", len(pages))
	}
	// 第三方 agent 继续跑，又开了一个页面：下一次 tick 必须补上。
	targets = append(targets, adoptableTarget{TargetID: "target-b"})
	service.enumerateTargets = func() ([]adoptableTarget, error) { return targets, nil }

	pages := service.AdoptExternalPages(context.Background(), "sess-1")
	if len(pages) != 2 {
		t.Fatalf("expected adoption to pick up the new page, got %d (%+v)", len(pages), pages)
	}
	// 已有页面不能被重新编号。
	if pages[0].PageID == pages[1].PageID {
		t.Fatalf("newly adopted page reused an existing id: %+v", pages)
	}
}

func TestAdoptExternalPagesSkipsPrivateBrowser(t *testing.T) {
	// 没有 cdp_url / cdp_listen：这是 godex 自己的私有浏览器，不该把
	// 不相干页面（用户自己的标签页等）拉进会话。
	cfg := config.BrowserConfig{Enabled: true, Headless: true}
	service, calls := newAdoptTestService(t, cfg, []adoptableTarget{{TargetID: "target-a"}})

	pages := service.AdoptExternalPages(context.Background(), "sess-1")
	if len(pages) != 0 {
		t.Fatalf("expected no adoption for a private browser, got %+v", pages)
	}
	// 连枚举都不该发生：没必要为私有浏览器付 CDP 往返开销。
	if *calls != 0 {
		t.Fatalf("expected enumeration to be skipped for a private browser, got %d calls", *calls)
	}
}

func TestAdoptExternalPagesSurvivesEnumerationFailure(t *testing.T) {
	service := NewBrowserService(sharedCfg(), t.TempDir())
	service.enumerateTargets = func() ([]adoptableTarget, error) {
		return nil, fmt.Errorf("cdp unreachable")
	}
	// 枚举失败不该让帧流请求崩掉：返回既有注册表内容即可。
	if pages := service.AdoptExternalPages(context.Background(), "sess-1"); len(pages) != 0 {
		t.Fatalf("expected empty page list on enumeration failure, got %+v", pages)
	}
}

func TestAdoptExternalPagesIgnoresBlankSessionAndTargets(t *testing.T) {
	service, _ := newAdoptTestService(t, sharedCfg(), []adoptableTarget{
		{TargetID: ""}, // 没有 target id 的目标无法去重，必须跳过
		{TargetID: "target-a"},
	})
	if pages := service.AdoptExternalPages(context.Background(), "   "); pages != nil {
		t.Fatalf("expected nil for a blank session, got %+v", pages)
	}
	pages := service.AdoptExternalPages(context.Background(), "sess-1")
	if len(pages) != 1 {
		t.Fatalf("expected only the identified target to be adopted, got %+v", pages)
	}
}

func TestMaybeAdoptBeforeFrameIsThrottled(t *testing.T) {
	service, calls := newAdoptTestService(t, sharedCfg(), []adoptableTarget{{TargetID: "target-a"}})

	service.maybeAdoptBeforeFrame("sess-1")
	firstCalls := *calls
	// 帧流按 1-2fps 推，若不节流会每帧都做一次 CDP 枚举，把浏览器拖垮。
	for i := 0; i < 5; i++ {
		service.maybeAdoptBeforeFrame("sess-1")
	}
	if *calls != firstCalls {
		t.Fatalf("expected adoption to be throttled within %s, calls went %d -> %d", adoptTickInterval, firstCalls, *calls)
	}
}
