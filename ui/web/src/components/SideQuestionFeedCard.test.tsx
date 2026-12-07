import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { SideQuestionFeedCard } from "./MessageFeedV2";
import type { FeedItem } from "../lib/types";

// The i18n tree is exercised by messagesParity.test.ts; here we only need to
// prove the card renders the resolved strings rather than raw keys.
vi.mock("../i18n", () => ({ useI18n: () => ({ t: (key: string, _vars?: unknown, fallback?: string) => fallback ?? key }) }));

const KEY_SET = ["chat.sideQuestionFeedTag", "chat.sideQuestionExpand", "chat.sideQuestionFeedFootnote"];

function sideQuestion(overrides: Partial<FeedItem> = {}): FeedItem {
  return {
    id: "side-question:q-1",
    sessionId: "session-a",
    kind: "side_question",
    title: "这个函数为什么重试三次？",
    body: "因为上游 503 会短暂抖动，三次退避后放弃。",
    status: "completed",
    timestamp: "2026-12-07T04:00:00Z",
    ...overrides,
  };
}

describe("SideQuestionFeedCard", () => {
  it("marks the entry as a side question instead of assistant prose", () => {
    const html = renderToStaticMarkup(<SideQuestionFeedCard item={sideQuestion()} />);
    expect(html).toContain('data-testid="feed-side-question"');
    expect(html).toContain("chat-feed-v2-side-question");
    // Explicit label + a footnote stating it is not remembered: a reader must be
    // able to tell this is not model output from this conversation.
    expect(html).toContain("侧问");
    expect(html).toContain("不写入历史");
    // Never the assistant chrome.
    expect(html).not.toContain("chat-feed-v2-bubble-assistant");
    for (const key of KEY_SET) {
      expect(html).not.toContain(key);
    }
  });

  it("shows a running side question as in progress", () => {
    const html = renderToStaticMarkup(<SideQuestionFeedCard item={sideQuestion({ body: "", status: "running" })} />);
    expect(html).toContain('data-status="running"');
    expect(html).toContain("正在侧问");
  });

  it("keeps a finished answer collapsed to a one-line preview until expanded", () => {
    // Completed entries start collapsed: renderToStaticMarkup cannot click, so a
    // collapsed card must still expose the question and a preview (no blank gap).
    const html = renderToStaticMarkup(<SideQuestionFeedCard item={sideQuestion()} />);
    expect(html).toContain("这个函数为什么重试三次？");
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain("因为上游 503 会短暂抖动");
  });

  it("renders the error of a failed side question", () => {
    const html = renderToStaticMarkup(<SideQuestionFeedCard item={sideQuestion({ body: "", status: "failed", error: "upstream 429" })} />);
    expect(html).toContain('data-status="failed"');
    expect(html).toContain("upstream 429");
  });
});
