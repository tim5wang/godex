import { test, expect, type Page, type Route } from "@playwright/test";
import { mockBackend } from "./fixtures";
import type { WorkEmployeeRun, WorkEmployeeView } from "../src/lib/apiWorkContext";

// The Work Desktop is a production page backed by /v1/work-contexts. These tests drive a
// stateful in-memory mock of the documented contract so the UI's real request flow is
// exercised (create/patch/checkpoint/resources/relations/sessions/facts/delegations) —
// not a client-side demo store. The store starts EMPTY by default: a fresh install must
// show the empty state, and every list below is produced by the API, never seeded by the
// page itself. Seeds exist only as test fixtures for tests that need an existing stream.

type Ctx = {
  id: string; title: string; background: string; goal: string; status: string; version: number;
  checkpoint: { summary: string; completed: string[]; in_progress: string[]; next_actions: string[]; blockers: string[]; open_questions: string[]; evidence_refs: string[]; revision: number; created_at: string };
  created_at: string; updated_at: string;
};
type Res = { id: string; title: string; kind: string; locator: string; node_id: string; purpose: string; context_ids: string[]; created_at: string };
type Rel = { id: string; from_id: string; to_id: string; kind: string; condition: string; created_at: string };
type Fact = { id: string; context_id: string; title: string; content: string; kind: string; status: string; scope: string; subject: string; predicate: string; source: string; source_excerpt: string; source_revision: string; observed_at: string; verified_at: string; provenance: string; supersedes_id: string; version: number; created_at: string; memory_candidate_id: string };
type Link = { id: string; session_id: string; topic: string; role?: "lead" | "member" | "worker"; created_at: string };
type Card = {
  id: string; project_id: string; title: string; status: string; urgency: string; version: number;
  checklist: { text: string; done: boolean; evidence?: string }[]; created_at: string;
  // Acceptance-package inputs the real card already carries: gate-3 reported paths,
  // gate-1 declared paths, the run's own outcome summary, its still-open points, and
  // the gate-4 conflict report.
  observed_paths?: string[]; touched_paths?: string[];
  research?: { open_questions?: string[] };
  merge_report?: { conflicts: { path: string; other_card?: string; other_title?: string }[] };
  // Executions carry the session/status link the blueprint needs to attribute a worker to
  // the module whose card it is running.
  executions?: { summary?: string; session_id?: string; status?: string; host?: { session_id?: string } }[];
};
type Event = { id: string; context_id: string; kind: string; title: string; source: string; created_at: string };
type Delegation = { id: string; request_id: string; card_id: string; project_id: string; title: string; pack: string; state: string; created_at: string };
type Todo = { id: string; context_id: string; text: string; status: string; owner: string; due_at: string; source: string; position: number; version: number; created_at: string; updated_at: string };
type Queued = { id: string; mode: string; status: string; source: string; sender: string; summary: string; created_at: string; updated_at: string };
type Mark = { status: string; note?: string; updated_at: string };
// The blueprint document: boxes, the flows between them, and the state overlay.
type ArchDoc = {
  nodes: { id: string; name: string; kind: string; parent_id: string; paths: string[]; note: string }[];
  edges?: { from: string; to: string; label?: string }[];
  revision: number; updated_at: string;
  progress?: { nodes?: Record<string, Mark>; edges?: Record<string, Mark> };
};
// The owning stream travels alongside the API shape so the mock can scope a delegation to
// one context, mirroring the real store's context_id column.
type StoredDelegation = Delegation & { ctx: string };
const delegationCtx = (delegation: Delegation) => (delegation as StoredDelegation).ctx ?? "";

type Store = {
  contexts: Ctx[]; resources: Res[]; relations: Rel[]; facts: Fact[]; sessions: Record<string, Link[]>;
  delegations: StoredDelegation[]; cards: Record<string, Card>; events: Record<string, Event[]>;
  todos: Todo[]; seen: Record<string, string>;
  // Sessions the server reports as executing right now. The rail's "conversation running"
  // state is read from the SESSION list, not guessed from a timestamp — the server owns
  // that fact — so the mock has to be able to state it.
  runningSessions: string[];
  queuedTurns: Queued[];
  // The conversation's own message list. Store-driven (rather than the shared constant) so a
  // test can hand the feed an exact sequence — the turn-collapse bug only shows up in a
  // specific shape (report → ledger calls → wrap-up line), which cannot be expressed by
  // tweaking the generic 40-message fixture.
  chatMessages: Array<{ id: string; role: string; content: unknown[]; created_at: string }>;
  // Models a freshly restarted server: a persisted session is NOT resident, so session
  // reads answer 404 until something opens it (POST /sessions hydrates it). Defaults to
  // false so only the restart-scenario test is affected.
  coldStart: boolean;
  resident: string[];
  // Models aging explicitly rather than by timestamp: the store's NOW is in the past, so
  // deriving staleness from the clock would age the seeded data and silently change
  // every unread assertion. Empty by default, exactly like the server's "nothing aged".
  aged: string[]; nudgesToday: number;
  // Owners' recorded verdicts on inbox rows, keyed by the group-scoped item_key
  // ("{kind}:{context_id}") exactly like the server. Modelling the key here rather
  // than an index matters: the UI must act on the row it renders.
  attentionActions: Record<string, { context_id: string; kind: string; verb: string; until_at: string; reason: string; actor_id: string; created_at: string; updated_at: string }>;
  eventDetails?: Record<string, Record<string, unknown>>;
  checkpointHistory: Record<string, unknown[]>;
  // The DECLARED architecture, per stream. Absent means the stream has never declared one,
  // which the blueprint must render as "no blueprint yet" rather than as a guessed map.
  architectures: Record<string, ArchDoc>;
  writes: string[];
  failNextPatch: boolean;
};

const NOW = "2026-10-30T09:00:00Z";

// A feed long enough to overflow the dock. The dock's scrolling was never covered
// before because the snapshot mock always returned no messages, so "can you scroll
// the conversation" could not fail.
const CHAT_MESSAGES = Array.from({ length: 40 }, (_, index) => ({
  id: `m-${index + 1}`,
  role: index % 2 === 0 ? "user" : "assistant",
  // Message 2 is the one turn that WROTE a file, so the turn-tail "Changed files"
  // card has something to build itself from (it is derived from write_file /
  // edit_file tool segments, not from a separate API). Left on a single message so
  // the change is incidental to every other assertion about the feed.
  content: index === 1
    ? [
        { type: "text", text: "消息 2" },
        { type: "tool_use", id: "tu-1", name: "write_file", input: { path: "src/features/chat/Foo.tsx" } },
        { type: "tool_result", tool_use_id: "tu-1", content: "ok" },
      ]
    : [{ type: "text", text: `消息 ${index + 1}` }],
  created_at: NOW,
}));

function emptyContext(id: string, title: string, goal: string): Ctx {
  return {
    id, title, background: `${title} background`, goal, status: "active", version: 1,
    checkpoint: { summary: "", completed: [], in_progress: [], next_actions: [], blockers: [], open_questions: [], evidence_refs: [], revision: 1, created_at: NOW },
    created_at: NOW, updated_at: NOW,
  };
}

function baseContext(overrides: Partial<Ctx> & { id: string; title: string }): Ctx {
  return { ...emptyContext(overrides.id, overrides.title, overrides.goal ?? "goal"), ...overrides } as Ctx;
}

function newStore(seed: Partial<Store> = {}): Store {
  return { contexts: [], resources: [], relations: [], facts: [], sessions: {}, delegations: [], cards: {}, events: {}, todos: [], seen: {}, runningSessions: [], queuedTurns: [], chatMessages: CHAT_MESSAGES, coldStart: false, resident: [], aged: [], nudgesToday: 0, attentionActions: {}, checkpointHistory: {}, architectures: {}, writes: [], failNextPatch: false, ...seed };
}

function checkpoint(body: Record<string, unknown>, revision: number) {
  return {
    summary: String(body.summary ?? ""),
    completed: (body.completed as string[]) ?? [],
    in_progress: (body.in_progress as string[]) ?? [],
    next_actions: (body.next_actions as string[]) ?? [],
    blockers: (body.blockers as string[]) ?? [],
    open_questions: (body.open_questions as string[]) ?? [],
    evidence_refs: (body.evidence_refs as string[]) ?? [],
    revision, created_at: NOW,
  };
}

// entryKeyOf mirrors the server's per-entry action key ("{kind}:{context_id}:{entity_id}").
// It returns undefined when the item carries no entity id, which is exactly the free-text
// case that must have no per-entry verbs.
function entryKeyOf(item: Record<string, unknown>): string | undefined {
  const entityId = item.entity_id as string | undefined;
  if (!entityId) return undefined;
  return `${item.kind as string}:${item.context_id as string}:${entityId}`;
}

// keepingGroupClaim reports whether a group-level claim should stay on the surviving row.
function keepingGroupClaim(action: { verb: string; until_at: string } | undefined): boolean {
  return action?.verb === "claim";
}

