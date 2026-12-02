import { describe, expect, it } from "vitest";
import { buildChatRoute, buildChatRouteForSession, locatorMatchesRoute, sessionOpenQueryKey } from "../src/lib/chatRoutes";
import type { ListedSession } from "../src/lib/types";

function session(locator: ListedSession["locator"]): ListedSession {
  return {
    session_id: "s-1",
    locator,
    created_at: "2026-08-02T00:00:00",
    updated_at: "2026-08-02T00:00:00",
    last_activity_at: "2026-08-02T00:00:00",
  };
}

describe("buildChatRoute", () => {
  it("keeps the original channel for cross-entry sessions (tui/acp/channel)", () => {
    expect(buildChatRoute({ channel: "tui", key: "default" })).toBe("/chat/tui/default");
    expect(buildChatRoute({ channel: "acp", key: "default" })).toBe("/chat/acp/default");
    expect(buildChatRoute({ channel: "telegram", key: "chat-42" })).toBe("/chat/telegram/chat-42");
  });

  it("appends user_id as a query param so channel sessions resolve to the same stable id", () => {
    expect(buildChatRoute({ channel: "telegram", key: "chat-42", user_id: "u-7" })).toBe(
      "/chat/telegram/chat-42?user_id=u-7",
    );
  });

  it("omits the user_id query param when empty", () => {
    expect(buildChatRoute({ channel: "web", key: "new-1", user_id: "  " })).toBe("/chat/web/new-1");
  });

  it("encodes channel, key and user_id segments", () => {
    expect(buildChatRoute({ channel: "web", key: "a/b c", user_id: "u?x" })).toBe(
      "/chat/web/a%2Fb%20c?user_id=u%3Fx",
    );
  });
});

describe("buildChatRouteForSession", () => {
  it("builds the route from the session locator verbatim", () => {
    const s = session({ channel: "acp", key: "default", user_id: "pi" });
    expect(buildChatRouteForSession(s)).toBe("/chat/acp/default?user_id=pi");
  });

  it("falls back to the web channel when the locator channel is missing", () => {
    const s = session({ channel: "", key: "new-1" });
    expect(buildChatRouteForSession(s)).toBe("/chat/web/new-1");
  });
});

// The open-query cache key is the contract between the hover prefetch and the actual click.
// Both must resolve the SAME session, or the prefetch warms one session while the click reads
// its answer as another. project_dir is part of the session IDENTITY (the backend hashes it),
// so a key without it lets two real sessions share one cache slot — which is how clicking a
// conversation outside the default directory used to open a brand-new "New chat" instead.
describe("sessionOpenQueryKey", () => {
  it("distinguishes two sessions that differ ONLY by project_dir", () => {
    // This exact pair exists in the session store: same channel and key, two directories.
    const base = { channel: "web", key: "k-1" };
    const inTools = sessionOpenQueryKey(null, { ...base, metadata: { project_dir: "/w/tools" } });
    const inGodex = sessionOpenQueryKey(null, { ...base, metadata: { project_dir: "/w/godex" } });
    expect(inTools).not.toEqual(inGodex);
  });

  it("treats a missing project_dir as its own identity, not as a wildcard", () => {
    const withDir = sessionOpenQueryKey(null, { channel: "web", key: "k-1", metadata: { project_dir: "/w/tools" } });
    const without = sessionOpenQueryKey(null, { channel: "web", key: "k-1" });
    // Dropping the directory resolves to a DIFFERENT session server-side (it falls back to
    // the service directory), so caching them as one entry would serve the wrong session.
    expect(withDir).not.toEqual(without);
  });

  it("normalizes a trailing slash so the key matches the id the backend hashes", () => {
    // The backend cleans the path before hashing; a cosmetic slash must not split the cache.
    const a = sessionOpenQueryKey(null, { channel: "web", key: "k-1", metadata: { project_dir: "/w/tools/" } });
    const b = sessionOpenQueryKey(null, { channel: "web", key: "k-1", metadata: { project_dir: "/w/tools" } });
    expect(a).toEqual(b);
  });

  it("defaults the channel and trims identity fields", () => {
    const key = sessionOpenQueryKey(null, { channel: "", key: "  k-1  ", user_id: "  " });
    expect(key).toContain("web");
    expect(key).toContain("k-1");
    // An empty/whitespace user_id must not create a separate cache slot.
    expect(key).toEqual(sessionOpenQueryKey(null, { channel: "web", key: "k-1" }));
  });

  it("a lossy locator copy cannot collide with the real one", () => {
    // The prefetch used to rebuild metadata under URL-style names (workspace_dir), which the
    // backend ignores — so the warmed session was a different one. Keying through this helper
    // makes that class of bug visible as a key mismatch instead of a silent wrong session.
    const real = sessionOpenQueryKey(null, { channel: "web", key: "k-1", metadata: { project_dir: "/w/tools" } });
    const lossy = sessionOpenQueryKey(null, { channel: "web", key: "k-1", metadata: { workspace_dir: "/w/tools" } });
    expect(real).not.toEqual(lossy);
  });
});

describe("locatorMatchesRoute", () => {
  it("matches the session built by buildChatRouteForSession", () => {
    const s = session({ channel: "acp", key: "default", user_id: "pi" });
    const route = buildChatRouteForSession(s);
    // route = /chat/acp/default?user_id=pi
    expect(locatorMatchesRoute(s.locator, "acp", "default", "pi")).toBe(true);
    expect(route.startsWith("/chat/acp/default")).toBe(true);
  });

  it("rejects a different channel so a web route never hijacks a tui session", () => {
    const s = session({ channel: "tui", key: "default" });
    expect(locatorMatchesRoute(s.locator, "web", "default", null)).toBe(false);
  });
});