// handleWorkContext implements the documented API over the in-memory store. Anything it
// does not own falls back to the shared mockBackend handler.
function handleWorkContext(store: Store) {
  return async (route: Route): Promise<void> => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace(/^\/api/, "");
    const method = request.method();
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
    const body = (): Record<string, unknown> => (request.postDataJSON() as Record<string, unknown>) ?? {};
    const detail = (context: Ctx) => ({
      context,
      resources: store.resources.filter((resource) => resource.context_ids.includes(context.id)),
      sessions: store.sessions[context.id] ?? [],
      // Live card read: the delegation carries its current card, and a missing card is
      // flagged instead of being shown as progress.
      delegations: store.delegations
        .filter((delegation) => delegationCtx(delegation) === context.id)
        .map((delegation) => ({ ...delegation, card: store.cards[delegation.card_id] ?? null, source_missing: !store.cards[delegation.card_id] })),
      facts: store.facts.filter((fact) => fact.context_id === context.id),
      relations: store.relations.filter((relation) => relation.from_id === context.id || relation.to_id === context.id),
      events: store.events[context.id] ?? [],
      todos: store.todos.filter((todo) => todo.context_id === context.id),
      // Rides on the detail, exactly like the server does it, so the overview's first card
      // does not paint empty and then jump once the tree arrives.
      architecture: store.architectures[context.id] ?? { nodes: [], revision: 0, updated_at: "" },
    });

    if (method !== "GET") store.writes.push(`${method} ${path}`);

    // Sessions list is used to resolve a stored session_id into a FULL locator before
    // navigating (a partial locator would re-hash into a different session), and by the
    // link-existing picker. wc-session-9 is deliberately NOT linked to ctx-1 so the
    // picker has something to offer.
    if (path === "/sessions" && method === "GET") {
      return json([
        { session_id: "wc-session-1", locator: { channel: "web", key: "wc-topic-1", metadata: { project_dir: "/srv/app" } }, title: "Topic", created_at: NOW, updated_at: NOW, last_activity_at: NOW, ...(store.runningSessions.includes("wc-session-1") ? { running: true } : {}) },
        { session_id: "wc-session-9", locator: { channel: "web", key: "wc-topic-9", metadata: { project_dir: "/srv/app" } }, title: "历史排查对话", created_at: NOW, updated_at: NOW, last_activity_at: NOW, ...(store.runningSessions.includes("wc-session-9") ? { running: true } : {}) },
      ]);
    }
    // Opening a session. The real server derives the session id FROM the locator, so
    // reopening an existing conversation returns its own id (not a new one) — that is
    // what lets a stored session_id be resolved back into a full locator and opened.
    if (path === "/sessions" && method === "POST") {
      const locator = (body().locator ?? {}) as { channel?: string; key?: string; metadata?: Record<string, string> };
      const key = String(locator.key ?? "");
      const sessionId = key === "wc-topic-1" ? "wc-session-1" : key === "wc-topic-9" ? "wc-session-9" : key;
      if (!store.resident.includes(sessionId)) store.resident.push(sessionId);
      return json({ session_id: sessionId, locator: { channel: locator.channel ?? "web", key, ...(locator.metadata ? { metadata: locator.metadata } : {}) } });
    }
    // The embedded chat dock reads the linked session directly (snapshot plus the
    // three sources behind the status line), so the status line is asserted for
    // real rather than stubbed away.
    if (path === "/models" && method === "GET") {
      return json({
        default_profile_id: "p1", session_profile_id: "p1",
        profiles: [{ id: "p1", name: "Default", provider: "openai", model: "gpt-5.5", base_url: "", max_tokens: 0, timeout_seconds: 0, supports_streaming: true, supports_vision: false }],
      });
    }
    // The dock's snapshot. Served with a long feed so the scroll path is real.
    const snapMatch = path.match(/^\/sessions\/([^/]+)$/);
    if (snapMatch && method === "GET") {
      const id = decodeURIComponent(snapMatch[1]!);
      // A cold (restarted) server answers session reads with 404 until the session has
      // been opened. Reproducing this is the whole point of coldStart: the bug was a
      // read-before-open that only worked once something else had hydrated the session.
      if (store.coldStart && !store.resident.includes(id)) {
        return json({ error: "session not found" }, 404);
      }
      // queued_turns is served from the store (the server owns the queue), so the
      // dock's queue strip is exercised through the real snapshot field rather than
      // a stubbed-away list.
      return json({ session_id: id, locator: { channel: "web", key: id }, messages: store.chatMessages, display_messages: store.chatMessages, running: false, queued_turns: store.queuedTurns, updated_at: NOW });
    }
    // "Edit" (cancel + return the text) and "steer" on a queued turn.
    const queuedAction = path.match(/^\/sessions\/([^/]+)\/queued\/([^/]+)\/(cancel|steer)$/);
    if (queuedAction && method === "POST") {
      const queueId = decodeURIComponent(queuedAction[2]!);
      const action = queuedAction[3]!;
      const queued = store.queuedTurns.find((item) => item.id === queueId);
      store.queuedTurns = store.queuedTurns.filter((item) => item.id !== queueId);
      return json({ session_id: decodeURIComponent(queuedAction[1]!), turn_id: queueId, status: action === "cancel" ? "cancelled" : "steered", updated_at: NOW, text: action === "cancel" ? queued?.summary : undefined });
    }
    const sesSub = path.match(/^\/sessions\/([^/]+)(\/.*)?$/);
    if (sesSub && method === "GET" && sesSub[2]) {
      const sub = sesSub[2];
      if (sub === "/context-inspector") {
        return json({
          context: {
            message_count: 2, token_estimate: 1200, total_token_estimate: 1200, compress_threshold: 10000, suggest_compact: false,
            token_breakdown: { system: 400, history: 800, total: 1200 },
            prefix_cache: { stable_system_tokens: 400, stable_tool_schema_tokens: 0, stable_memory_index_tokens: 0, dynamic_runtime_tokens: 0, dynamic_section_tokens: {} },
          },
          transcript_ref_count: 0, memory_preview: {},
        });
      }
      if (sub === "/context-usage") {
        return json({
          cache_usage: { calls: 1, input_tokens: 1000, cache_read_tokens: 0, cache_write_tokens: 0, hit_rate_percent: 0 },
          cumulative_tokens: 1200, cumulative_input_tokens: 1000, cumulative_output_tokens: 200,
        });
      }
      if (sub === "/timeline") return json([]);
      if (sub === "/timeline/page") return json({ items: [], has_more: false, total: 0 });
      // The desktop now renders INSIDE the chat page, so the full chat page's own
      // session collection endpoints run here too (compactions, subagents, long
      // tasks, active skills). They are not what these tests are about, but they
      // must answer with the COLLECTION shape: the shared fallback returns `{}`,
      // and the chat page calls `.map` on it, which crashes the whole page.
      return json([]);
    }
    if (path === "/agent-templates" && method === "GET") {
      return json([{ id: "tpl-1", name: "Reviewer" }]);
    }
    if (path === "/v1/taskboard/projects" && method === "GET") {
      return json({ projects: [{ id: "prod-1", name: "Platform", work_dirs: ["/srv/app"] }] });
    }

    if (path === "/v1/work-context-resources" && method === "GET") return json(store.resources);
    // Every stream's linked conversations in one call: the links, the newest turn event
    // per stream (so a rail card can say WHAT moved) and the seen watermark (so it can
    // tell a NEW finish from one already read). Mirrors the server projection; without
    // it the rail's status has no data and the whole desktop view 404s.
    if (path === "/v1/work-context-sessions" && method === "GET") {
      const lastTurn: Record<string, unknown> = {};
      const seen: Record<string, string> = {};
      for (const context of store.contexts) {
        seen[context.id] = store.seen[context.id] ?? "";
        // Newest first: the first turn event seen for a stream wins, exactly as the
        // server's ORDER BY ... DESC with first-row-kept does.
        const turns = (store.events[context.id] ?? [])
          .filter((event) => event.kind === "session_turn")
          .sort((left, right) => String(right.created_at).localeCompare(String(left.created_at)));
        if (turns.length) lastTurn[context.id] = turns[0];
      }
      return json({ sessions: store.sessions, last_turn: lastTurn, seen });
    }
    // Cross-stream attention inbox: decisions (cards awaiting acceptance) plus
    // overdue/soon plan items, each pointing at the tab that resolves it.
    if (path === "/v1/work-attention" && method === "GET") {
      // Mirrors the server projection closely enough for the UI contract: the signals
      // it collects (cards awaiting acceptance, candidate facts, blocked and due plan
      // items, the stream's own blockers/open questions), the same-kind grouping, and
      // the dependency leverage count.
      const raw: Record<string, unknown>[] = [];
      const titleOf = (id: string) => store.contexts.find((item) => item.id === id)?.title ?? "";
      for (const delegation of store.delegations) {
        const ctx = delegationCtx(delegation);
        const card = store.cards[delegation.card_id];
        if (!card) {
          raw.push({ kind: "delegation_missing", priority: "normal", context_id: ctx, context_title: titleOf(ctx), title: delegation.title, detail: "委派卡已丢失", tab: "delegations", entity_id: delegation.card_id });
          continue;
        }
        if (card.status !== "in_review") continue;
        raw.push({ kind: "delegation_review", priority: "high", context_id: ctx, context_title: titleOf(ctx), title: card.title, detail: "等待验收", tab: "tasks", entity_id: card.id });
      }
      for (const fact of store.facts) {
        if (fact.status !== "candidate") continue;
        raw.push({ kind: "fact_review", priority: "normal", context_id: fact.context_id, context_title: titleOf(fact.context_id), title: fact.title, detail: "待审核事实", tab: "knowledge", entity_id: fact.id });
      }
      for (const todo of store.todos) {
        if (todo.status === "blocked") {
          raw.push({ kind: "todo_blocked", priority: "normal", context_id: todo.context_id, context_title: titleOf(todo.context_id), title: todo.text, detail: "计划项受阻", due_at: todo.due_at, tab: "plan", entity_id: todo.id });
          continue;
        }
        if (!todo.due_at || todo.status === "done") continue;
        const due = Date.parse(todo.due_at);
        if (Number.isNaN(due) || due > Date.now() + 24 * 3600 * 1000) continue;
        raw.push({
          kind: due <= Date.now() ? "todo_overdue" : "todo_soon",
          priority: due <= Date.now() ? "normal" : "low", context_id: todo.context_id,
          context_title: titleOf(todo.context_id),
          title: todo.text, detail: due <= Date.now() ? "已过期" : "即将到期", due_at: todo.due_at, tab: "plan", entity_id: todo.id,
        });
      }
      for (const ctx of store.contexts) {
        const groups: [string, string, string][] = [
          ["checkpoint_blocker", "normal", "检查点阻塞"],
          ["checkpoint_question", "low", "待确认问题"],
        ];
        for (const [kind, priority, detail] of groups) {
          const entries = kind === "checkpoint_blocker" ? ctx.checkpoint.blockers : ctx.checkpoint.open_questions;
          for (const entry of entries) {
            // Deliberately NO entity_id: these are free text in the checkpoint, so they have
            // no per-entry identity and can only be ruled on as a group. The mock mirrors
            // that limit so a UI that wrongly offers per-entry verbs here would fail.
            raw.push({ kind, priority, context_id: ctx.id, context_title: ctx.title, title: entry, detail, tab: "overview" });
          }
        }
      }
      // Same-kind grouping: the row count must match the number the user reads.
      const items: Record<string, unknown>[] = [];
      const groupAt = new Map<string, number>();
      for (const item of raw) {
        const key = `${item.kind as string}:${item.context_id as string}`;
        const at = groupAt.get(key);
        if (at === undefined) {
          groupAt.set(key, items.length);
          items.push({ ...item });
          continue;
        }
        const merged = items[at]!;
        if (merged.count === undefined) {
          // The first entry is only now known to be part of a group, so backfill it:
          // the collapsed row must stand for every entry, not all-but-the-first.
          merged.count = 1;
          merged.entries = [{ key: entryKeyOf(merged), title: merged.title, detail: merged.detail, due_at: merged.due_at }];
        }
        merged.count = (merged.count as number) + 1;
        const also = (merged.also as string[]) ?? [];
        if (also.length < 4) merged.also = [...also, item.title as string];
        const entries = (merged.entries as Record<string, unknown>[]) ?? [];
        if (entries.length < 20) entries.push({ key: entryKeyOf(item), title: item.title, detail: item.detail, due_at: item.due_at });
        merged.entries = entries;
      }
      // Leverage: how many other streams declare depends_on onto each stream.
      const leverage: Record<string, number> = {};
      for (const relation of store.relations) {
        if (relation.kind !== "depends_on") continue;
        leverage[relation.to_id] = (leverage[relation.to_id] ?? 0) + 1;
      }
      for (const item of items) {
        const count = leverage[item.context_id as string];
        if (count) item.blocked_count = count;
      }
      const unread: Record<string, number> = {};
      for (const context of store.contexts) {
        const seen = store.seen[context.id] ?? "";
        unread[context.id] = (store.events[context.id] ?? []).filter((event) => event.created_at > seen).length;
      }
      // Aging is a DEMOTION, not a deletion: an aged stream keeps its count, and only
      // streams that actually have unread work can be aged.
      const aged: Record<string, boolean> = {};
      for (const id of store.aged) if (unread[id]) aged[id] = true;
      let unreadTotal = 0;
      for (const id of Object.keys(unread)) unreadTotal += unread[id] ?? 0;
      const metrics = {
        nudges_today: store.nudgesToday,
        owner_cap: 12,
        per_stream_cap: 4,
        unread_total: unreadTotal,
        aged_streams: Object.keys(aged).length,
        actions_today: Object.keys(store.attentionActions).length,
        // Today's finished plan items — the yield numerator. Derived from the store's
        // done items so a test can move it by finishing something, exactly like the server.
        completed_today: store.todos.filter((todo) => todo.status === "done").length,
      };
      // Apply the owner's recorded verbs. The clock comparison uses this mock's own NOW
      // (not the real date), so a snooze created here stays inside its window.
      const active: Record<string, unknown>[] = [];
      const deferred: Record<string, unknown>[] = [];
      for (const item of items) {
        const key = `${item.kind as string}:${item.context_id as string}`;
        item.item_key = key;
        const groupAction = store.attentionActions[key];
        const entries = (item.entries as Record<string, unknown>[]) ?? [];

        // A single-entry row: the group verdict is the only verdict there is.
        if (!entries.length) {
          if (!groupAction || (groupAction.verb === "snooze" && !(groupAction.until_at > NOW))) {
            active.push(item);
            continue;
          }
          if (groupAction.verb === "claim") {
            item.action = groupAction;
            active.push(item);
            continue;
          }
          deferred.push({ item, action: groupAction });
          continue;
        }

        // A grouped row: partition entries by whether each one is deferred, honouring
        // the entry verdict over the group verdict (the more specific statement wins).
        const remaining: Record<string, unknown>[] = [];
        for (const entry of entries) {
          const entryAction = entry.key ? store.attentionActions[entry.key as string] : undefined;
          const verdict = entryAction ?? groupAction;
          const applies = verdict && !(verdict.verb === "snooze" && !(verdict.until_at > NOW));
          if (!applies || verdict.verb === "claim") {
            remaining.push({ ...entry, action: applies ? verdict : undefined });
            continue;
          }
          deferred.push({
            item: {
              kind: item.kind, priority: item.priority, context_id: item.context_id,
              context_title: item.context_title, title: entry.title, detail: entry.detail,
              due_at: entry.due_at, tab: item.tab, item_key: entry.key,
            },
            action: verdict,
          });
        }
        if (!remaining.length) continue;
        const keeper = { ...item, entries: remaining.length > 1 ? remaining : undefined };
        keeper.title = remaining[0]!.title;
        keeper.detail = remaining[0]!.detail;
        keeper.due_at = remaining[0]!.due_at;
        keeper.count = remaining.length > 1 ? remaining.length : undefined;
        keeper.also = remaining.length > 1 ? remaining.slice(1, 5).map((entry) => entry.title) : undefined;
        if (keepingGroupClaim(groupAction)) keeper.action = groupAction;
        if (remaining.length === 1 && remaining[0]!.action) keeper.action = remaining[0]!.action;
        active.push(keeper);
      }
      return json({ items: active, unread, aged, deferred, counts: {}, metrics, generated_at: NOW });
    }
    if (path === "/v1/work-contexts" && method === "GET") return json(store.contexts);
    if (path === "/v1/work-contexts" && method === "POST") {
      const input = body();
      const created = emptyContext(`ctx-${store.contexts.length + 1}`, String(input.title ?? ""), String(input.goal ?? ""));
      created.background = String(input.background ?? "");
      store.contexts.push(created);
      store.events[created.id] = [];
      return json(created, 201);
    }

    const ctxMatch = path.match(/^\/v1\/work-contexts\/([^/]+)(\/.*)?$/);
    const ctx = ctxMatch ? store.contexts.find((item) => item.id === decodeURIComponent(ctxMatch[1]!)) : undefined;
    if (ctxMatch && !ctx) return json({ error: "work context: not found" }, 404);

    if (ctx && ctxMatch) {
      const sub = ctxMatch[2] ?? "";
      if (["/memory/issues", "/memory/verifications", "/memory/extractions"].includes(sub) && method === "GET") return json([]);
      if (!sub && method === "GET") return json(detail(ctx));
      // Model the version check and reload the saved document after an edit.
      if (sub === "/architecture") {
        if (method === "GET") return json(store.architectures[ctx.id] ?? { nodes: [], revision: 0, updated_at: "" });
        if (method === "PUT") {
          const input = body();
          const previous = store.architectures[ctx.id];
          if (input.if_revision !== (previous?.revision ?? 0)) {
            return json({ error: "architecture revision conflict" }, 409);
          }
          store.architectures[ctx.id] = {
            nodes: (input.nodes as ArchDoc["nodes"]) ?? [],
            edges: (input.edges as ArchDoc["edges"]) ?? [],
            revision: (previous?.revision ?? 0) + 1,
            updated_at: NOW,
            // The overlay is stored beside the document and survives a structural save.
            progress: previous?.progress,
          };
          store.events[ctx.id] = [{ id: `e-${Date.now()}`, context_id: ctx.id, kind: "architecture_saved", title: "架构更新", source: "desktop", created_at: NOW }, ...(store.events[ctx.id] ?? [])];
          return json(store.architectures[ctx.id]);
        }
      }
      // State marks: merged onto the overlay, and — like the server — no revision bump.
      if (sub === "/architecture/progress" && method === "PUT") {
        const doc = store.architectures[ctx.id];
        if (!doc?.nodes.length) return json({ error: "work context: invalid input: no published blueprint" }, 400);
        const progress = { nodes: { ...(doc.progress?.nodes ?? {}) }, edges: { ...(doc.progress?.edges ?? {}) } };
        for (const update of (body().updates as { node?: string; from?: string; to?: string; status: string; note?: string }[]) ?? []) {
          const target = update.node ? progress.nodes : progress.edges;
          const key = update.node ?? `${update.from}->${update.to}`;
          if (update.status) target[key] = { status: update.status, note: update.note ?? "", updated_at: NOW };
          else delete target[key];
        }
        doc.progress = progress;
        store.writes.push(`PUT /v1/work-contexts/${ctx.id}/architecture/progress`);
        return json(doc);
      }
      if (!sub && method === "PATCH") {
        const input = body();
        if (store.failNextPatch) { store.failNextPatch = false; return json({ error: "work context: version conflict; reload before saving" }, 409); }
        if (Number(input.if_version) !== ctx.version) return json({ error: "work context: version conflict; reload before saving" }, 409);
        if (typeof input.title === "string") ctx.title = input.title;
        if (typeof input.background === "string") ctx.background = input.background;
        if (typeof input.goal === "string") ctx.goal = input.goal;
        if (typeof input.status === "string") ctx.status = input.status;
        ctx.version += 1;
        store.events[ctx.id] = [{ id: `e-${Date.now()}`, context_id: ctx.id, kind: "status", title: `status → ${ctx.status}`, source: "desktop", created_at: NOW }, ...(store.events[ctx.id] ?? [])];
        return json(ctx);
      }
      const eventMatch = sub.match(/^\/events\/([^/]+)$/);
      if (eventMatch && method === "GET") {
        const event = (store.events[ctx.id] ?? []).find((item) => item.id === decodeURIComponent(eventMatch[1]!));
        return event ? json({ ...event, ...(store.eventDetails?.[event.id] ?? {}) }) : json({ error: "not found" }, 404);
      }
      if (sub === "/checkpoints" && method === "GET") return json(store.checkpointHistory[ctx.id] ?? []);
      if (sub === "/checkpoints" && method === "POST") {
        const input = body();
        if (Number(input.if_version) !== ctx.version) return json({ error: "work context: version conflict; reload before saving" }, 409);
        const next = checkpoint((input.checkpoint as Record<string, unknown>) ?? {}, ctx.checkpoint.revision + 1);
        ctx.checkpoint = next;
        ctx.version += 1;
        ctx.updated_at = NOW;
        (store.checkpointHistory[ctx.id] ??= []).push(next);
        store.events[ctx.id] = [{ id: `e-${Date.now()}`, context_id: ctx.id, kind: "checkpoint", title: `checkpoint r${next.revision}`, source: "desktop", created_at: NOW }, ...(store.events[ctx.id] ?? [])];
        return json(ctx);
      }
      if (sub === "/brief" && method === "GET") {
        return json({ context: ctx, events: store.events[ctx.id] ?? [], facts: store.facts.filter((fact) => fact.context_id === ctx.id), delegations: store.delegations, production_verified: false });
      }
      // Plan items: first-class rows edited in place, plus the focus view (plan +
      // what changed since the stream was last seen) and the explicit mark-seen.
      if (sub === "/todos" && method === "GET") return json(store.todos.filter((todo) => todo.context_id === ctx.id));
      if (sub === "/todos" && method === "POST") {
        const input = body();
        const todo: Todo = { id: `todo-${store.todos.length + 1}`, context_id: ctx.id, text: String(input.text ?? ""), status: String(input.status ?? "todo"), owner: String(input.owner ?? ""), due_at: String(input.due_at ?? ""), source: "desktop", position: store.todos.length + 1, version: 1, created_at: NOW, updated_at: NOW };
        store.todos.push(todo);
        store.events[ctx.id] = [{ id: `e-${Date.now()}`, context_id: ctx.id, kind: "todo_created", title: `新增计划：${todo.text}`, source: "desktop", created_at: NOW }, ...(store.events[ctx.id] ?? [])];
        return json(todo, 201);
      }
      const todoMatch = sub.match(/^\/todos\/([^/]+)$/);
      if (todoMatch && method === "PATCH") {
        const todo = store.todos.find((item) => item.id === decodeURIComponent(todoMatch[1]!));
        if (!todo) return json({ error: "work context: not found" }, 404);
        const input = body();
        if (Number(input.if_version) !== todo.version) return json({ error: "work context: version conflict; reload before saving" }, 409);
        if (typeof input.text === "string") todo.text = input.text;
        if (typeof input.status === "string") todo.status = input.status;
        if (typeof input.owner === "string") todo.owner = input.owner;
        if (typeof input.due_at === "string") todo.due_at = input.due_at;
        todo.version += 1;
        todo.updated_at = NOW;
        store.events[ctx.id] = [{ id: `e-${Date.now()}`, context_id: ctx.id, kind: "todo_updated", title: `更新计划：${todo.text}`, source: "desktop", created_at: NOW }, ...(store.events[ctx.id] ?? [])];
        return json(todo);
      }
      if (todoMatch && method === "DELETE") {
        store.todos = store.todos.filter((item) => item.id !== decodeURIComponent(todoMatch[1]!));
        return json({ deleted: true });
      }
      if (sub === "/focus" && method === "GET") {
        return json({ last_seen_at: store.seen[ctx.id] ?? "", changes: store.events[ctx.id] ?? [], todos: store.todos.filter((todo) => todo.context_id === ctx.id) });
      }
      if (sub === "/seen" && method === "POST") {
        const previous = store.seen[ctx.id] ?? "";
        store.seen[ctx.id] = NOW;
        return json({ previous_last_seen_at: previous });
      }
      // Attention verbs. The mock mirrors the server's two contract points that the UI
      // depends on: the verb is stored against the group-scoped item_key, and applying
      // it does NOT touch the stream's events or seen watermark (ruling on a row is
      // neither reading the stream nor editing the work).
      if (sub === "/attention-actions" && method === "POST") {
        const input = body();
        const itemKey = String(input.item_key ?? "");
        const verb = String(input.verb ?? "");
        if (!itemKey || !["claim", "snooze", "dismiss"].includes(verb)) {
          return json({ error: "work context: invalid input: unsupported verb" }, 400);
        }
        if (verb === "dismiss" && !String(input.reason ?? "").trim()) {
          return json({ error: "work context: invalid input: reason is required" }, 400);
        }
        const untilAt = verb === "snooze"
          ? String(input.until_at ?? "") || new Date(Date.parse(NOW) + 3 * 24 * 3600 * 1000).toISOString()
          : "";
        const action = {
          context_id: ctx.id, kind: itemKey.split(":")[0]!, verb, until_at: untilAt,
          reason: String(input.reason ?? ""), actor_id: String(input.actor_id ?? "local-operator"),
          created_at: NOW, updated_at: NOW,
        };
        store.attentionActions[itemKey] = action;
        store.writes.push(`POST /v1/work-contexts/${ctx.id}/attention-actions`);
        return json({ item_key: itemKey, ...action }, 201);
      }
      const actionMatch = sub.match(/^\/attention-actions\/(.+)$/);
      if (actionMatch && method === "DELETE") {
        // Idempotent, like the server: undoing what is not recorded is not an error.
        delete store.attentionActions[decodeURIComponent(actionMatch[1]!)];
        store.writes.push(`DELETE /v1/work-contexts/${ctx.id}/attention-actions`);
        return json({ ok: true });
      }
      if (sub === "/resources" && method === "POST") {
        const input = body();
        const existing = store.resources.find((item) => item.locator === input.locator && item.title === input.title);
        if (existing) { if (!existing.context_ids.includes(ctx.id)) existing.context_ids.push(ctx.id); return json(existing, 201); }
        const resource: Res = { id: `res-${store.resources.length + 1}`, title: String(input.title ?? ""), kind: String(input.kind ?? ""), locator: String(input.locator ?? ""), node_id: String(input.node_id ?? ""), purpose: String(input.purpose ?? ""), context_ids: [ctx.id], created_at: NOW };
        store.resources.push(resource);
        return json(resource, 201);
      }
      const resMatch = sub.match(/^\/resources\/([^/]+)$/);
      if (resMatch && method === "DELETE") {
        const id = decodeURIComponent(resMatch[1]!);
        const resource = store.resources.find((item) => item.id === id);
        if (resource) resource.context_ids = resource.context_ids.filter((cid) => cid !== ctx.id);
        if (resource && !resource.context_ids.length) store.resources = store.resources.filter((item) => item.id !== id);
        return json({ deleted: true });
      }
      if (sub === "/relations" && method === "POST") {
        const input = body();
        const to = String(input.to_id ?? "");
        if (to === ctx.id) return json({ error: "work context: invalid input" }, 400);
        const relation: Rel = { from_id: ctx.id, to_id: to, kind: String(input.kind ?? "related_to"), condition: String(input.condition ?? ""), created_at: NOW, id: `rel-${store.relations.length + 1}` };
        store.relations.push(relation);
        return json(relation, 201);
      }
      const relMatch = sub.match(/^\/relations\/([^/]+)$/);
      if (relMatch && method === "DELETE") {
        const id = decodeURIComponent(relMatch[1]!);
        store.relations = store.relations.filter((item) => item.id !== id);
        return json({ deleted: true });
      }
      if (sub === "/facts" && method === "POST") {
        const input = body();
        const fact: Fact = { id: `fact-${store.facts.length + 1}`, context_id: ctx.id, title: String(input.title ?? ""), content: String(input.content ?? ""), kind: String(input.kind ?? "fact"), status: "candidate", scope: String(input.scope ?? ""), subject: String(input.subject ?? ""), predicate: String(input.predicate ?? ""), source: String(input.source ?? ""), source_excerpt: String(input.source_excerpt ?? ""), source_revision: "", observed_at: String(input.observed_at ?? ""), verified_at: "", provenance: String(input.provenance ?? ""), supersedes_id: String(input.supersedes_id ?? ""), version: 1, created_at: NOW, memory_candidate_id: "" };
        store.facts.push(fact);
        return json(fact, 201);
      }
      const factMatch = sub.match(/^\/facts\/([^/]+)$/);
      if (factMatch && method === "PATCH") {
        const id = decodeURIComponent(factMatch[1]!);
        const fact = store.facts.find((item) => item.id === id);
        if (!fact) return json({ error: "work context: not found" }, 404);
        const input = body();
        if (Number(input.if_version) !== fact.version) return json({ error: "work context: version conflict; reload before saving" }, 409);
        fact.status = String(input.status ?? fact.status);
        if (fact.status === "confirmed") fact.verified_at = NOW;
        fact.version += 1;
        return json(fact);
      }
      const memMatch = sub.match(/^\/facts\/([^/]+)\/memory-candidate$/);
      if (memMatch && method === "POST") {
        const fact = store.facts.find((item) => item.id === decodeURIComponent(memMatch[1]!));
        if (!fact) return json({ error: "work context: not found" }, 404);
        if (!fact.source || !fact.observed_at) return json({ error: "work context: invalid input" }, 400);
        fact.memory_candidate_id = `cand-${fact.id}`;
        return json(fact);
      }
      if (sub === "/recall" && method === "GET") {
        const scope = url.searchParams.get("scope") ?? "current";
        const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
        const related = new Set([ctx.id]);
        if (scope === "related") for (const relation of store.relations) {
          if (relation.from_id === ctx.id) related.add(relation.to_id);
          if (relation.to_id === ctx.id) related.add(relation.from_id);
        }
        return json(store.facts.filter((fact) => (scope === "all" || related.has(fact.context_id)) && (!q || `${fact.title} ${fact.content} ${fact.scope}`.toLowerCase().includes(q))));
      }
      if (sub === "/sessions" && method === "POST") {
        const input = body();
        const link: Link = { id: `link-${(store.sessions[ctx.id] ?? []).length + 1}`, session_id: String(input.session_id || `wc-session-${(store.sessions[ctx.id] ?? []).length + 1}`), topic: String(input.topic ?? ""), role: (store.sessions[ctx.id] ?? []).some((link) => link.role === "lead") ? "member" : "lead", created_at: NOW };
        (store.sessions[ctx.id] ??= []).push(link);
        return json(link, 201);
      }
      const mainMatch = sub.match(/^\/sessions\/([^/]+)\/main$/);
      if (mainMatch && method === "POST") {
        const links = store.sessions[ctx.id] ?? [];
        const target = links.find((item) => item.session_id === decodeURIComponent(mainMatch[1]!));
        if (!target || target.role === "worker") return json({ error: "not eligible" }, 400);
        for (const link of links) { if (link.role === "lead") link.role = "member"; }
        target.role = "lead";
        return json(target);
      }
      const sesMatch = sub.match(/^\/sessions\/([^/]+)$/);
      if (sesMatch && method === "DELETE") {
        const id = decodeURIComponent(sesMatch[1]!);
        store.sessions[ctx.id] = (store.sessions[ctx.id] ?? []).filter((link) => link.session_id !== id);
        return json({ deleted: true });
      }
      if (sub === "/delegations" && method === "POST") {
        const input = body();
        const requestId = String(input.request_id ?? "");
        // request_id is the idempotency key: a retried submit reuses the same card.
        const existing = store.delegations.find((item) => item.request_id === requestId && delegationCtx(item) === ctx.id);
        if (existing) return json({ delegation: existing, card: store.cards[existing.card_id] }, 200);
        const card: Card = { id: `card-${store.delegations.length + 1}`, project_id: String(input.project_id ?? ""), title: String(input.title ?? ""), status: "in_review", urgency: "normal", version: 1, checklist: ((input.acceptance as string[]) ?? []).map((text) => ({ text, done: false })), created_at: NOW };
        store.cards[card.id] = card;
        const delegation: StoredDelegation = { id: `del-${store.delegations.length + 1}`, request_id: requestId, card_id: card.id, project_id: card.project_id, title: card.title, pack: `r${ctx.checkpoint.revision}`, state: "reserved", created_at: NOW, ctx: ctx.id };
        store.delegations.push(delegation);
        return json({ delegation, card }, 201);
      }
    }

    const executeMatch = path.match(/^\/v1\/taskboard\/cards\/([^/]+)\/execute$/);
    if (executeMatch && method === "POST") {
      const card = store.cards[decodeURIComponent(executeMatch[1]!)];
      if (!card) return json({ error: "card not found" }, 404);
      card.status = "in_progress";
      return json({ execution_id: "exec-1", session_id: "wc-session-1" });
    }
    const cardMatch = path.match(/^\/v1\/taskboard\/cards\/([^/]+)$/);
    if (cardMatch && method === "PATCH") {
      const card = store.cards[decodeURIComponent(cardMatch[1]!)];
      if (!card) return json({ error: "card not found" }, 404);
      const input = body();
      if (input.action === "complete") card.status = "done";
      if (input.action === "reject") card.status = "todo";
      card.version += 1;
      return json({ card });
    }

    return route.fallback();
  };
}

// antd renders two-character CJK button labels with a space between them ("确 认"),
// and icon buttons prefix the icon name ("comment 打开对话"), so exact name matching is
// brittle. rx() tolerates both the inserted space and a leading icon label.
function rx(label: string): RegExp {
  return new RegExp(label.split("").map((ch) => ch.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("\\s*"));
}

async function install(page: Page, seed?: Partial<Store>): Promise<Store> {
  await mockBackend(page);
  const store = newStore(seed);
  // Registered after mockBackend so it takes precedence; unknown paths fall through.
  await page.route("**/api/**", handleWorkContext(store));
  await page.addInitScript(() => {
    localStorage.setItem("godex:web:locale", "zh");
    localStorage.setItem("godex.web.layout.v1", JSON.stringify({ taskCenterDrawerOpen: false }));
  });
  return store;
}

function seededStore(): Partial<Store> {
  const primary = baseContext({ id: "ctx-1", title: "语音服务 · 长期维护", goal: "可追溯的发布与回滚", background: "共享语音能力维护" });
  primary.checkpoint = { summary: "已完成离线评测", completed: ["补齐评测脚本"], in_progress: [], next_actions: ["固定权重对比参数"], blockers: [], open_questions: ["参数是否主因"], evidence_refs: [], revision: 3, created_at: NOW };
  primary.version = 4;
  const related = baseContext({ id: "ctx-2", title: "模型效果 · 对齐与更新", goal: "可复现的效果差异", background: "印尼语效果对齐" });
  const resource: Res = { id: "res-1", title: "共享语音服务", kind: "service", locator: "service://speech", node_id: "", purpose: "服务标识", context_ids: ["ctx-1", "ctx-2"], created_at: NOW };
  const fact: Fact = { id: "fact-1", context_id: "ctx-1", title: "退化可能来自解码参数", content: "尚未完成单变量对比", kind: "trace", status: "candidate", scope: "speech / short-utterances", subject: "", predicate: "", source: "artifact://eval/r12", source_excerpt: "9.1% → 10.2%", source_revision: "r12", observed_at: NOW, verified_at: "", provenance: "human", supersedes_id: "", version: 1, created_at: NOW, memory_candidate_id: "" };
  const relatedFact: Fact = { ...fact, id: "fact-2", context_id: "ctx-2", title: "r12 整体改善但短句回归", status: "confirmed", verified_at: NOW };
  const link: Link = { id: "link-1", session_id: "wc-session-1", topic: "短句回归排查", created_at: NOW };
  const card: Card = { id: "card-1", project_id: "prod-1", title: "补充发布回滚 Runbook", status: "in_review", urgency: "normal", version: 1, checklist: [{ text: "能从部署记录定位回滚目标", done: false }], created_at: NOW };
  const delegation: StoredDelegation = { id: "del-1", request_id: "req-1", card_id: "card-1", project_id: "prod-1", title: "补充发布回滚 Runbook", pack: "r3", state: "reserved", created_at: NOW, ctx: "ctx-1" };
  return {
    contexts: [primary, related], resources: [resource], facts: [fact, relatedFact],
    relations: [{ id: "rel-1", from_id: "ctx-1", to_id: "ctx-2", kind: "related_to", condition: "共享服务仓库与评测资产", created_at: NOW }],
    sessions: { "ctx-1": [link] }, cards: { "card-1": card }, delegations: [delegation],
    events: { "ctx-1": [{ id: "ev-1", context_id: "ctx-1", kind: "checkpoint", title: "检查点 r3 已保存", source: "desktop", created_at: NOW }] },
  };
}

// ---------------------------------------------------------------------------
// The desktop is now a VIEW of the chat page's left rail, not its own route: the
// left rail switches between the conversation directory and the desktop list, the
// centre column stays the normal chat, and the desktop's boards live in the right
// dock. These helpers drive that fused entrance, so every test below walks the
// path a user actually takes instead of a retired URL.
// ---------------------------------------------------------------------------

/** The desktop's left-rail list. */
const rail = (page: Page) => page.locator('[data-testid="chat-v2-workdesk"]');
/** The desktop's boards inside the right dock. */
const boards = (page: Page) => page.locator('[data-testid="chat-v2-workdesk-panel"]');
/** The board switcher inside the dock. */
const sections = (page: Page) => page.locator('[data-testid="chat-v2-workdesk-sections"]');
const viewSwitch = (page: Page) => page.locator('[data-testid="chat-v2-left-view"]');

/**
 * Get to the desktop view the way a user does: open the chat, expand the rail if
 * it starts collapsed (it does on narrow viewports), then switch the rail to the
 * desktop. Deliberately does NOT require the right dock: several behaviours are in
 * the rail alone, and forcing the dock open on a phone would cover the screen.
 */
async function openDesktopRail(page: Page, path = "/chat") {
  await page.goto(path);
  // Three legitimate first states, and isVisible() does not auto-wait, so wait for
  // ONE of them before deciding:
  //  - the rail with its view switch (a configured install, widened rail),
  //  - the first-run provider guide (the desktop is exempt from that gate), or
  //  - the topbar's sidebar toggle (narrow viewport: the rail starts collapsed, and
  //    a collapsed rail is display:none — so its own expand button is unreachable
  //    and the topbar toggle is the control that actually exists).
  const guideEntry = page.locator('[data-testid="first-run-open-desktop"]');
  const sidebarToggle = page.getByRole("button", { name: "Toggle sidebar" });
  await page.waitForSelector('[data-testid="chat-v2-left-view"], [data-testid="first-run-open-desktop"], button[aria-label="Toggle sidebar"]', { timeout: 20_000 });
  // A fresh install has no provider, so go in through the guide's own entry point —
  // the same path a user following a background nudge would take.
  if (await guideEntry.isVisible()) {
    await guideEntry.click();
    await expect(rail(page)).toBeVisible();
    return;
  }
  if (!(await viewSwitch(page).isVisible())) {
    await sidebarToggle.first().click();
  }
  await expect(viewSwitch(page)).toBeVisible();
  // Locale-tolerant: the two options are 对话/桌面 in zh and Directory/Desktop in en.
  await page.locator(".ant-segmented-item", { hasText: /桌面|Desktop/ }).click();
  await expect(rail(page)).toBeVisible();
}

/**
 * Enter the desktop view AND make sure the boards are on screen. Switching opens
 * the dock on a wide viewport; on a narrow one the dock is intentionally left
 * alone, so this opens it explicitly.
 */
async function openDesktop(page: Page) {
  await openDesktopRail(page);
  // Do NOT probe with isVisible() and then click: the dock tab's click TOGGLES, so
  // clicking an already-open tab collapses it. That race (the guide or the view
  // switch can already have opened it) would leave the panel hidden forever.
  // Only click when the tab is not active, and let the assertion below auto-wait.
  const dockTab = page.locator('.chat-v2-topbar-tab[aria-label="Work desktop"]');
  const isActive = await dockTab.evaluate((el) => el.classList.contains("chat-v2-topbar-tab-active"));
  if (!isActive) {
    await dockTab.click();
  }
  await expect(boards(page)).toBeVisible();
}

/** Enter the desktop view and open one board by its switch label. */
async function openSection(page: Page, label: string) {
  await openDesktop(page);
  await sections(page).getByText(label, { exact: true }).click();
}

/**
 * Open the timeline. It lives in the 资料 tab and starts FOLDED — it is the audit trail,
 * read when something needs explaining — so reaching it is two steps, like for a user.
 */
async function openTimeline(page: Page) {
  await openSection(page, "资料");
  const card = boards(page).locator(".wd-timeline-card");
  if ((await card.getAttribute("data-folded")) === "true") {
    await card.getByRole("button", { name: "展开", exact: true }).click();
  }
  await expect(card).toHaveAttribute("data-folded", "false");
}

/**
 * Expand one delegated card's body.
 *
 * Cards in the 委派 board are FOLDED by default: a lead-agent card carries a whole
 * acceptance package, and several expanded cards in the dock's width read as a wall.
 * So any assertion about package CONTENT (or any button that acts on the package)
 * has to open the card first — which is also the real review flow, since accepting
 * means "the evidence is sufficient" and the evidence is what is folded away.
 */
async function expandDelegation(page: Page, title: string) {
  const card = boards(page).locator(".wd-task").filter({ hasText: title }).first();
  await expect(card).toBeVisible();
  if ((await card.getAttribute("data-expanded")) !== "true") {
    await card.locator(".wd-task-head").click();
    await expect(card).toHaveAttribute("data-expanded", "true");
  }
  return card;
}

/** Select a desktop by its title in the left rail. */
async function selectDesktop(page: Page, title: string) {
  await rail(page).getByText(title, { exact: true }).first().click();
}

test("offers both rail views, and switching between them does not disturb the conversation", async ({ page }) => {
  // The fusion's core promise: the desktop is a second view of the SAME page, so
  // the centre column must stay the ordinary chat. If the switch replaced the page
  // (as the retired desktop route did), the feed below would disappear.
  await install(page, seededStore());
  await page.goto("/chat/web/wc-topic-1");
  const centreFeed = page.locator(".chat-v2-center-wrap .chat-feed").first();
  await expect(centreFeed).toBeVisible();
  const url = page.url();

  // From a conversation, peek at the desktops and come back.
  await openDesktopRail(page, page.url());
  await expect(centreFeed).toBeVisible();
  expect(page.url()).toBe(url);

  await viewSwitch(page).getByText("对话", { exact: true }).click();
  await expect(page.locator('[data-testid="chat-v2-sessions"]')).toBeVisible();
  await expect(centreFeed).toBeVisible();
  // Merely switching views must not create or delete anything.
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test("switching to the desktop view reveals its boards without a second click", async ({ page }) => {
  // The desktop's content lives in the right dock now, so the view switch must bring
  // it up: otherwise "switch to my desktops" would show a desktop list with no
  // desktop content. Asserted WITHOUT the helper's fallback click, so it fails if the
  // two ever stop moving together.
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await page.goto("/chat");
  const railViewSwitch = viewSwitch(page);
  await expect(railViewSwitch).toBeVisible();
  await expect(boards(page)).toBeHidden();

  await railViewSwitch.getByText("桌面", { exact: true }).click();
  await expect(rail(page)).toBeVisible();
  await expect(boards(page)).toBeVisible();
  await expect(sections(page)).toBeVisible();
});

test("remembers the left view across a reload", async ({ page }) => {
  // The user asked for the view to be remembered. It matters beyond convenience:
  // the work desktop is where background nudges land, so a reload must not silently
  // drop you back into the conversation directory. Asserted through a real reload
  // (not by calling the store), so it fails if the persistence wiring is ever dropped
  // again — the helpers existed for a while with nothing calling them.
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await openDesktopRail(page);
  await expect(page.locator(".chat-v2-left")).toHaveAttribute("data-left-view", "desktop");

  await page.reload();
  await expect(page.locator(".chat-v2-left")).toHaveAttribute("data-left-view", "desktop");
  await expect(rail(page)).toBeVisible();
  // And the directory really is not what came back.
  await expect(page.locator('[data-testid="chat-v2-sessions"]')).toHaveCount(0);
});

test("an empty store is a real first-run state, and creating a desktop writes through the API", async ({ page }) => {
  const store = await install(page);
  await openDesktopRail(page);

  // The rail must not invent a demo stream when the store is empty.
  await expect(rail(page).getByText("还没有工作主线", { exact: true })).toBeVisible();
  // The storage boundary stays visible: this is a personal store and does not
  // verify production state, which matters most on a blank slate.
  await expect(rail(page).getByText(/个人 SQLite 存储/, { exact: false })).toBeVisible();

  await rail(page).getByRole("button", { name: rx("新建桌面") }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: rx("创建桌面") }).click();
  await expect(dialog.getByText("请输入非空内容").first()).toBeVisible();
  await dialog.getByLabel("主线名称", { exact: true }).fill("新服务维护主线");
  await dialog.getByLabel("背景", { exact: true }).fill("长期维护服务和模型更新");
  await dialog.getByLabel("目标", { exact: true }).fill("能快速找回工作背景");
  await dialog.getByRole("button", { name: rx("创建桌面") }).click();

  await expect(rail(page).getByText("新服务维护主线", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts");
  expect(store.contexts.map((item) => item.title)).toContain("新服务维护主线");
});

test("a backgrounded conversation finishing shows on its rail card", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  // ctx-1's linked conversation finished a turn that nobody has looked at yet. Before
  // this the rail showed only the stream's own state, so a desktop left in the
  // background could not announce that work in it had finished.
  seed.events = {
    "ctx-1": [{ id: "ev-turn", context_id: "ctx-1", kind: "session_turn", title: "Topic · completed", source: "session://wc-session-1", created_at: "2026-11-09T00:00:00Z" }],
  };
  await install(page, seed);
  await openDesktopRail(page);

  const card = (title: string) => rail(page).locator(".wd-rail-item", { hasText: title });
  await expect(card("语音服务 · 长期维护").locator('[data-testid="wd-rail-state-finished"]')).toBeVisible();
  // ctx-2 has no linked conversation at all. A stream with no conversation cannot have a
  // finished one, so it must claim NOTHING — the honest-claim rule the helper enforces.
  await expect(card("模型效果 · 对齐与更新").locator(".wd-rail-state")).toHaveCount(0);
});

test("a running conversation outranks a finished one on the rail card", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.runningSessions = ["wc-session-1"];
  // Both states are true at once: the stream has an unseen finished turn AND its session
  // is executing right now. "Running" must win, because work happening this second is the
  // fact the user cannot afford to miss.
  seed.events = {
    "ctx-1": [{ id: "ev-turn", context_id: "ctx-1", kind: "session_turn", title: "Topic · completed", source: "session://wc-session-1", created_at: "2026-11-09T00:00:00Z" }],
  };
  await install(page, seed);
  await openDesktopRail(page);

  const card = rail(page).locator(".wd-rail-item", { hasText: "语音服务 · 长期维护" });
  await expect(card.locator('[data-testid="wd-rail-state-running"]')).toBeVisible();
  await expect(card.locator('[data-testid="wd-rail-state-finished"]')).toHaveCount(0);
});

// The expanded conversation list used to be a set of identical rows: a lead, a member and
// a worker all looked the same whether one was executing, one had finished while the user
// was away, or one had failed. These three tests cover what the list now says and does.
test("each expanded conversation shows its own state, not the stream's", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  // Two conversations linked to the same stream, in DIFFERENT states at the same time:
  // wc-session-9 is executing, wc-session-1 finished a turn nobody has read.
  seed.sessions = { "ctx-1": [
    { id: "link-1", session_id: "wc-session-1", topic: "短句回归排查", created_at: NOW },
    { id: "link-9", session_id: "wc-session-9", topic: "历史排查对话", created_at: NOW },
  ] };
  seed.runningSessions = ["wc-session-9"];
  seed.events = {
    "ctx-1": [{ id: "ev-turn", context_id: "ctx-1", kind: "session_turn", title: "短句回归排查 · completed", source: "session://wc-session-1", created_at: "2026-11-09T00:00:00Z" }],
  };
  await install(page, seed);
  await openDesktopRail(page);

  const row = (topic: string) => rail(page)
    .locator("[data-testid=\"chat-v2-workdesk-linked\"] .wd-rail-linked-row")
    .filter({ hasText: topic });

  // Both states visible AT ONCE, each on its own row. This is the assertion that a
  // stream-level badge could not satisfy: it can only ever describe one conversation.
  await expect(row("短句回归排查").locator('[data-testid="wd-rail-session-state-finished"]')).toBeVisible();
  await expect(row("历史排查对话").locator('[data-testid="wd-rail-session-state-running"]')).toBeVisible();
  // And neither row borrows the other's: the finished turn belongs to wc-session-1 only.
  await expect(row("短句回归排查").locator('[data-testid="wd-rail-session-state-running"]')).toHaveCount(0);
  await expect(row("历史排查对话").locator('[data-testid="wd-rail-session-state-finished"]')).toHaveCount(0);
});

test("a quiet conversation row claims no state at all", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await openDesktopRail(page);
  // The seeded stream has no turn event and nothing running, so its one row must print
  // nothing. A row that invented a "done" would be worse than an empty row.
  const row = rail(page).locator('[data-testid="chat-v2-workdesk-linked"] .wd-rail-linked-row').first();
  await expect(row).toBeVisible();
  await expect(row.locator(".wd-rail-session-state")).toHaveCount(0);
});

test("clicking the open desktop again folds its conversation list, without deselecting it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await openDesktopRail(page);
  const linked = page.locator('[data-testid="chat-v2-workdesk-linked"]');
  // The first stream is selected (and its list expanded) on first paint, but nobody has
  // clicked it yet. So its FIRST click still has to do its normal job — take the user to
  // that stream's conversation — before any folding can mean "again".
  await selectDesktop(page, "语音服务 · 长期维护");
  await expect(linked).toBeVisible();

  // The second click on the SAME desktop folds the list away.
  await selectDesktop(page, "语音服务 · 长期维护");
  await expect(linked).toHaveCount(0);
  // The stream stays selected: the click meant "hide the conversations", not "deselect",
  // so the boards must keep showing this stream instead of jumping elsewhere.
  const card = rail(page).locator(".wd-rail-item", { hasText: "语音服务 · 长期维护" });
  await expect(card).toHaveAttribute("aria-current", "true");

  // And a third click brings it back — the toggle is not one-way.
  await selectDesktop(page, "语音服务 · 长期维护");
  await expect(linked).toBeVisible();
});

test("highlights the conversation that is actually on screen", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.sessions = { "ctx-1": [
    { id: "link-1", session_id: "wc-session-1", topic: "短句回归排查", created_at: NOW },
    { id: "link-9", session_id: "wc-session-9", topic: "历史排查对话", created_at: NOW },
  ] };
  await install(page, seed);
  // Start on the SECOND conversation, so the highlight cannot pass by defaulting to the
  // first row or to the stream's "most recent" conversation.
  await openDesktopRail(page, "/chat/web/wc-topic-9");

  const row = (topic: string) => rail(page)
    .locator('[data-testid="chat-v2-workdesk-linked"] .wd-rail-linked-row')
    .filter({ hasText: topic });
  // Derived from the OPEN session, so it follows the centre column.
  await expect(row("历史排查对话").locator('[aria-current="true"]')).toBeVisible();
  await expect(row("短句回归排查").locator('[aria-current="true"]')).toHaveCount(0);
});

test("the rail card shows counts of outstanding work instead of clamped prose", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await openDesktopRail(page);

  // The card's second line used to be `checkpoint.summary` clamped to two lines, so what
  // actually reached the eye was an arbitrary PREFIX of a long paragraph. Assert both halves
  // of the fix: the prose is not that line any more, and counts are.
  await expect(rail(page).locator(".wd-rail-item-summary")).toHaveCount(0);

  // ctx-1 has an in-review delegation + a candidate fact (2 actionable from the inbox) and one
  // next action in its checkpoint. The checkpoint's open question is NOT a separate chip: the
  // inbox already counts it, so a "待确认 1" chip would count the same entry twice.
  const card = rail(page).locator(".wd-rail-item", { hasText: "语音服务 · 长期维护" });
  await expect(card.locator(".wd-rail-agg-attention")).toHaveText("待处理 3");
  await expect(card.locator(".wd-rail-agg-next")).toHaveText("下一步 1");
  await expect(card.locator(".wd-rail-agg-blocked")).toHaveCount(0);
  await expect(card.locator(".wd-rail-agg-questions")).toHaveCount(0);

  // ctx-2 has no actionable items and an empty checkpoint: it must say so plainly rather
  // than showing a row of zeroes or an empty gap where the counts would be.
  const quiet = rail(page).locator(".wd-rail-item", { hasText: "模型效果 · 对齐与更新" });
  await expect(quiet.locator(".wd-rail-agg-none")).toHaveText("无待处理项");
  await expect(quiet.locator(".wd-rail-agg-attention")).toHaveCount(0);
});

test("selecting a desktop takes the centre column to its most recent conversation", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  // Start on the UNLINKED conversation, so the assertion below cannot pass by accident
  // (landing on ctx-1's conversation already would prove nothing).
  await openDesktopRail(page, "/chat/web/wc-topic-9");
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-9/);

  await selectDesktop(page, "语音服务 · 长期维护");
  // Selecting a desktop is also "take me to where the work is": the centre column follows
  // to that stream's conversation, carrying the full locator.
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-1/);
  await expect(page).toHaveURL(/workspace_dir=%2Fsrv%2Fapp/);

  // A stream with NO linked conversation must leave the centre column alone: a blank
  // chat would look like the open work was lost rather than simply not existing.
  await selectDesktop(page, "模型效果 · 对齐与更新");
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-1/);
});

test("opens a linked conversation in the centre chat column", async ({ page }) => {
  // What the fusion changed: "open this conversation" now means "make it the open
  // conversation" in the ONE chat the page already has, instead of embedding a
  // second chat inside a desktop tab.
  const store = await install(page, seededStore());
  await openDesktopRail(page);
  await selectDesktop(page, "语音服务 · 长期维护");

  // The active desktop expands in place to show its linked conversations.
  const linked = page.locator('[data-testid="chat-v2-workdesk-linked"]');
  await expect(linked).toBeVisible();
  await linked.getByRole("button", { name: "打开对话: 短句回归排查", exact: true }).click();

  // It navigates to that conversation's chat route, carrying the FULL locator
  // (the stored id alone would re-hash into a different, empty session).
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-1/);
  await expect(page).toHaveURL(/workspace_dir=%2Fsrv%2Fapp/);
  // Opening a conversation must not unlink or disturb it.
  expect(store.writes.filter((entry) => entry.startsWith("DELETE"))).toEqual([]);
});

test("saves checkpoints, resources, relations and sessions as real server writes", async ({ page }, info) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openDesktop(page);
  await expect(boards(page).getByText("检查点 r3", { exact: true }).first()).toBeVisible();
  await page.screenshot({ path: `../../.godex/tmp/work-desktop-${info.project.name}.png`, fullPage: true });

  // Checkpoint: edited in place on the overview (there is no checkpoint modal).
  // One field edit still submits the WHOLE checkpoint document, so untouched
  // fields must survive — a per-field UI could silently lose them.
  await boards(page).getByRole("button", { name: "当前进展", exact: true }).click();
  const summaryInput = page.getByRole("textbox", { name: "当前进展", exact: true });
  await summaryInput.fill("确认范围后继续参数对比");
  await summaryInput.press("Control+Enter");
  await expect(boards(page).getByText("确认范围后继续参数对比", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/checkpoints");
  expect(store.contexts[0]!.checkpoint.completed).toEqual(["补齐评测脚本"]);

  // The desktop's name is edited in place from the dock header, not a modal.
  await boards(page).getByRole("button", { name: "编辑标题", exact: true }).click();
  const titleInput = page.getByRole("textbox", { name: "编辑标题", exact: true });
  await titleInput.fill("语音服务 · 维护中");
  await titleInput.press("Enter");
  await expect(boards(page).getByText("语音服务 · 维护中", { exact: true })).toBeVisible();
  expect(store.contexts[0]!.title).toBe("语音服务 · 维护中");
  await expect(page.getByRole("dialog")).toHaveCount(0);

  // Resource: added to the shared list and referenced by this stream.
  await sections(page).getByText("资料", { exact: true }).click();
  await boards(page).getByRole("button", { name: rx("添加资源") }).click();
  let dialog = page.getByRole("dialog");
  await dialog.getByLabel("资源标题", { exact: true }).fill("发布 Runbook");
  await dialog.getByLabel("地址 / 定位", { exact: true }).fill("https://docs.example.invalid/runbook");
  await dialog.getByRole("button", { name: rx("保存") }).click();
  await expect(boards(page).getByRole("button", { name: /发布 Runbook/ })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/resources");

  // Relation: a dependency on the other stream, with its condition.
  await sections(page).getByText("概览", { exact: true }).click();
  await boards(page).getByRole("button", { name: rx("添加关联") }).click();
  dialog = page.getByRole("dialog");
  await dialog.getByLabel("目标主线", { exact: true }).click();
  await page.locator(".ant-select-item-option-content", { hasText: "模型效果 · 对齐与更新" }).click();
  await dialog.getByLabel("满足条件", { exact: true }).fill("短句门禁通过后继续");
  await dialog.getByRole("button", { name: rx("保存") }).click();
  // Relations are reference material: folded, with the count in the title. Open to read.
  await boards(page).locator(".wd-relations-card").getByRole("button", { name: "展开", exact: true }).click();
  await expect(boards(page).getByText("短句门禁通过后继续", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/relations");

  // Session: linked to the stream, and the pre-seeded link still resolves.
  await sections(page).getByText("资料", { exact: true }).click();
  await boards(page).getByRole("button", { name: rx("新建主题对话") }).click();
  dialog = page.getByRole("dialog");
  await dialog.getByLabel("主题名称", { exact: true }).fill("发布交接");
  await dialog.getByRole("button", { name: rx("保存") }).click();
  await expect(boards(page).getByText("发布交接", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/sessions");
});

test("assigns an employee, answers its question, and reviews delivery and learning in the desktop", async ({ page }) => {
  await install(page, seededStore());
  let employee: WorkEmployeeView["employee"] | undefined;
  let run: WorkEmployeeRun | undefined;
  await page.route("**/api/v1/taskboard/projects", (route) => route.fulfill({
    json: { projects: [{ id: "prod-1", name: "发布项目" }] },
  }));
  await page.route(/\/api\/v1\/work-contexts\/ctx-1\/employee(?:\/.*)?$/, async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path.endsWith("/employee") && request.method() === "GET") {
      return employee ? route.fulfill({ json: { employee, runs: run ? [run] : [] } }) : route.fulfill({ status: 404 });
    }
    if (path.endsWith("/employee") && request.method() === "POST") {
      expect(request.postDataJSON()).toMatchObject({ template_id: "release-risk-brief", project_id: "prod-1" });
      employee = { id: "employee-1", name: "发布风险简报", template_id: "release-risk-brief", enabled: true, run_budget: 5 };
      return route.fulfill({ json: employee });
    }
    if (path.endsWith("/runs")) {
      expect(request.postDataJSON()).toEqual({ input: "发布版本 2，证据在 release.md" });
      expect(request.headers()["idempotency-key"]).toBeTruthy();
      run = { id: "run-1", trigger: "manual", status: "waiting_input", managed: true, step: 1, step_limit: 5, detail: "只覆盖 Web 吗？", question_turn_id: "question-1" };
      return route.fulfill({ json: run });
    }
    if (path.endsWith("/answer")) {
      expect(request.postDataJSON()).toEqual({ turn_id: "question-1", answer: "是，只覆盖 Web。" });
      run = { ...run!, status: "waiting_review", step: 3, question_turn_id: undefined, detail: undefined, proposed_procedure: "先核对发布范围。" };
      return route.fulfill({ json: { ok: true } });
    }
    if (path.endsWith("/delivery")) {
      return route.fulfill({ json: {
        delivery: { id: "turn-2:delivery", text: "**发布结论**\n\n存在一项缺口。" },
        checklist: [{ text: "写清发布范围", evidence: "release.md", done: true }],
      } });
    }
    if (path.endsWith("/accept")) {
      run = { ...run!, status: "accepted" };
      return route.fulfill({ json: { ok: true } });
    }
    if (path.endsWith("/learning")) {
      expect(request.postDataJSON()).toEqual({ preference: "结论放首行。", procedure: "先核对发布范围。" });
      employee = { ...employee!, delivery_learning: request.postDataJSON() };
      return route.fulfill({ json: employee.delivery_learning });
    }
    return route.fallback();
  });

  await openDesktop(page);
  await boards(page).getByRole("button", { name: rx("添加发布风险简报员工") }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: rx("添加员工") }).click();
  await boards(page).getByRole("button", { name: rx("交办发布风险简报") }).click();
  await expect(dialog.getByText(/只读核对发布证据/)).toBeVisible();
  await dialog.getByRole("textbox").fill("发布版本 2，证据在 release.md");
  await dialog.getByRole("button", { name: rx("开始整理简报") }).click();
  await expect(boards(page).getByText("只覆盖 Web 吗？")).toBeVisible();
  await boards(page).getByRole("textbox", { name: "提交回答" }).fill("是，只覆盖 Web。");
  await boards(page).getByRole("button", { name: rx("提交回答") }).click();

  await boards(page).getByRole("button", { name: rx("查看交付") }).click();
  await expect(dialog.getByText("发布结论", { exact: true })).toBeVisible();
  await expect(dialog.getByText("release.md", { exact: true })).toBeVisible();
  await dialog.getByRole("button", { name: rx("确认验收") }).click();
  await boards(page).getByRole("button", { name: rx("编辑下次工作偏好") }).click();
  await dialog.getByRole("textbox", { name: "交付风格" }).fill("结论放首行。");
  await dialog.getByRole("button", { name: rx("采用建议") }).click();
  await dialog.getByRole("button", { name: rx("保存供下次使用") }).click();
  await boards(page).getByRole("button", { name: rx("编辑下次工作偏好") }).click();
  await expect(dialog.getByRole("textbox", { name: "下次可复用的流程" })).toHaveValue("先核对发布范围。");
});

test("sends the original out-of-scope employee assignment to the desktop main conversation", async ({ page }) => {
  const seed = seededStore();
  seed.sessions!["ctx-1"]![0]!.role = "lead";
  seed.coldStart = true;
  const store = await install(page, seed);
  const assignment = "排查架构蓝图并改进它，让节点和边能显示工作进展。";
  let posted = false;
  await page.route("**/api/v1/work-contexts/ctx-1/employee", (route) => route.fulfill({ json: {
    employee: { id: "employee-1", name: "发布风险简报", template_id: "release-risk-brief", enabled: true, run_budget: 5 },
    runs: [{ id: "run-1", trigger: "manual", status: "needs_handoff", managed: true, step: 1, step_limit: 5,
      detail: "这个岗位只有只读工具，交办需要修改代码。", assignment }],
  } }));
  await page.route("**/api/sessions/wc-session-1/messages", (route) => {
    expect(store.resident).toContain("wc-session-1");
    expect(route.request().postDataJSON()).toEqual({
      envelope: { source: "web", sender: "user", text: assignment }, queue_mode: "follow_up",
    });
    posted = true;
    return route.fulfill({ json: { session_id: "wc-session-1", completed: false, turn_id: "turn-handoff" } });
  });
  await openDesktop(page);
  await expect(boards(page).getByText("待转交", { exact: true })).toBeVisible();
  await expect(boards(page).getByRole("button", { name: rx("查看交付") })).toHaveCount(0);
  expect(posted).toBe(false);
  store.resident = store.resident.filter((id) => id !== "wc-session-1");
  await boards(page).getByRole("button", { name: rx("发送到主对话") }).click();
  await expect.poll(() => posted).toBe(true);
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-1\?workspace_dir=/);
});

test("edits the goal in place in the overview and renders a multi-line value as-is", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // A goal with markdown and real line breaks: it must render as markdown rather
  // than collapsing into one run-on line. The mock reads the store live, so this
  // mutation is what the first GET serves.
  store.contexts[0]!.goal = "- 先跑固定参数评测\n- 再准备回滚清单";
  await openDesktop(page);

  // Background and goal are reference material: folded until asked for.
  await boards(page).locator(".wd-fold").filter({ hasText: "背景" }).getByRole("button", { name: "展开", exact: true }).click();
  const goal = boards(page).locator(".wd-inline-rich").filter({ has: page.getByRole("button", { name: "目标", exact: true }) });
  await expect(goal.locator("li")).toHaveCount(2);
  await expect(goal.getByText("先跑固定参数评测", { exact: true })).toBeVisible();

  await goal.getByRole("button", { name: "目标", exact: true }).click();
  const input = page.getByRole("textbox", { name: "目标", exact: true });
  await input.fill("可追溯的发布与回滚");
  await input.press("Control+Enter");
  await expect(goal.getByText("可追溯的发布与回滚", { exact: true })).toBeVisible();
  expect(store.writes).toContain("PATCH /v1/work-contexts/ctx-1");
  expect(store.contexts[0]!.goal).toBe("可追溯的发布与回滚");
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("keeps plan items in place and marks the stream seen", async ({ page }, info) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "任务");
  await expect(boards(page).getByText("还没有计划项；你和 Agent 都可以添加。", { exact: true })).toBeVisible();

  // Adding a plan item is a real write, not a client-side list.
  await boards(page).getByRole("textbox", { name: "计划内容", exact: true }).fill("跑一轮固定参数评测");
  await boards(page).getByRole("button", { name: rx("添加计划") }).click();
  await expect(boards(page).getByText("跑一轮固定参数评测", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/todos");

  // Editing the item text happens in place (click the value, type, Enter).
  await boards(page).getByRole("button", { name: /^计划内容/ }).click();
  const editor = page.getByRole("textbox", { name: "计划内容: 跑一轮固定参数评测", exact: true });
  await editor.fill("跑两轮固定参数评测");
  await editor.press("Enter");
  await expect(boards(page).getByText("跑两轮固定参数评测", { exact: true })).toBeVisible();
  expect(store.writes.some((entry) => entry.startsWith("PATCH /v1/work-contexts/ctx-1/todos/"))).toBe(true);
  await page.screenshot({ path: `../../.godex/tmp/work-desktop-plan-${info.project.name}.png`, fullPage: true });

  // The overview shows what changed since last seen, and marking seen clears it.
  await sections(page).getByText("概览", { exact: true }).click();
  await expect(boards(page).getByText("自上次查看以来的变动", { exact: true })).toBeVisible();
  await expect(boards(page).getByText("尚未标记已读", { exact: true })).toBeVisible();
  await boards(page).getByRole("button", { name: rx("标记已读") }).click();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/seen");
  await expect(page.getByText("已把此主线标记为已读", { exact: true })).toBeVisible();
});

test("renders plan items as compact two-line bubbles with no visible meta labels", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // One done item carrying an owner and a due date, plus one open item, so the
  // status marking is observable as a DIFFERENCE rather than a single sample.
  store.todos.push(
    { id: "t-1", context_id: "ctx-1", text: "跑一轮固定参数评测", status: "done", owner: "小林", due_at: "2026-11-20T00:00:00Z", source: "human", position: 1, version: 1, created_at: NOW, updated_at: NOW },
    { id: "t-2", context_id: "ctx-1", text: "整理发布清单", status: "todo", owner: "", due_at: "", source: "human", position: 2, version: 1, created_at: NOW, updated_at: NOW },
  );
  await openSection(page, "任务");

  const done = boards(page).locator(".wd-todo").filter({ hasText: "跑一轮固定参数评测" });
  const open = boards(page).locator(".wd-todo").filter({ hasText: "整理发布清单" });
  await expect(done).toBeVisible();

  // Two lines: the plan text on its own row, the meta pieces on the next.
  await expect(done.locator(".wd-todo-text-row")).toContainText("跑一轮固定参数评测");
  await expect(done.locator(".wd-todo-meta-row")).toContainText("小林");
  // The meta row WRAPS rather than squeezing, which is what makes the bubble survive
  // the dock's narrow width instead of clipping the pieces.
  await expect(done.locator(".wd-todo-meta-row")).toHaveCSS("flex-wrap", "wrap");

  // "Owner" / "Due" are not rendered as visible text any more: a name and a date read
  // on their own, and two labels would eat the width the bubble needs. They survive as
  // accessible names, so the field stays identifiable without a visible label.
  await expect(done).not.toContainText("负责人");
  await expect(done).not.toContainText("截止时间");
  await expect(done.locator('[aria-label="负责人: 跑一轮固定参数评测"]')).toHaveCount(1);
  await expect(done.locator('[aria-label="截止时间: 跑一轮固定参数评测"]')).toHaveCount(1);

  // A done item is marked by COLOUR, not a strikethrough (line-through measurably hurt
  // readability at this size). Asserted as "not struck through" plus "visually
  // distinguishable from an open item", so removing the colour would fail too.
  const decoration = await done.locator(".wd-todo-text .wd-inline-value").evaluate((el) => getComputedStyle(el).textDecorationLine);
  expect(decoration).not.toContain("line-through");
  const doneBorder = await done.evaluate((el) => getComputedStyle(el).borderLeftColor);
  const openBorder = await open.evaluate((el) => getComputedStyle(el).borderLeftColor);
  expect(doneBorder).not.toBe(openBorder);

  // The due field carries a calendar glyph. antd's DatePicker suffix is a calendar
  // by default, but the requirement was explicit, so it is asserted rather than left
  // to the library: a future `suffixIcon={null}` (a plausible tweak for a tight row)
  // would silently drop it.
  await expect(done.locator(".wd-todo-due .ant-picker-suffix .anticon-calendar")).toHaveCount(1);

  // The status pill still names the state, and stays editable in place.
  await expect(done.getByText("完成", { exact: true })).toBeVisible();
});

/**
 * A small but real architecture: an entry layer (two boxes in a frame), a runtime, a store
 * and an external dependency, joined by four flows. Enough to tell a flowchart from an
 * outline — there is containment AND there are arrows that are not containment.
 */
function blueprintDoc(progress?: ArchDoc["progress"]): ArchDoc {
  const node = (id: string, name: string, kind = "module", parent_id = "", paths: string[] = [], note = "") => ({ id, name, kind, parent_id, paths, note });
  return {
    nodes: [
      node("entry", "入口层", "layer"),
      node("api", "HTTP API", "module", "entry", ["internal/runtime/httpapi"]),
      node("tui", "TUI", "module", "entry", ["internal/tui"]),
      node("core", "会话运行时", "service", "", ["internal/plugins"], "一轮对话的调度"),
      node("db", "存储", "store", "", ["internal/core/workcontext"]),
      node("llm", "模型供应商", "external"),
    ],
    edges: [
      { from: "api", to: "core", label: "请求" },
      { from: "tui", to: "core" },
      { from: "core", to: "db", label: "写入" },
      { from: "core", to: "llm", label: "调用" },
    ],
    revision: 2, updated_at: NOW, progress,
  };
}

test("the overview reads as map, now, then folded reference — not a column of open cards", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await openSection(page, "概览");

  // Five tabs, down from eight: the switcher is read on every visit.
  await expect(sections(page).locator(".ant-segmented-item")).toHaveCount(5);

  // "Now" is one block with labelled rows, always open: what was reached, what is next, and
  // whatever is stuck or unconfirmed.
  const now = boards(page).getByTestId("wd-now");
  await expect(now).toContainText("已完成离线评测");
  await expect(now).toContainText("固定权重对比参数");
  await expect(now).toContainText("参数是否主因");

  // Reference material starts FOLDED, and each fold says what it holds.
  const completed = boards(page).locator(".wd-fold").filter({ hasText: "最近完成" });
  await expect(completed).toHaveAttribute("data-folded", "true");
  await expect(completed.getByText("补齐评测脚本", { exact: true })).toHaveCount(0);
  await completed.getByRole("button", { name: "展开", exact: true }).click();
  await expect(completed.getByText("补齐评测脚本", { exact: true })).toBeVisible();
  await expect(boards(page).locator(".wd-fold").filter({ hasText: "背景" })).toHaveAttribute("data-folded", "true");

  // The map comes first on the page, above the text.
  const mapY = (await boards(page).getByTestId("wd-blueprint-card").boundingBox())!.y;
  const nowY = (await now.boundingBox())!.y;
  expect(mapY).toBeLessThan(nowY);
});

test("draws the architecture as a flowchart and paints the work's state on it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  // One box is marked by the agent, one is read off a delegated card, and a worker session
  // is running that card — so explicit state, derived state and attribution are all on screen.
  seed.architectures = { "ctx-1": blueprintDoc({
    nodes: { api: { status: "done", note: "路由已上线", updated_at: NOW }, db: { status: "blocked", note: "等迁移窗口", updated_at: NOW } },
  }) };
  seed.cards!["card-1"] = {
    ...seed.cards!["card-1"]!,
    status: "in_progress",
    observed_paths: ["internal/plugins/taskboard/ledger.go"],
    // The run ties the worker session to THIS card, and so to the box that claims its paths.
    executions: [{ session_id: "wc-session-1", status: "running" }],
  };
  seed.sessions = { "ctx-1": [
    { id: "link-1", session_id: "wc-session-1", topic: "短句回归排查", role: "worker", created_at: NOW },
  ] };
  await install(page, seed);
  await openSection(page, "概览");

  const viewport = boards(page).getByTestId("wd-blueprint-viewport");
  // Pele actually DREW: a real <svg> inside our canvas, which unit tests cannot show.
  await expect(viewport.locator(".wd-bp-canvas > svg")).toHaveCount(1);
  // A FLOWCHART: the layer is a frame around its two boxes, and the arrows are the four
  // declared flows — not one arrow per parent/child pair, which is what made it an outline.
  await expect(viewport.locator("g.pele-cluster")).toHaveCount(1);
  await expect(viewport.locator("g.pele-node")).toHaveCount(5);
  await expect(viewport.locator("g.pele-edge")).toHaveCount(4);
  await expect(viewport).toContainText("请求");

  // State is painted on boxes AND arrows. The runtime is active because its card is running,
  // so both arrows into it are the live flow front, and the one into the blocked store is stuck.
  await expect(viewport.locator("g.pele-node.gx-completed")).toHaveCount(1);
  await expect(viewport.locator("g.pele-node.gx-running")).toHaveCount(1);
  await expect(viewport.locator("g.pele-node.gx-failed")).toHaveCount(1);
  await expect(viewport.locator("g.pele-edge.gx-running")).toHaveCount(2);
  await expect(viewport.locator("g.pele-edge.gx-failed")).toHaveCount(1);
  // The stuck box says why, on the canvas.
  await expect(viewport).toContainText("等迁移窗口");

  // One line of summary, and the stuck/active boxes captioned under the map, stuck first.
  await expect(boards(page).getByTestId("wd-blueprint-progress")).toContainText("1/5 完成");
  const live = boards(page).getByTestId("wd-blueprint-live");
  await expect(live.locator("li").first()).toContainText("存储");
  await expect(live).toContainText("会话运行时");

  // The whole picture is on screen at open: fitted, never enlarged.
  expect(Number(await viewport.getAttribute("data-scale"))).toBeLessThanOrEqual(1);
  await expect(viewport).toHaveAttribute("data-selected", "none");

  // Clicking a box opens ITS work: the card whose paths it claims and the session running
  // it. The task title is not on the canvas — the map stays a map.
  const panel = boards(page).getByTestId("wd-blueprint-panel");
  await expect(panel).toHaveCount(0);
  await expect(viewport).not.toContainText("补充发布回滚 Runbook");
  await viewport.locator("g.pele-node.gx-running").click({ force: true });
  await expect(viewport).toHaveAttribute("data-selected", "core");
  await expect(panel).toContainText("补充发布回滚 Runbook");
  await expect(panel).toContainText("短句回归排查");
  await expect(panel).toContainText("一轮对话的调度");
  // The runtime exchanges a flow with every other box, so nothing dims; the store only
  // talks to the runtime, so selecting it dims the rest — dimmed, never removed.
  await expect(viewport.locator("g.pele-node.bp-dimmed")).toHaveCount(0);
  await viewport.locator("g.pele-node.gx-failed").click({ force: true });
  await expect(viewport).toHaveAttribute("data-selected", "db");
  await expect.poll(async () => viewport.locator("g.pele-node.bp-dimmed").count()).toBe(3);
  await expect(viewport.locator("g.pele-node")).toHaveCount(5);
  await panel.getByRole("button", { name: "返回全局", exact: true }).click();
  await expect(panel).toHaveCount(0);
  await expect(viewport.locator(".bp-dimmed")).toHaveCount(0);

  // Zoom, then drag to pan — and the drag must NOT also select whatever it ended over.
  const fitted = Number(await viewport.getAttribute("data-scale"));
  await viewport.hover();
  await boards(page).getByRole("button", { name: "放大", exact: true }).click();
  expect(Number(await viewport.getAttribute("data-scale"))).toBeGreaterThan(fitted);
  const canvas = viewport.locator(".wd-bp-canvas");
  const box = (await viewport.boundingBox())!;
  const beforePan = await canvas.getAttribute("style");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width / 2 + 60, box.y + box.height / 2 + 40, { steps: 5 });
  await page.mouse.up();
  await expect.poll(async () => canvas.getAttribute("style")).not.toBe(beforePan);
  await expect(viewport).toHaveAttribute("data-selected", "none");

  // Fit returns the picture to where it opened.
  await boards(page).getByRole("button", { name: "适应宽度", exact: true }).click();
  await expect(viewport).toHaveAttribute("data-scale", fitted.toFixed(2));
});

test("marks a box's state by hand without touching the structure's revision", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.architectures = { "ctx-1": blueprintDoc() };
  seed.delegations = [];
  seed.cards = {};
  const store = await install(page, seed);
  await openSection(page, "概览");

  const viewport = boards(page).getByTestId("wd-blueprint-viewport");
  await expect(viewport.locator("g.pele-node")).toHaveCount(5);
  await expect(boards(page).getByTestId("wd-blueprint-progress")).toContainText("0/5 完成");

  // Pick the store (the only cylinder) and mark it done.
  await viewport.locator("g.pele-node.pele-shape-cyl").click({ force: true });
  await expect(viewport).toHaveAttribute("data-selected", "db");
  await boards(page).getByTestId("wd-blueprint-status").click();
  await page.locator(".ant-select-item-option-content", { hasText: "完成" }).click();

  await expect.poll(() => store.architectures["ctx-1"]?.progress?.nodes?.db?.status).toBe("done");
  // A state mark is not a structural change: a draft waiting for review must stay valid.
  expect(store.architectures["ctx-1"]!.revision).toBe(2);
  expect(store.writes).toContain("PUT /v1/work-contexts/ctx-1/architecture/progress");
  await expect(viewport.locator("g.pele-node.gx-completed")).toHaveCount(1);
  await expect(boards(page).getByTestId("wd-blueprint-progress")).toContainText("1/5 完成");
});

test("the blueprint asks for a real architecture instead of guessing one from the backlog", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  // The seed HAS delegated work touching paths. The old map derived a skeleton from those
  // paths and presented it as the architecture; nothing declared must now mean nothing drawn.
  const seed = seededStore();
  seed.cards!["card-1"] = { ...seed.cards!["card-1"]!, observed_paths: ["internal/plugins/taskboard/ledger.go"] };
  await install(page, seed);
  await openSection(page, "概览");

  await expect(boards(page).getByTestId("wd-blueprint-viewport")).toHaveCount(0);
  const empty = boards(page).getByTestId("wd-blueprint-empty");
  await expect(empty).toContainText("还没有蓝图");
  await expect(empty.getByTestId("wd-blueprint-edit")).toBeVisible();
  // No main conversation in this seed, so there is nobody to ask and the button is not offered.
  await expect(empty.getByTestId("wd-blueprint-draw")).toHaveCount(0);
});

test("edits the architecture as a table plus flow lines and redraws the map from it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "概览");

  await boards(page).getByTestId("wd-blueprint-edit").click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toBeVisible();

  // Two nodes; the ids are prefilled by the editor, so only names are typed.
  await dialog.getByRole("button", { name: "新增节点" }).click();
  await dialog.getByRole("button", { name: "新增节点" }).click();
  const rows = dialog.locator(".ant-table-tbody tr.ant-table-row");
  await rows.nth(0).locator("input").first().fill("插件层");
  await rows.nth(1).locator("input").first().fill("存储层");
  const ids = await rows.evaluateAll((els) => els.map((el) => (el.querySelectorAll("input")[1] as HTMLInputElement).value));
  expect(ids).toHaveLength(2);

  // A flow to a node that does not exist is refused in the editor, before any request.
  const flows = dialog.getByTestId("wd-arch-edges");
  await flows.fill(`${ids[0]} -> ghost`);
  await expect(dialog.getByRole("button", { name: "保存", exact: true })).toBeDisabled();
  await flows.fill(`${ids[0]} -> ${ids[1]} : 写入`);
  await dialog.getByRole("button", { name: "保存", exact: true }).click();

  // A real PUT of the whole document, edges included, and the map redraws from what was stored.
  await expect.poll(() => store.architectures["ctx-1"]?.edges?.length ?? 0).toBe(1);
  expect(store.architectures["ctx-1"]!.edges![0]).toEqual({ from: ids[0], to: ids[1], label: "写入" });
  const viewport = boards(page).getByTestId("wd-blueprint-viewport");
  await expect(viewport.locator("g.pele-node")).toHaveCount(2);
  await expect(viewport.locator("g.pele-edge")).toHaveCount(1);
});

test("refuses an invalid architecture before it reaches the server", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "概览");
  await boards(page).getByTestId("wd-blueprint-edit").click();
  const dialog = page.getByRole("dialog");

  // A node with no name and no id is refused IN THE EDITOR. The backend would reject it too,
  // but a round trip to learn that is a worse experience than being told immediately.
  await dialog.getByRole("button", { name: "新增节点" }).click();
  await dialog.locator(".ant-table-tbody input").first().fill("");

  const before = store.writes.filter((entry) => entry.includes("/architecture")).length;
  await expect(dialog.getByRole("button", { name: "保存", exact: true })).toBeDisabled();
  await expect(dialog.getByText(/缺少名称|缺少节点 id/).first()).toBeVisible();
  // And nothing was sent: a disabled save must not fire a request.
  expect(store.writes.filter((entry) => entry.includes("/architecture")).length).toBe(before);
});

test("keeps the architecture draft when another revision was published", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "概览");
  await boards(page).getByTestId("wd-blueprint-edit").click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "新增节点" }).click();
  const draftName = dialog.locator(".ant-table-tbody input").first();
  await draftName.fill("我的架构草稿");
  store.architectures["ctx-1"] = { nodes: [], revision: 1, updated_at: NOW };
  await dialog.getByRole("button", { name: "保存", exact: true }).click();
  await expect(page.getByText("数据已被其他更改更新，请刷新后重试。")).toBeVisible();
  await expect(draftName).toHaveValue("我的架构草稿");
  expect(store.architectures["ctx-1"].revision).toBe(1);
});

test("scopes the attention inbox and jumps to the board that resolves the item", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // Give the OTHER stream its own overdue item so the two scopes differ observably
  // instead of both rendering the same single row.
  store.todos.push({
    id: "todo-2", context_id: "ctx-2", text: "对齐印尼语短句评测", status: "todo", owner: "",
    due_at: "2026-10-01T00:00:00Z", source: "human", position: 0, version: 1, created_at: NOW, updated_at: NOW,
  });
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  await expect(inbox).toBeVisible();
  // It covers every desktop by default, so the other stream's item is listed.
  await expect(inbox.getByText("对齐印尼语短句评测", { exact: true })).toBeVisible();

  // Narrowing to the open desktop hides the other stream's item.
  await inbox.locator(".ant-segmented-item", { hasText: "当前桌面" }).click();
  await expect(inbox.getByText("对齐印尼语短句评测", { exact: true })).toHaveCount(0);
  await expect(inbox.getByText("补充发布回滚 Runbook", { exact: true })).toBeVisible();

  // Clicking an item lands on the board that resolves it, not the default one:
  // the item says "tasks", which is now the delegation board.
  await inbox.getByRole("button", { name: /补充发布回滚 Runbook/ }).click();
  await expect(sections(page).locator(".ant-segmented-item-selected")).toHaveText("任务");
  // Reading the inbox is read-only: it must not silently mark the stream seen.
  expect(store.seen["ctx-1"]).toBeUndefined();
});

test("groups repeated reminders from one stream and shows dependency leverage", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // Three overdue items in the SAME stream: attention cost tracks ROWS, so they
  // must collapse into one row that says how many, not three near-identical lines.
  for (const [index, text] of ["过期项 A", "过期项 B", "过期项 C"].entries()) {
    store.todos.push({
      id: `todo-g${index}`, context_id: "ctx-1", text, status: "todo", owner: "",
      due_at: "2026-10-01T00:00:00Z", source: "human", position: index, version: 1, created_at: NOW, updated_at: NOW,
    });
  }
  // The other stream depends on ctx-1, so ctx-1 carries leverage.
  store.relations.push({ id: "rel-dep", from_id: "ctx-2", to_id: "ctx-1", kind: "depends_on", condition: "ctx-1 不交付则无法对齐", created_at: NOW });
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  await expect(inbox.getByText("共 3 条", { exact: true })).toBeVisible();
  // The collapsed titles stay readable without opening the stream.
  await expect(inbox.getByText("过期项 A", { exact: true })).toBeVisible();
  // Leverage is its own tag, so "why is this row first" is answerable at a glance.
  // It appears on every row of that stream (each row belongs to it), so the assertion
  // is deliberately scoped with .first() rather than demanding a single match.
  await expect(inbox.getByText("阻塞 1 条主线", { exact: true }).first()).toBeVisible();
});

test("a collapsed row can be ruled on entry by entry, and the row survives for the rest", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  for (const [index, text] of ["逐条 A", "逐条 B", "逐条 C"].entries()) {
    store.todos.push({
      id: `todo-e${index}`, context_id: "ctx-1", text, status: "todo", owner: "",
      due_at: "2026-10-01T00:00:00Z", source: "human", position: index, version: 1, created_at: NOW, updated_at: NOW,
    });
  }
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "共 3 条" });
  await expect(row).toBeVisible();
  // Per-entry verbs are opt-in: most rows are ruled on as a whole, so the entry plane
  // starts collapsed rather than stacking three verbs per entry into a triage list.
  await expect(row.locator(".wd-attention-entries")).toHaveCount(0);
  await row.getByRole("button", { name: "展开逐条处理（3 条）", exact: true }).click();

  const entries = row.locator(".wd-attention-entry");
  await expect(entries).toHaveCount(3);
  const target = entries.filter({ hasText: "逐条 B" });
  await target.getByRole("button", { name: "不再需要", exact: true }).click();
  // The reason rule applies at the entry level too — it is the same verbs helper, so the
  // protection against silently dropping work cannot drift between the two levels.
  const confirm = page.getByRole("button", { name: "不再需要", exact: true }).last();
  await expect(confirm).toBeDisabled();
  await page.getByPlaceholder("为什么这条不需要处理？（可撤销）").fill("这条已手工处理");
  await confirm.click();

  // The verdict is stored against THAT entry's key, not against the row.
  expect(Object.keys(store.attentionActions)).toContain("todo_overdue:ctx-1:todo-e1");
  expect(Object.keys(store.attentionActions)).not.toContain("todo_overdue:ctx-1");
  // The row SURVIVES with the entries nobody ruled on: dropping it would hide work the
  // user never decided about.
  const survivors = inbox.locator(".wd-attention-item").filter({ hasText: "共 2 条" });
  await expect(survivors).toBeVisible();
  await expect(survivors).not.toContainText("逐条 B");
  await expect(survivors).toContainText("逐条 A");
  // And the ruled-on entry stays reported, with its reason readable back.
  const deferredFold = inbox.locator(".wd-attention-deferred");
  await deferredFold.locator(".wd-fold-toggle").click();
  await expect(deferredFold.getByText("逐条 B", { exact: false })).toBeVisible();
  await expect(deferredFold.getByText("这条已手工处理", { exact: false })).toBeVisible();
});

test("free-text checkpoint entries offer no per-entry verbs, only the group", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // Two open questions: free text inside the checkpoint, so they have no stable id.
  store.contexts[0]!.checkpoint.open_questions = ["问题一", "问题二"];
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "共 2 条" }).first();
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: "展开逐条处理（2 条）", exact: true }).click();

  const entries = row.locator(".wd-attention-entry");
  await expect(entries).toHaveCount(2);
  await expect(entries.first()).toBeVisible();
  // The honest limit: these entries offer NO verbs rather than buttons that would fail,
  // and the row says why. Inventing a title-hash identity would look like a solution and
  // silently detach the verdict the moment the text is edited.
  await expect(entries.first().getByRole("button", { name: "我接手", exact: true })).toHaveCount(0);
  await expect(entries.first()).toContainText("只能整组处理");
  // The row itself is still actionable, so it is not a dead end.
  await expect(row.getByRole("button", { name: "我接手", exact: true })).toHaveCount(1);
});

test("the rail unread badge leads to the changes it counts", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openDesktop(page);

  // seededStore gives ctx-1 exactly one event and no seen watermark, so its badge
  // reads "1 条未读变动". The seed previously made "2" unexplainable from the desktop
  // because the count is unread EVENTS, while the 待我处理 board lists actionable
  // items (overdue plans / cards to review) — two different populations.
  const badge = rail(page).getByRole("button", { name: "1 条未读变动" });
  await expect(badge).toBeVisible();
  // It is a real button and NOT nested inside the card's own button; nesting buttons
  // is invalid HTML, which is precisely why the number could not be clicked before.
  await expect(rail(page).locator(".wd-rail-item .wd-rail-unread")).toHaveCount(0);

  // Collapse the card that actually explains the count.
  const focusCard = boards(page).locator(".wd-focus-card");
  await expect(focusCard).toHaveAttribute("data-folded", "false");
  // Nothing has been revealed yet, so the highlight must be OFF: the flash is a
  // response to a click, not a permanent state on the card.
  await expect(focusCard).toHaveAttribute("data-flash", "false");
  await focusCard.locator(".wd-fold-toggle").click();
  await expect(focusCard).toHaveAttribute("data-folded", "true");

  // From another board, the badge must PULL the user to Overview (not just print a
  // number) and the card must be readable there.
  await sections(page).getByText("任务", { exact: true }).click();
  await expect(sections(page).locator(".ant-segmented-item-selected")).toHaveText("任务");
  await badge.click();
  await expect(sections(page).locator(".ant-segmented-item-selected")).toHaveText("概览");
  await expect(focusCard.getByText("检查点 r3 已保存", { exact: true })).toBeVisible();
  // Reaching the right card is not enough by itself — landing on a long overview still
  // left the user hunting for WHAT changed. The reveal therefore also MARKS the card
  // for a moment, and the marker is what this asserts.
  await expect(focusCard).toHaveAttribute("data-flash", "true");

  // Clicking again while already on Overview re-reveals a card the user collapsed:
  // this is the path where nothing remounts, so the reveal has to be explicit.
  await focusCard.locator(".wd-fold-toggle").click();
  await expect(focusCard).toHaveAttribute("data-folded", "true");
  await badge.click();
  await expect(focusCard).toHaveAttribute("data-folded", "false");

  // Looking at the count is a read: it must not silently mark the stream seen.
  expect(store.seen["ctx-1"]).toBeUndefined();
});

test("an aged unread count is demoted to a quiet number instead of a red dot", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // Aging is decided by the server (unreadAgingAfter); the mock states it directly so
  // this test is about the UI's response, not about the clock.
  store.aged = ["ctx-1"];
  await openDesktop(page);

  // The accessible name changes with the styling, so a screen-reader user is told the
  // same thing the appearance says: stale, not urgent.
  const aged = rail(page).getByRole("button", { name: "1 条陈旧变动" });
  await expect(aged).toBeVisible();
  // The demanding part — the red dot — is gone...
  await expect(aged.locator(".ant-badge")).toHaveCount(0);
  // ...while the count itself survives: aging is a demotion, not a deletion.
  await expect(aged.locator(".wd-rail-unread-muted")).toHaveText("1");
  // And it still LEADS somewhere, so a stale count is never a dead end.
  await aged.click();
  await expect(sections(page).locator(".ant-segmented-item-selected")).toHaveText("概览");
});

test("keeps the attention ledger folded until asked, and reports spend against its cap", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  store.nudgesToday = 5;
  await openSection(page, "待处理");

  // Folded by default: the ledger answers an occasional question ("is my attention
  // being spent well?") and is not worth permanent screen space, so the board renders
  // exactly as it did before this feature unless the user opens it.
  const ledger = boards(page).locator(".wd-metrics");
  await expect(ledger).toHaveAttribute("data-folded", "true");
  await expect(ledger.getByText("今日提醒", { exact: true })).toHaveCount(0);

  await ledger.locator(".wd-fold-toggle").click();
  await expect(ledger).toHaveAttribute("data-folded", "false");
  // A bare count invites the wrong conclusion, so spend is always shown with its cap.
  await expect(ledger.getByText("5 / 12", { exact: true })).toBeVisible();
  await expect(ledger.getByText("每条主线上限 4 条", { exact: true })).toBeVisible();
  await expect(ledger.getByText("未读变动", { exact: true })).toBeVisible();
});

// The attention-yield ratio: finished work per decision. Two things matter and both are
// asserted here: the ratio is derived from the two counts printed beside it (so it can
// never disagree with them), and it is NOT rendered while the denominator is zero.
test("the attention ledger shows attention yield, and says so instead of 0.0x with no decisions", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");
  await boards(page).locator(".wd-metrics").locator(".wd-fold-toggle").click();
  const ledger = boards(page).locator(".wd-metrics");

  // No decisions yet today: the ratio is meaningless, and 0.0x would read as "my
  // attention produced nothing" when the truth is "nothing has been decided yet".
  await expect(ledger.getByText("注意力收益率", { exact: true })).toBeVisible();
  await expect(ledger.getByText("待有决策", { exact: true })).toBeVisible();
  await expect(ledger.getByText("0.0×", { exact: true })).toHaveCount(0);

  // One finished plan item and one recorded decision ⇒ 1.0x.
  store.todos.push({
    id: "todo-yield", context_id: "ctx-1", text: "已完成的一项", status: "done", owner: "",
    due_at: "", source: "human", position: 0, version: 1, created_at: NOW, updated_at: NOW,
  });
  store.attentionActions["todo_overdue:ctx-1"] = {
    context_id: "ctx-1", kind: "todo_overdue", verb: "claim", until_at: "", reason: "",
    actor_id: "local-operator", created_at: NOW, updated_at: NOW,
  };
  await page.reload();
  await page.waitForSelector(".godex-sider", { timeout: 10000 });
  await openSection(page, "待处理");
  await boards(page).locator(".wd-metrics").locator(".wd-fold-toggle").click();
  await expect(boards(page).locator(".wd-metrics").getByText("1.0×", { exact: true })).toBeVisible();
});

// Delegating straight from the inbox: the row is the starting point, and the human still
// supplies the acceptance criteria. This is deliberately NOT a recorded verdict — the card
// is created in the existing delegate flow (and does not start on its own), so the row must
// stay on the list instead of being marked "handled" by a delegation that may never run.
test("delegates an inbox row into the existing delegate flow without auto-running it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: "委派给 Agent", exact: true }).click();

  // The row supplies the goal; the acceptance criteria stay the human's job.
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByLabel("委派目标", { exact: true })).toHaveValue("退化可能来自解码参数");
  await expect(dialog.getByLabel("验收条件 · 每行一项", { exact: true })).toHaveValue("");

  // Submitting without acceptance criteria must be refused: a delegation with no definition
  // of done cannot be accepted or rejected later, which is the whole point of the card.
  await dialog.getByRole("button", { name: rx("委派工作") }).click();
  expect(store.writes).not.toContain("POST /v1/work-contexts/ctx-1/delegations");

  await dialog.getByLabel("验收条件 · 每行一项", { exact: true }).fill("同一评测集下对比两个解码参数");
  await dialog.getByRole("button", { name: rx("委派工作") }).click();
  await expect.poll(() => store.writes).toContain("POST /v1/work-contexts/ctx-1/delegations");
  // Creating the delegation must not start an execution — the same guarantee the delegate
  // board has, asserted on the inbox path because that is a second entry into it.
  expect(store.writes.filter((w) => w.includes("/execute"))).toHaveLength(0);

  // And the row is still there: delegating creates work, it does not settle the item.
  // Matched on the row's own <strong> title, not on button text: another row's collapsed
  // title list can contain the same words, so a role/text match resolves to two elements.
  await openSection(page, "待处理");
  await expect(
    boards(page).locator(".wd-attention-main strong").filter({ hasText: "退化可能来自解码参数" }),
  ).toHaveCount(1);
  // No verdict was recorded on the row: a delegation is work created, not a decision taken.
  expect(Object.keys(store.attentionActions)).toHaveLength(0);
});

test("snoozing a row takes it off the list without losing it, and it comes back on its own", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  // seededStore's candidate fact (ctx-1) is one actionable row; its verb buttons live
  // on that row.
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: "稍后", exact: true }).click();

  // The verb is stored against the row's group-scoped item_key — the identity the UI
  // renders — not against an index or a title.
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/attention-actions");
  expect(Object.keys(store.attentionActions)).toContain("fact_review:ctx-1");

  // It leaves the working list...
  await expect(row).toHaveCount(0);
  // ...and stays REPORTED, because a verdict that makes an item disappear is
  // indistinguishable from a bug. The deferred fold starts closed.
  const deferredFold = inbox.locator(".wd-attention-deferred");
  await expect(deferredFold).toHaveAttribute("data-folded", "true");
  await deferredFold.locator(".wd-fold-toggle").click();
  await expect(deferredFold.getByText("推迟中", { exact: true })).toBeVisible();
  // "Snoozed" alone does not say until when, so the wake time is shown.
  await expect(deferredFold.getByText("后重新出现", { exact: false })).toBeVisible();
  // Ruling on a row is not reading the stream, so the unread badge must not move.
  await expect(rail(page).getByRole("button", { name: "1 条未读变动" })).toBeVisible();

  // Undo restores it: the verdict was recorded, not merely hidden.
  await deferredFold.getByRole("button", { name: "撤销", exact: true }).click();
  await expect(row).toBeVisible();
});

// The explicit snooze windows. The plain "稍后" button keeps the server's default (one click,
// unchanged), and this asserts the OTHER path: picking a window sends an until_at, and the
// recorded wake time matches the chosen window rather than the default.
test("a snooze can take an explicit window instead of the 3-day default", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await expect(row).toBeVisible();

  // The choice is behind a caret so the common case stays one click.
  const before = Date.now();
  await row.getByRole("button", { name: "选择推迟时长", exact: true }).click();
  await page.getByText("下周", { exact: true }).click();

  const stored = store.attentionActions["fact_review:ctx-1"]!;
  expect(stored.verb).toBe("snooze");
  // The request carried an explicit wake time...
  expect(stored.until_at).not.toBe("");
  // ...and it is the chosen window (~7 days), not the 3-day default — which is the whole
  // point of the feature: a window the user picked must survive to what is recorded.
  const wake = Date.parse(stored.until_at);
  const daysOut = (wake - before) / (24 * 3600 * 1000);
  expect(daysOut).toBeGreaterThan(6);
  expect(daysOut).toBeLessThan(8);
});

test("a snooze is one decision, not a change, and claiming keeps the row listed", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await row.getByRole("button", { name: "我接手", exact: true }).click();

  // A claim is the OPPOSITE of deferral: it is work the user just took on, so the row
  // stays on the list and says so instead of vanishing when it was picked up.
  const claimed = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await expect(claimed).toBeVisible();
  await expect(claimed.locator(".wd-attention-claimed")).toHaveText("已接手");
  await expect(inbox.locator(".wd-attention-deferred")).toHaveCount(0);

  // The recorded verdict is a human decision, so it counts in the ledger denomindaor.
  await boards(page).locator(".wd-metrics").locator(".wd-fold-toggle").click();
  await expect(boards(page).locator(".wd-metrics").getByText("今日决策", { exact: true })).toBeVisible();
});

test("dismissing a row needs a recorded reason before it can be confirmed", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "待处理");

  const inbox = boards(page).locator(".wd-attention");
  const row = inbox.locator(".wd-attention-item").filter({ hasText: "退化可能来自解码参数" });
  await row.getByRole("button", { name: "不再需要", exact: true }).click();

  // Dismiss hides a whole GROUP of work, so an empty reason must not be recordable:
  // without one the verdict is indistinguishable from losing the work, and undo has
  // nothing to explain. The confirm button stays disabled until something is typed.
  const confirm = page.getByRole("button", { name: "不再需要", exact: true }).last();
  await expect(confirm).toBeDisabled();
  await page.getByPlaceholder("为什么这条不需要处理？（可撤销）").fill("已手工验证，无需再跟");
  await expect(confirm).toBeEnabled();
  await confirm.click();

  // Nothing was recorded until the reason existed.
  expect(store.attentionActions["fact_review:ctx-1"]?.reason).toBe("已手工验证，无需再跟");
  await expect(row).toHaveCount(0);
  const deferredFold = inbox.locator(".wd-attention-deferred");
  await deferredFold.locator(".wd-fold-toggle").click();
  await expect(deferredFold.getByText("已忽略", { exact: true })).toBeVisible();
  // The reason is readable back, which is what makes the verdict auditable.
  await expect(deferredFold.getByText("已手工验证，无需再跟", { exact: false })).toBeVisible();
});

test("selecting another desktop in the rail swaps the boards to it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "资料");
  // ctx-1 has the linked conversation.
  await expect(boards(page).getByText("短句回归排查", { exact: true })).toBeVisible();

  await selectDesktop(page, "模型效果 · 对齐与更新");
  // ctx-2 has none, so the board must switch rather than keep showing ctx-1's.
  await expect(boards(page).getByText("短句回归排查", { exact: true })).toHaveCount(0);
  await expect(boards(page).getByText("还没有关联对话", { exact: true })).toBeVisible();
  // Switching desktops is a read: nothing was written or unlinked by looking.
  expect(store.writes.filter((entry) => entry.startsWith("DELETE"))).toEqual([]);
});

test("links an existing conversation to the stream without moving it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "资料");

  await boards(page).getByRole("button", { name: rx("关联已有会话") }).click();
  const dialog = page.getByRole("dialog");
  // Only unlinked conversations are offered, so the already-linked one is absent.
  await dialog.getByRole("combobox", { name: rx("选择已有对话") }).click();
  await expect(page.locator(".ant-select-item-option-content", { hasText: "wc-session-1" })).toHaveCount(0);
  await page.locator(".ant-select-item-option-content", { hasText: "历史排查对话" }).click();
  await dialog.getByRole("button", { name: rx("关联已有会话") }).click();

  await expect(boards(page).getByText("历史排查对话", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/sessions");
  expect(store.sessions["ctx-1"]!.some((link) => link.session_id === "wc-session-9")).toBe(true);
  // Linking never moves or deletes the conversation itself.
  expect(store.writes.some((entry) => entry.startsWith("DELETE"))).toBe(false);
});

test("recalls facts by scope, reviews a candidate and submits a memory candidate", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "知识");
  await expect(boards(page).getByText("退化可能来自解码参数", { exact: true })).toBeVisible();
  // The related stream's fact is out of scope until the scope widens.
  await expect(boards(page).getByText("r12 整体改善但短句回归", { exact: true })).toHaveCount(0);

  await boards(page).getByRole("combobox", { name: "检索范围", exact: true }).click();
  await page.getByText("当前及直接关联", { exact: true }).click();
  await expect(boards(page).getByText("r12 整体改善但短句回归", { exact: true })).toBeVisible();

  await boards(page).getByRole("textbox", { name: "搜索结论、关键词或历史线索", exact: true }).fill("参数");
  await expect(boards(page).locator(".wd-knowledge")).toHaveCount(1);

  // Rows collapse to their title by default, so the review actions are one click
  // away: they live in the body with the content they act on.
  const card = boards(page).locator(".wd-knowledge").first();
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.getByRole("button", { name: rx("确认") })).toHaveCount(0);
  await card.locator(".wd-knowledge-head").click();
  await expect(card).toHaveAttribute("data-expanded", "true");

  await boards(page).getByRole("button", { name: rx("确认") }).click();
  await expect(boards(page).locator(".wd-knowledge").getByText("已确认", { exact: true })).toBeVisible();
  expect(store.writes).toContain("PATCH /v1/work-contexts/ctx-1/facts/fact-1");

  // Durable memory is only touched through the candidate inbox, as an explicit action.
  await boards(page).getByRole("button", { name: rx("提交记忆候选") }).click();
  await expect(page.getByText("已在记忆候选箱", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/facts/fact-1/memory-candidate");
});

test("groups knowledge by blueprint area and rules on several entries at once", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.architectures = { "ctx-1": blueprintDoc() };
  const base = seed.facts![0]!;
  // What an agent writes as it works: observed, never confirmed by anyone. The server files
  // each under the blueprint node it is about.
  seed.facts = [
    { ...base, id: "n1", title: "会话调度入口", content: "一轮对话从 runner.Run 进入，先取会话锁", status: "observed", area: "core" },
    { ...base, id: "n2", title: "调度重试", content: "失败的轮次最多重试两次", status: "observed", area: "core" },
    { ...base, id: "n3", title: "迁移顺序", content: "迁移按 schemaVersion 顺序执行", status: "observed", area: "db" },
    { ...base, id: "n4", title: "提交规范", content: "提交信息用英文", status: "confirmed", verified_at: NOW },
  ] as typeof seed.facts;
  const store = await install(page, seed);
  await openSection(page, "知识");

  const list = boards(page).getByTestId("wd-knowledge-list");
  // Observed entries are IN USE, not waiting: nobody has to approve them before agents get them.
  await expect(list.locator(".ant-segmented-item-selected")).toContainText("在用 4");
  // The list reads without opening rows: each shows the first line of what was learned.
  await expect(list.getByText("一轮对话从 runner.Run 进入，先取会话锁")).toBeVisible();
  // Grouped under blueprint nodes, in blueprint order, with the unfiled ones last.
  await expect(list.locator(".wd-knowledge-group-head")).toHaveText([/会话运行时\s*2/, /存储\s*1/, /未归板块\s*1/]);

  // Narrow to one area.
  await boards(page).getByTestId("wd-knowledge-area").click();
  await page.locator(".ant-select-item-option-content", { hasText: "会话运行时" }).click();
  await expect(list.locator(".wd-knowledge")).toHaveCount(2);

  // Confirm both in one go: select the group, one click, one message.
  await list.getByRole("button", { name: "全选", exact: true }).click();
  const bulk = boards(page).getByTestId("wd-knowledge-bulk");
  await expect(bulk).toContainText("已选 2 条");
  await bulk.getByRole("button", { name: rx("确认") }).click();
  await expect.poll(() => store.facts.filter((fact) => fact.status === "confirmed").length).toBe(3);
  await expect(page.getByText("已处理 2 条", { exact: true })).toBeVisible();
  await expect(bulk).toHaveCount(0);
});

test("edits, freezes and restores a desk memory from its revision history", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  const revisions: Array<Record<string, unknown>> = [];
  await page.route("**/api/v1/work-contexts/ctx-1/memory/verifications", (route) => route.fulfill({ json: revisions }));
  await page.route("**/api/v1/work-contexts/ctx-1/facts/fact-1/curation", async (route) => {
    const request = route.request().postDataJSON();
    const fact = store.facts.find((item) => item.id === "fact-1")!;
    expect(request.if_version).toBe(fact.version);
    const before = { ...fact };
    if (request.undo) {
      Object.assign(fact, { content: "原始内容", version: fact.version + 1, frozen: false });
    } else {
      expect(request.frozen).toBe(true);
      expect(request.reason).toBe("复核录音");
      Object.assign(fact, { content: request.content, version: fact.version + 1, frozen: true, status: "observed" });
    }
    revisions.unshift({ id: `audit-${fact.version}`, actor_id: "operator", created_at: NOW, entries: [
      { action: "human_edit", reason: request.reason, changes: [{ before, after: { ...fact } }] },
    ] });
    await route.fulfill({ json: fact });
  });
  await openSection(page, "知识");
  const card = boards(page).locator(".wd-knowledge").filter({ hasText: "退化可能来自解码参数" });
  await card.locator(".wd-knowledge-head").click();
  await card.getByRole("button", { name: "编辑记忆", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "编辑记忆" });
  await dialog.getByRole("textbox", { name: "记忆正文" }).fill("已人工更正的内容");
  await dialog.getByRole("textbox", { name: "修改原因" }).fill("复核录音");
  await dialog.getByRole("button", { name: rx("保存") }).click();
  await expect(card.getByText("已冻结", { exact: true })).toBeVisible();
  await expect(card.getByText("已人工更正的内容", { exact: true })).toBeVisible();
  await card.getByRole("button", { name: "撤销上次人工修改" }).click();
  await expect(card.getByText("已冻结", { exact: true })).toHaveCount(0);
  await expect(card.getByText("原始内容", { exact: true })).toBeVisible();
});

test("explores a desk memory graph and opens the relationship evidence", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  const focus = { id: "client", name: "Client", kind: "module", active: true, evidence: [] };
  const alternate = { ...focus, id: "client-prod" };
  const neighbor = { id: "transport", name: "Transport", kind: "module", active: true, evidence: [] };
  await page.route(/\/api\/v1\/work-contexts\/ctx-1\/memory\/concepts\?/, (route) => route.fulfill({
    json: { items: [{ name: "Client", recent_fact_count: new URL(route.request().url()).searchParams.get("weight") === "recent" ? 1 : 0, variants: [
      { id: focus.id, kind: "module", applicability: "test", active: true },
      { id: alternate.id, kind: "module", applicability: "prod", active: true },
    ], evidence: [
      { fact_id: "fact-1", fact_version: 1, current: true, source: "report://test" },
      { fact_id: "fact-prod", fact_version: 2, current: true, source: "report://prod" },
      { fact_id: "fact-extra", fact_version: 1, current: true, source: "report://extra" },
    ] }], total: 1 },
  }));
  await page.route("**/api/v1/work-contexts/ctx-1/memory/entities/client/neighbors", (route) => route.fulfill({ json: {
    focus, neighbors: [neighbor],
    relations: [{ id: "r1", from_id: "client", to_id: "transport", kind: "part_of", fact_id: "fact-1", active: true }],
  } }));
  await page.route("**/api/v1/work-contexts/ctx-1/memory/entities/client-prod/neighbors", (route) => route.fulfill({ json: {
    focus: alternate, neighbors: [], relations: [],
  } }));
  await openSection(page, "知识");
  const board = boards(page);
  await board.getByText("概念与证据关系", { exact: true }).click();
  const word = board.getByRole("button", { name: "Client", exact: true });
  await expect(word).toHaveCount(1);
  await expect(word).toHaveCSS("font-size", "16px");
  await expect(word).toHaveAttribute("title", "3 条有效事实");
  await board.getByText("近 30 天变化", { exact: true }).click();
  await expect(word).toHaveCSS("font-size", "14px");
  await expect(word).toHaveAttribute("title", "近 30 天新增或修改了 1 条有效事实");
  await board.getByText("有效事实", { exact: true }).click();
  await expect(word).toHaveCSS("font-size", "16px");
  await word.click();
  await expect(board.getByRole("button", { name: /report:\/\/test/ })).toBeVisible();
  await expect(board.getByRole("button", { name: /report:\/\/prod/ })).toBeVisible();
  const scope = board.getByRole("combobox", { name: "关系图的实体范围" });
  await scope.click();
  await page.getByRole("option", { name: "module · prod" }).click();
  await expect(board.getByText("这个实体暂无已核实的关系")).toBeVisible();
  await scope.click();
  await page.getByRole("option", { name: "module · test" }).click();
  await expect(board.locator("canvas")).toBeVisible();
  await expect(board.getByText("Client → Transport", { exact: true })).toBeVisible();
  await board.getByRole("button", { name: rx("支持事实") }).click();
  await expect(board.locator(".wd-knowledge")).toHaveCount(1);
  await expect(board.locator(".wd-knowledge").getByText("退化可能来自解码参数", { exact: true })).toBeVisible();
});

test("renders knowledge as markdown and collapses entries to their title until opened", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // A long entry: a heading plus a list. The title and the excerpt both contain
  // real newlines, which used to collapse into one run-on line.
  const body = ["# 根因分析", "- 固定解码参数", "- 单变量对比", "- 复核短句集合", "- 检查后处理", "- 复跑 r12 基线"].join("\n");
  store.facts[0]!.content = body;
  store.facts[0]!.title = "退化可能来自解码参数\n（待复核）";
  store.facts[0]!.source_excerpt = "9.1% → 10.2%\n短句 8.4% → 9.6%";
  await openSection(page, "知识");

  const card = boards(page).locator(".wd-knowledge").first();
  await expect(card).toBeVisible();

  // (1) Collapsed by default: the title row is the whole card. Asserting the
  //     *absence* of the rendered body (not just "the card exists") is what makes
  //     this fail if the collapse is dropped.
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.getByText("退化可能来自解码参数", { exact: false })).toBeVisible();
  await expect(card.locator("li")).toHaveCount(0);
  await expect(card.locator("h1")).toHaveCount(0);
  // The scope detail is part of the body, so it is hidden too.
  await expect(card.getByText("适用范围", { exact: false })).toHaveCount(0);
  // A collapsed row must still show its review state, or a candidate that needs a
  // decision would look identical to a confirmed fact.
  await expect(card.getByText("待审核", { exact: true })).toBeVisible();

  // (2) The head is the toggle, and it advertises its state.
  const head = card.locator(".wd-knowledge-head");
  await expect(head).toHaveAttribute("aria-expanded", "false");
  await head.click();
  await expect(card).toHaveAttribute("data-expanded", "true");
  await expect(head).toHaveAttribute("aria-expanded", "true");

  // (3) Opening reveals the markdown body (the heading becomes a heading element)
  //     and brings the details back.
  await expect(card.locator("li")).toHaveCount(5);
  await expect(card.locator("h1")).toHaveText("根因分析");
  await expect(card.getByText("复跑 r12 基线", { exact: true })).toBeVisible();
  await expect(card.getByText("适用范围", { exact: false })).toBeVisible();

  // (4) Line breaks survive in the title and the evidence excerpt. Compared as
  //     computed style: textContent keeps the \n either way, so only white-space
  //     distinguishes "preserved" from "collapsed into one line".
  await expect(card.locator(".wd-knowledge-title").first()).toHaveCSS("white-space", "pre-wrap");
  const excerpt = card.locator(".ant-typography.whitespace-pre-wrap").first();
  await expect(excerpt).toHaveCSS("white-space", "pre-wrap");
  await expect(excerpt).toContainText("短句 8.4% → 9.6%");

  // (5) And it collapses back to the title row.
  await head.click();
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.locator("li")).toHaveCount(0);
});

test("delegates to a real card without auto-running it, then executes and reviews on demand", async ({ page }, info) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openSection(page, "任务");
  // The package lives inside the fold now, so the review flow starts by opening the card.
  const seeded = await expandDelegation(page, "补充发布回滚 Runbook");
  await expect(seeded.getByText("能从部署记录定位回滚目标", { exact: true })).toBeVisible();

  await boards(page).getByRole("button", { name: rx("委派工作") }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("委派目标", { exact: true }).fill("隔离模型与参数影响");
  await dialog.getByLabel("验收条件 · 每行一项", { exact: true }).fill("同一评测集与权重\n附命令与参数 hash");
  await dialog.getByRole("button", { name: rx("委派工作") }).click();
  await expect(boards(page).getByText("隔离模型与参数影响", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/delegations");
  // Creating a delegation must NOT start an execution.
  expect(store.writes).not.toContain("POST /v1/taskboard/cards/card-2/execute");
  expect(store.cards["card-2"]!.status).toBe("in_review");

  // Manual acceptance reuses the board's own patch semantics. The card is opened
  // first on purpose: accepting means the evidence was read, and that is what is folded.
  const created = await expandDelegation(page, "隔离模型与参数影响");
  await created.getByRole("button", { name: rx("验收通过") }).click();
  await expect.poll(() => store.cards["card-2"]!.status).toBe("done");
  expect(store.writes).toContain("PATCH /v1/taskboard/cards/card-2");

  // Manual dispatch of the seeded, still-running card.
  const running = await expandDelegation(page, "补充发布回滚 Runbook");
  await running.getByRole("button", { name: rx("派发执行") }).first().click();
  await expect.poll(() => store.cards["card-1"]!.status).toBe("in_progress");
  expect(store.writes).toContain("POST /v1/taskboard/cards/card-1/execute");
  await page.screenshot({ path: `../../.godex/tmp/work-desktop-delegation-${info.project.name}.png`, fullPage: true });
});

test("shows an acceptance package with evidence, and keeps claims apart from proof", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // A finished run that reported what it touched, with one evidenced criterion and
  // one that is only ticked — the distinction the panel exists to make.
  store.cards["card-1"] = {
    ...store.cards["card-1"]!,
    checklist: [
      { text: "能从部署记录定位回滚目标", done: true, evidence: "go test ./internal/plugins/taskboard/... ok" },
      { text: "写明灰度回滚窗口", done: true },
    ],
    observed_paths: ["internal/plugins/taskboard"],
    touched_paths: ["internal/plugins/taskboard", "internal/services/backend"],
    research: { open_questions: ["灰度窗口是否需要人工确认"] },
    merge_report: { conflicts: [{ path: "internal/services/backend", other_card: "card-9", other_title: "并发卡" }] },
    executions: [{ summary: "补齐回滚路径并跑通看板用例" }],
  };
  await openSection(page, "任务");
  const card = await expandDelegation(page, "补充发布回滚 Runbook");

  // What was done, from the run itself rather than the frozen brief.
  await expect(card.getByText("补齐回滚路径并跑通看板用例", { exact: true })).toBeVisible();
  // How it was verified: the recorded evidence is shown as evidence.
  await expect(card.getByText(/go test .\/internal\/plugins\/taskboard/)).toBeVisible();
  // Honesty rule: the ticked-but-unevidenced criterion is called out rather than
  // left looking identical to the verified one.
  await expect(card.getByText("（未附证据）", { exact: true })).toBeVisible();
  // Observed (gate 3) and declared (gate 1) paths stay apart, and the overlap is not
  // listed twice.
  await expect(card.getByText("实际改动路径（运行上报）", { exact: true })).toBeVisible();
  await expect(card.getByText("声明改动路径（未验证）", { exact: true })).toBeVisible();
  await expect(card.getByText("internal/plugins/taskboard", { exact: true })).toHaveCount(1);
  // Still-open points and cross-card conflicts are surfaced, not buried.
  await expect(card.getByText("灰度窗口是否需要人工确认", { exact: true })).toBeVisible();
  await expect(card.getByText("跨卡路径冲突，需你裁定", { exact: true })).toBeVisible();
});

test("keeps a delegated card folded until asked, and never renders the frozen pack", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  // A lead-agent card carries a whole acceptance package, so several expanded cards
  // are unreadable in the dock. The pack is the FROZEN delegation snapshot: a JSON
  // document measured at tens of thousands of characters in real data, and rendering
  // it as the acceptance fallback is what once made a single card taller than the
  // viewport. Both facts are pinned here because both are easy to regress.
  store.delegations[0]!.pack = '{"input":{"title":"冻结快照","acceptance":["PROBE_PACK_MARKER"]}}';
  store.cards["card-1"] = { ...store.cards["card-1"]!, checklist: [] };
  await openSection(page, "任务");

  const card = boards(page).locator(".wd-task").filter({ hasText: "补充发布回滚 Runbook" }).first();
  await expect(card).toBeVisible();
  // Collapsed on arrival, and only the title row is shown.
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.locator(".wd-task-head")).toHaveAttribute("aria-expanded", "false");
  // The status tag stays readable while folded: a card awaiting review must not look
  // identical to one still running.
  await expect(card.getByText("待验收", { exact: true })).toBeVisible();
  // The frozen snapshot is NEVER body text, folded or not.
  await expect(card).not.toContainText("PROBE_PACK_MARKER");
  await expect(card.locator(".wd-accept")).toHaveCount(0);

  // Opening reveals the package; the pack still stays out of it.
  await card.locator(".wd-task-head").click();
  await expect(card).toHaveAttribute("data-expanded", "true");
  // This card has an empty checklist and no run summary, so the panel has nothing
  // structured to show and says so in ONE line. That line is the point of the fix:
  // the fallback used to be the frozen pack, so this exact spot rendered tens of
  // thousands of characters of JSON.
  await expect(card.getByText("暂无内容", { exact: true })).toBeVisible();
  await expect(card).not.toContainText("PROBE_PACK_MARKER");

  // And it folds back to the title row.
  await card.locator(".wd-task-head").click();
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.locator(".wd-accept")).toHaveCount(0);
});

test("says outright when a card has nothing checkable", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  // The seeded card has one criterion, unticked and unevidenced: accepting it would be
  // accepting a claim, so the panel must say so instead of implying verification.
  await openSection(page, "任务");
  const card = await expandDelegation(page, "补充发布回滚 Runbook");
  await expect(card.getByText("没有可核验的证据", { exact: true })).toBeVisible();
});

test("archives to read-only and surfaces write conflicts", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  await openDesktop(page);

  // Archive is a server write; the desktop then goes read-only until restored.
  page.once("dialog", (dialog) => void dialog.accept());
  await boards(page).getByRole("button", { name: rx("归档主线") }).click();
  await expect.poll(() => store.contexts[0]!.status).toBe("archived");
  await expect(boards(page).getByText("主线已归档，只读。先恢复再编辑。", { exact: true })).toBeVisible();
  // Read-only is enforced on the in-place editors too, not only on the buttons.
  await expect(boards(page).getByRole("button", { name: "编辑标题", exact: true })).toBeDisabled();

  await boards(page).getByRole("button", { name: rx("恢复主线") }).click();
  await expect.poll(() => store.contexts[0]!.status).toBe("active");
  await expect(boards(page).getByRole("button", { name: "编辑标题", exact: true })).toBeEnabled();

  // A 409 is reported as a conflict, not as a silent success or a generic error.
  store.failNextPatch = true;
  await boards(page).getByRole("button", { name: rx("暂停") }).click();
  await expect(page.getByText("数据已被其他更改更新，请刷新后重试。", { exact: true })).toBeVisible();
});

test("honours the English locale in the desktop view", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  await page.route("**/api/providers", (route) => route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ providers: [] }) }));
  await page.addInitScript(() => localStorage.setItem("godex:web:locale", "en"));
  await openDesktop(page);
  // The desktop's own surfaces are localized: the board switch and the work-memory hint.
  await expect(sections(page).getByText("Overview", { exact: true })).toBeVisible();
  await expect(sections(page).getByText("Needs me", { exact: true })).toBeVisible();
  await expect(page.getByRole("note", { name: /AI maintenance/ })).toBeVisible();
});

// A long conversation must scroll inside the centre column, with the composer
// reachable. This was a real bug when the desktop owned its own page: the column
// grew to its content height and was clipped, so the feed never scrolled and the
// input sat outside the viewport.
test("scrolls a long conversation and keeps the composer in view", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  // A real conversation, opened through the desktop view (the fused path).
  await openDesktopRail(page, "/chat/web/wc-topic-1");
  const feed = page.locator(".chat-v2-center-wrap .chat-feed").first();
  await expect(feed).toBeVisible();

  // The 40-message history must overflow its scroll container.
  const { client, scroll } = await feed.evaluate((el) => ({ client: el.clientHeight, scroll: el.scrollHeight }));
  expect(scroll).toBeGreaterThan(client);

  // And the last message must be reachable by scrolling the feed itself.
  await feed.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await expect(page.getByText("消息 40", { exact: true })).toBeInViewport();

  // The composer stays on screen without scrolling the page.
  await expect(page.locator(".chat-v2-center-wrap .chat-composer").first()).toBeInViewport();
});

// The dock is much narrower than the retired standalone desktop page, so the attention
// rows have to STACK there instead of squeezing the title into a sliver. The rules that
// did this once targeted `.wd-sidebar`, a class no component has rendered since the
// desktop was fused into the chat, so at dock width the row kept its single-line layout
// and the title was squeezed flat. These assertions pin the GEOMETRY rather than the
// mechanism, so swapping "wrap the flex line" for "stack the tiers as a column" cannot
// quietly drop the guarantee the test exists for.
test("the dock's attention list stacks its rows instead of squeezing the title", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  store.todos.push({
    id: "todo-wrap-1", context_id: "ctx-1", text: "补齐离线评测脚本并固定权重对比参数以便复现结论", status: "todo", owner: "",
    due_at: "2026-10-01T00:00:00Z", source: "human", position: 0, version: 1, created_at: NOW, updated_at: NOW,
  });
  await openSection(page, "待处理");

  const row = boards(page).locator(".wd-attention-item").first();
  await expect(row).toBeVisible();
  const shape = await row.evaluate((el) => {
    const main = el.querySelector(".wd-attention-main") as HTMLElement | null;
    const rowBox = el.getBoundingClientRect();
    const mainBox = main?.getBoundingClientRect();
    return {
      // Either wrapping the flex line or stacking as a column satisfies "the title is not
      // squeezed onto the remainder of a line shared with tags and buttons".
      stacks: getComputedStyle(el).flexWrap === "wrap" || getComputedStyle(el).flexDirection === "column",
      rowWidth: rowBox.width,
      mainWidth: mainBox?.width ?? -1,
      rowHeight: rowBox.height,
    };
  });
  expect(shape.stacks).toBe(true);
  // The title owns a full line: a bare `flex: 1` would let the tag row push it down to
  // whatever is left, which is exactly how the row became unreadable in the dock.
  expect(shape.mainWidth).toBeGreaterThanOrEqual(shape.rowWidth * 0.9);
});

// The turn-tail "Changed files" card must be COLLAPSED by default: it appears under every
// finished turn, so an expanded per-file list on each of them turns the feed into a
// changelog the reader has to scroll past. The summary (count + +/- stats) stays visible,
// because collapsing should hide detail, not information.
test("the Changed files card is collapsed until asked, and keeps its summary visible", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  // Line counts come from a batched read; without it the card would show a spinner and
  // the assertion below could pass for the wrong reason.
  await page.route("**/api/git/diff-stats**", (route) =>
    route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ repo: true, files: [{ path: "src/features/chat/Foo.tsx", added: 12, deleted: 3 }] }),
    }),
  );
  await openDesktopRail(page, "/chat/web/wc-topic-1");

  const card = page.locator(".changes-card").first();
  await expect(card).toBeVisible();
  // Collapsed on arrival, with the header saying what is inside.
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.locator(".changes-card-header")).toContainText("Changed files");
  await expect(card.locator(".changes-card-list")).toHaveCount(0);
  // The summary numbers are the reason it is worth a glance while folded.
  await expect(card.locator(".changes-card-header")).toContainText("1");

  // Expanding reveals the changed path...
  await card.locator(".changes-card-header").click();
  await expect(card).toHaveAttribute("data-expanded", "true");
  await expect(card.locator(".changes-card-list")).toBeVisible();
  await expect(card.getByText("src/features/chat/Foo.tsx")).toBeVisible();

  // ...and the header toggles it shut again.
  await card.locator(".changes-card-header").click();
  await expect(card).toHaveAttribute("data-expanded", "false");
  await expect(card.locator(".changes-card-list")).toHaveCount(0);
});

// Reported symptom: "在对话完成时，turn 了结果之后，又出现两个 work_context 的工具调用，
// 然后输出新的 turn，我本轮对话预期的 turn 就被折叠了". Two causes, both asserted here:
// the ledger calls rendered as extra tool rows after the answer, and the short wrap-up line
// after them took the answer slot — which folded the actual report into the collapsed
// process summary, so the turn the user was reading looked like it had collapsed.
// Uses an exact message sequence because the bug only appears in this shape.
test("a finished turn keeps its report visible when ledger calls follow it", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const store = await install(page, seededStore());
  const REPORT = "REPORTBODY".repeat(40); // long and unique: must stay visible
  const WRAP_UP = "WRAPUPLINE-无新请求";
  store.chatMessages = [
    { id: "m-1", role: "user", content: [{ type: "text", text: "do it" }], created_at: NOW },
    { id: "m-2", role: "assistant", content: [
      { type: "text", text: "preamble before the work" },
      { type: "tool_use", id: "tu-bash", name: "bash", input: { command: "ls" } },
    ], created_at: NOW },
    { id: "m-3", role: "user", content: [{ type: "tool_result", tool_use_id: "tu-bash", content: "ok" }], created_at: NOW },
    { id: "m-4", role: "assistant", content: [
      { type: "text", text: REPORT },
      { type: "tool_use", id: "tu-cp", name: "work_context", input: { action: "checkpoint" } },
    ], created_at: NOW },
    { id: "m-5", role: "user", content: [{ type: "tool_result", tool_use_id: "tu-cp", content: "ok" }], created_at: NOW },
    { id: "m-6", role: "assistant", content: [
      { type: "tool_use", id: "tu-ack", name: "work_context", input: { action: "ack" } },
    ], created_at: NOW },
    { id: "m-7", role: "user", content: [{ type: "tool_result", tool_use_id: "tu-ack", content: "ok" }], created_at: NOW },
    { id: "m-8", role: "assistant", content: [{ type: "text", text: WRAP_UP }], created_at: NOW },
  ];
  await openDesktopRail(page, "/chat/web/wc-topic-1");

  const turn = page.locator(".chat-feed-v2-turn").first();
  await expect(turn).toBeVisible();
  // The report is VISIBLE. The process body is not rendered while collapsed, so a report
  // folded into it would simply not be visible — which is the reported symptom.
  await expect(page.getByText(REPORT, { exact: false })).toBeVisible();
  // The wrap-up line stays visible too: it is a real message, so it must not be hidden.
  await expect(page.getByText(WRAP_UP, { exact: false })).toBeVisible();
  // And the ledger bookkeeping calls are not rendered as tool rows.
  await expect(turn).not.toContainText("work_context");
});

test("organizes desktop memory manually, skips unchanged input and keeps full rescan explicit", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  let state = { source_seq: 2, processed_seq: 2, summary: "已整理的参考摘要", enabled: true, interval_seconds: 21600, next_run_at: NOW, status: "completed", run_id: "", rescan_cursor: -1 };
  const organizes: boolean[] = [];
  const schedules: unknown[] = [];
  await page.route("**/api/v1/work-contexts/ctx-1/memory", async (route) => {
    if (route.request().method() === "PATCH") {
      schedules.push(route.request().postDataJSON());
      state = { ...state, ...route.request().postDataJSON() };
    }
    await route.fulfill({ json: state });
  });
  await page.route("**/api/v1/work-contexts/ctx-1/memory/runs", async (route) => route.fulfill({ json: [] }));
  await page.route("**/api/v1/work-contexts/ctx-1/organize", async (route) => {
    const force = route.request().postDataJSON().force as boolean;
    organizes.push(force);
    await route.fulfill({ json: force ? { queued: true, status: "running", job_id: "forced" } : { queued: false, status: "completed", reason: "unchanged" } });
  });
  await openSection(page, "知识");
  const panel = boards(page).locator(".ant-card").filter({ has: page.getByText("记忆整理", { exact: true }) }).first();
  await expect(panel.getByText("已整理的参考摘要", { exact: true })).toBeVisible();
  // State polling and rendering must not invoke the model-facing organize route.
  expect(organizes).toEqual([]);
  await panel.getByRole("button", { name: /^整\s*理$/ }).click();
  await expect(page.getByText("没有新增变化，已跳过整理", { exact: true })).toBeVisible();
  expect(organizes).toEqual([false]);
  await panel.getByRole("button", { name: rx("重新整理全部") }).click();
  await expect.poll(() => organizes).toEqual([false, true]);
  await panel.getByRole("switch", { name: "定时整理" }).click();
  await expect.poll(() => schedules).toEqual([{ enabled: false, interval_seconds: 21600 }]);
  await expect(panel.getByRole("switch", { name: "定时整理" })).not.toBeChecked();
});

test("requires original source evidence before confirming a Dream proposal", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.facts = [{ ...seed.facts![0], source: "dream://derived-run", provenance: "derived", observed_at: NOW }];
  const store = await install(page, seed);
  let review: Record<string, unknown> | undefined;
  await page.route("**/api/v1/work-contexts/ctx-1/facts/fact-1", async (route) => {
    review = route.request().postDataJSON();
    store.facts[0] = { ...store.facts[0], ...review, version: 2 } as Fact;
    await route.fulfill({ json: store.facts[0] });
  });
  await openSection(page, "知识");
  const card = boards(page).locator(".wd-knowledge").first();
  await card.locator(".wd-knowledge-head").click();
  await card.getByRole("button", { name: rx("确认") }).click();
  const dialog = page.getByRole("dialog", { name: "补充核验依据" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByLabel("来源", { exact: true })).toHaveValue("");
  expect(review).toBeUndefined();
  await dialog.getByLabel("来源", { exact: true }).fill("report://human/verified");
  await dialog.getByRole("button", { name: /^(确\s*定|OK)$/ }).click();
  await expect.poll(() => review?.source).toBe("report://human/verified");
  expect(review?.observed_at).toBe("2026-10-30T09:00:00.000Z");
});

test("shows skipped cross-scope proposals without treating organization as failed", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  const rejectedTitle = "不应扩大范围的合并建议";
  await page.route("**/api/v1/work-contexts/ctx-1/memory", (route) => route.fulfill({ json: {
    source_seq: 48, processed_seq: 48, summary: "其他合法整理结果已保留", enabled: true,
    interval_seconds: 21600, next_run_at: NOW, status: "completed", run_id: "", rescan_cursor: -1,
  } }));
  await page.route("**/api/v1/work-contexts/ctx-1/memory/runs", (route) => route.fulfill({ json: [{
    id: "partial-result", status: "completed", created_at: NOW,
    result: { summary: "其他合法整理结果已保留", candidates: [], skipped_candidates: [
      { title: rejectedTitle, content: "跨范围建议不作为知识保存", source_fact_ids: ["fact-1", "fact-2"], reason: "mixed_applicability" },
    ] },
  }] }));
  await openSection(page, "知识");
  const panel = boards(page).locator(".ant-card").filter({ has: page.getByText("记忆整理", { exact: true }) }).first();
  await panel.getByText("整理记录", { exact: true }).click();
  await expect(panel.getByText("已整理（部分建议未采纳）", { exact: true })).toBeVisible();
  await expect(panel.getByText(rejectedTitle, { exact: true })).toBeVisible();
  await expect(panel.getByText("该建议引用了不同适用范围的记录，未保存为知识。原记录保留，可按范围分别提炼。", { exact: true })).toBeVisible();
  await expect(boards(page).locator(".wd-knowledge").filter({ hasText: rejectedTitle })).toHaveCount(0);
});

test("resolves one memory conflict group and keeps archived evidence accessible", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  const original = { ...seed.facts![0], status: "observed" };
  const archived = { ...original, id: "archived-1", title: "保留的历史证据", status: "archived" };
  seed.facts = [original, archived];
  await install(page, seed);
  let issueList = [{ id: "issue-1", facts: [{ ...original, status: "stale", version: 2 }, { ...original, id: "other-claim", title: "另一种结论", content: "另一条待判断记录", status: "stale", version: 3 }], created_at: NOW }];
  let resolution: Record<string, unknown> | undefined;
  await page.route("**/api/v1/work-contexts/ctx-1/memory/issues", (route) => route.fulfill({ json: issueList }));
  await page.route("**/api/v1/work-contexts/ctx-1/memory/issues/issue-1/resolve", (route) => {
    resolution = route.request().postDataJSON(); issueList = [];
    return route.fulfill({ json: { resolved: true } });
  });
  await page.route("**/api/v1/work-contexts/ctx-1/memory", (route) => route.fulfill({ json: { source_seq: 2, processed_seq: 2, summary: "整理结果", enabled: true, interval_seconds: 21600, timeout_seconds: 180, next_run_at: NOW, status: "completed", run_id: "", rescan_cursor: -1 } }));
  await openSection(page, "知识");
  await expect(boards(page).getByText("需要判断的记忆冲突", { exact: true })).toBeVisible();
  await expect(boards(page).getByText("保留的历史证据", { exact: true })).toHaveCount(0);
  // Retired entries are a view of the list, not a toggle beside it.
  const retiredView = boards(page).getByTestId("wd-knowledge-list").locator(".ant-segmented-item", { hasText: "已弃用" });
  await retiredView.click();
  await expect(boards(page).getByText("保留的历史证据", { exact: true })).toBeVisible();
  await boards(page).getByTestId("wd-knowledge-list").locator(".ant-segmented-item", { hasText: "在用" }).click();
  await boards(page).getByRole("button", { name: "采用此条，归档其余", exact: true }).first().click();
  await expect.poll(() => resolution).toEqual({ keep_id: original.id, versions: { [original.id]: 2, "other-claim": 3 } });
  await expect(boards(page).getByText("需要判断的记忆冲突", { exact: true })).toHaveCount(0);
  const card = boards(page).locator(".wd-knowledge").filter({ hasText: original.title }).first();
  await card.locator(".wd-knowledge-head").click();
  // One "retire" action whatever the entry's state; it then lives in the retired view.
  await card.getByRole("button", { name: rx("弃用"), exact: true }).click();
  await retiredView.click();
  // An entry that was never confirmed is rejected rather than archived; both are retired.
  await expect(card.getByText(/^(已归档|已拒绝)$/)).toBeVisible();
});

test("desktop leadership can be reassigned without promoting execution Agents", async ({ page }) => {
  const seed = seededStore();
  seed.sessions = { "ctx-1": [
    { id: "l1", session_id: "wc-session-1", topic: "主协调对话", role: "lead", created_at: NOW },
    { id: "l2", session_id: "wc-session-2", topic: "新的协调对话", role: "member", created_at: NOW },
    { id: "l3", session_id: "wc-worker", topic: "执行排查", role: "worker", created_at: NOW },
  ] };
  const store = await install(page, seed);
  await openSection(page, "资料");
  const member = boards(page).locator(".wd-session-row").filter({ hasText: "新的协调对话" });
  await expect(member.getByRole("button", { name: "设为主对话", exact: true })).toBeVisible();
  const worker = boards(page).locator(".wd-session-row").filter({ hasText: "执行排查" });
  // The role is an ICON now, with the words in a tooltip: the row must not spend width on
  // "执行 Agent". Asserting the icon (and that the bare text is gone) is what keeps the
  // compact form from silently regressing back into a Tag.
  const workerRole = worker.getByTestId("wd-role-worker");
  await expect(workerRole).toBeVisible();
  await expect(worker.getByText("执行 Agent", { exact: true })).toHaveCount(0);
  // The icon carries meaning, so it is NOT aria-hidden: its accessible name still says what
  // it is, for keyboard and screen-reader users who never hover.
  await expect(workerRole).toHaveAttribute("aria-label", "执行 Agent");
  // And hovering reveals the words, which is the discoverability the icon trades away.
  await workerRole.hover();
  await expect(page.locator(".ant-tooltip").filter({ hasText: "执行 Agent" }).first()).toBeVisible();
  await expect(worker.getByRole("button", { name: "设为主对话", exact: true })).toHaveCount(0);
  await member.getByRole("button", { name: "设为主对话", exact: true }).click();
  await expect(member.getByText("主对话", { exact: true })).toBeVisible();
  expect(store.writes).toContain("POST /v1/work-contexts/ctx-1/sessions/wc-session-2/main");
  expect(store.sessions["ctx-1"]!.filter((link) => link.role === "lead").map((link) => link.session_id)).toEqual(["wc-session-2"]);
  await openSection(page, "资料");
  await expect(boards(page).locator(".wd-session-row").filter({ hasText: "新的协调对话" }).getByText("主对话", { exact: true })).toBeVisible();
});

test("desktop timeline drills into original checkpoints and reported turn results on demand", async ({ page }) => {
  const seed = seededStore();
  const original = { ...seed.contexts![0]!.checkpoint, revision: 1, summary: "第一版的真实历史，不是当前检查点", evidence_refs: ["report://historical-check"] };
  seed.events = { "ctx-1": [
    { id: "old-cp", context_id: "ctx-1", kind: "checkpoint_saved", title: "保存检查点 r1", source: "store", created_at: NOW },
    { id: "turn-result", context_id: "ctx-1", kind: "session_turn", title: "proposal · completed", source: "session://wc-session-1", created_at: NOW },
  ] };
  seed.eventDetails = {
    "old-cp": { checkpoint: original },
    "turn-result": { request: "排查资源绑定", result: "已定位入口；证据见 report.txt", session_id: "wc-session-1", turn_id: "turn-7", status: "completed" },
  };
  await install(page, seed);
  const reads: string[] = [];
  page.on("request", (request) => { if (/\/events\/[^/]+$/.test(new URL(request.url()).pathname)) reads.push(request.url()); });
  await openTimeline(page);
  expect(reads).toHaveLength(0);
  await boards(page).getByRole("button", { name: "查看事件详情: 保存检查点 r1", exact: true }).click();
  const drawer = page.getByRole("dialog", { name: "查看事件详情", exact: true });
  await expect(drawer.getByText(original.summary, { exact: true })).toBeVisible();
  await expect(drawer.getByText("report://historical-check", { exact: true })).toBeVisible();
  await expect(drawer.getByText("已完成离线评测", { exact: true })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();
  await boards(page).getByRole("button", { name: "查看事件详情: proposal · completed", exact: true }).click();
  await expect(page.getByText("排查资源绑定", { exact: true })).toBeVisible();
  await expect(page.getByText("已定位入口；证据见 report.txt", { exact: true })).toBeVisible();
  await expect(page.getByText("Agent 回报摘要（不代表已验收）", { exact: true })).toBeVisible();
  await expect(drawer.getByRole("button", { name: "打开对话", exact: true })).toBeVisible();
  await drawer.getByRole("button", { name: "打开对话", exact: true }).click();
  await expect(page).toHaveURL(/\/chat\/web\/wc-topic-1/);
  expect(reads).toHaveLength(2);
});

test("the rail creates desktops once, and the archive is reached instead of a second create button", async ({ page }) => {
  const seed = seededStore();
  // An archived stream is read-only: it must not sit among the rows that still need work.
  seed.contexts = [...seed.contexts!, { ...baseContext({ id: "ctx-old", title: "已收尾的旧主线" }), status: "archived" }];
  await install(page, seed);
  await openDesktopRail(page);

  // Exactly ONE create action in the rail: the header button. The footer used to repeat it.
  await expect(rail(page).getByRole("button", { name: rx("新建桌面") })).toHaveCount(1);

  // The working list shows active streams only.
  await expect(rail(page).getByText("语音服务 · 长期维护", { exact: true })).toBeVisible();
  await expect(rail(page).getByText("已收尾的旧主线", { exact: true })).toHaveCount(0);

  // The footer now leads to the archive, which is what the list was missing.
  await rail(page).getByRole("button", { name: rx("查看归档") }).click();
  await expect(rail(page).getByText("已收尾的旧主线", { exact: true })).toBeVisible();
  await expect(rail(page).getByText("语音服务 · 长期维护", { exact: true })).toHaveCount(0);

  // Restoring from the archive puts the stream back among the working rows.
  await rail(page).locator(".wd-rail-restore").first().click();
  await expect.poll(() => seed.contexts!.find((item) => item.id === "ctx-old")!.status).toBe("active");
  await rail(page).getByRole("button", { name: rx("返回进行中的主线") }).click();
  await expect(rail(page).getByText("已收尾的旧主线", { exact: true })).toBeVisible();
  await expect(rail(page).getByRole("button", { name: rx("新建桌面") })).toHaveCount(1);
});

test("opens an architecture delivery, submits its versioned form and renders a fallback", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  let status = "draft";
  const card = (id: string, version: number, component: string, summary: string) => ({
    schema_version: version, component, summary,
    evidence: { kind: "architecture_preview", resource_id: "ctx-1", id },
    status, revision: status === "draft" ? 2 : 3, expires_at: "2099-01-01T00:00:00Z",
  });
  const known = () => card("ready", 1, "form", "Versioned draft");
  const fallback = () => card("later", 2, "future", "未来版本的交付摘要");
  await page.route("**/api/v1/work-contexts/ctx-1/architecture/deliveries", (route) => route.fulfill({ json: [known(), fallback()] }));
  await page.route("**/api/v1/work-contexts/ctx-1/architecture/previews/*", (route) => {
    const delivery = route.request().url().endsWith("/ready") ? known() : fallback();
    return route.fulfill({ json: {
      preview_id: delivery.evidence.id, preview_status: status, base_revision: 2,
      expires_at: delivery.expires_at, delivery,
      architecture: { revision: 2, nodes: [{ id: "api", name: "Delivery API", kind: "service" }] },
    } });
  });
  await page.route("**/api/v1/work-contexts/ctx-1/architecture/commit", (route) => {
    expect(route.request().postDataJSON()).toMatchObject({
      preview_id: "ready", delivery_schema_version: 1, if_revision: 2,
    });
    status = "committed";
    return route.fulfill({ json: { architecture: { revision: 3, nodes: [] } } });
  });
  await openSection(page, "概览");
  // The draft waiting for a ruling is DRAWN on the overview, and replaces the "no blueprint
  // yet" prompt: the owner sees what they are being asked without opening a dialog.
  await expect(boards(page).getByTestId("wd-blueprint-draft").locator("g.pele-node")).toHaveCount(1);
  await expect(boards(page).getByTestId("wd-blueprint-empty")).toHaveCount(0);
  const buttons = boards(page).getByRole("button", { name: "打开架构草稿" });
  await buttons.first().click();
  const dialog = page.getByRole("dialog", { name: "架构草稿" });
  await expect(dialog.getByText("Delivery API")).toBeVisible();
  await dialog.getByRole("combobox").click();
  await page.getByText("发布草稿", { exact: true }).last().click();
  await dialog.getByRole("button", { name: "发布草稿" }).click();
  await expect(dialog.getByRole("button", { name: "撤回发布" })).toBeVisible();
  await dialog.getByRole("button", { name: "Close" }).click();
  await buttons.last().click();
  await expect(dialog.getByText("未来版本的交付摘要")).toBeVisible();
  await expect(dialog.getByRole("combobox")).toHaveCount(0);
});

test("a draft the blueprint has moved past is not drawn beside it, and can be discarded", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  const seed = seededStore();
  seed.architectures = { "ctx-1": blueprintDoc() };
  await install(page, seed);
  // The server reports a draft drawn on an older revision as stale: publishing it could only
  // conflict, which is exactly the dead end this replaces.
  let cards = [{ schema_version: 1, component: "form", summary: "old", evidence: { kind: "architecture_preview", resource_id: "ctx-1", id: "old" }, status: "stale", revision: 0, expires_at: "2099-01-01T00:00:00Z" }];
  let deleted = "";
  await page.route("**/api/v1/work-contexts/ctx-1/architecture/deliveries", (route) => route.fulfill({ json: cards }));
  await page.route("**/api/v1/work-contexts/ctx-1/architecture/previews/old", (route) => {
    if (route.request().method() !== "DELETE") return route.fallback();
    deleted = "old";
    cards = [];
    return route.fulfill({ json: { discarded: true } });
  });
  await openSection(page, "概览");

  // ONE picture: the published blueprint. The stale draft is a single row, not a second map.
  await expect(boards(page).getByTestId("wd-blueprint-viewport")).toHaveCount(1);
  await expect(boards(page).getByTestId("wd-blueprint-draft")).toHaveCount(0);
  await expect(boards(page).getByText("这份草稿基于旧版蓝图，已无法发布", { exact: true })).toBeVisible();

  await boards(page).getByTestId("wd-blueprint-draft-discard").click();
  await page.locator(".ant-popconfirm").getByRole("button", { name: rx("丢弃") }).click();
  await expect.poll(() => deleted).toBe("old");
  await expect(boards(page).getByText("这份草稿基于旧版蓝图，已无法发布", { exact: true })).toHaveCount(0);
});

test("triggers a named employee and keeps the same key when retrying delivery", async ({ page }) => {
  test.skip((page.viewportSize()?.width ?? 0) < 1024);
  await install(page, seededStore());
  const employee = { id: "reviewer", name: "日常评审员", enabled: true, run_budget: 2 };
  const runs: Array<{ id: string; status: string; execution?: { session_id: string } }> = [];
  const keys: string[] = [];
  await page.route("**/api/v1/work-contexts/ctx-1/employee", (route) => {
    if (route.request().method() === "PATCH") employee.enabled = route.request().postDataJSON().enabled;
    return route.fulfill({ json: { employee, runs } });
  });
  await page.route("**/api/v1/work-contexts/ctx-1/employee/runs", (route) => {
    keys.push(route.request().headers()["idempotency-key"] ?? "");
    if (keys.length === 1) return route.fulfill({ status: 503, json: { error: "重试交付" } });
    runs.push({ id: "run-1", status: "pending_approval", execution: { session_id: "wc-session-1" } });
    return route.fulfill({ json: runs[0] });
  });
  await openSection(page, "概览");
  const card = boards(page).locator(".ant-card").filter({ has: page.getByText("日常评审员", { exact: true }) });
  await card.getByRole("button", { name: "立即运行" }).click();
  await expect(card.getByText("重试交付")).toBeVisible();
  await card.getByRole("button", { name: "立即运行" }).click();
  await expect(card.getByText("等待审批")).toBeVisible();
  expect(keys).toEqual([expect.stringMatching(/.+/), keys[0]]);
  await expect(card.getByRole("button", { name: "查看执行对话" })).toBeVisible();
  await card.getByRole("button", { name: "停用", exact: true }).click();
  await expect(card.getByRole("button", { name: "立即运行" })).toBeDisabled();
  await expect(card.getByText("等待审批")).toBeVisible();
});
