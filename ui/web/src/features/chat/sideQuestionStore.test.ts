import { describe, expect, it, beforeEach } from "vitest";
import { entriesForSession, SIDE_QUESTION_LIMIT, useSideQuestionStore } from "./sideQuestionStore";
import { sideQuestionsForFeed } from "../../lib/sideQuestionFeed";

// A side question belongs to exactly one conversation. The backend registry is
// already per-session (internal/services/backend/side_query.go), and this store
// is the browser-side copy: without a sessionId filter the /btw panel — and now
// the main feed — would show another conversation's answers.

function reset() {
  useSideQuestionStore.setState({ entries: [] });
}

describe("sideQuestionStore session isolation", () => {
  beforeEach(reset);

  it("keeps entries of different sessions apart", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-a", "session-a", "what is A?");
    store.begin("q-b", "session-b", "what is B?");
    store.applyDelta("q-a", "session-a", "A answer");
    store.complete("q-b", "session-b", "B answer");

    const entries = useSideQuestionStore.getState().entries;
    expect(entriesForSession(entries, "session-a").map((entry) => entry.id)).toEqual(["q-a"]);
    expect(entriesForSession(entries, "session-b").map((entry) => entry.id)).toEqual(["q-b"]);
    expect(entriesForSession(entries, "session-c")).toEqual([]);
    expect(entriesForSession(entries, undefined)).toEqual([]);
    // An answer that arrives for the other session must not leak into this one.
    expect(entriesForSession(entries, "session-a")[0].answer).toBe("A answer");
  });

  it("drops the other sessions' entries on a session switch", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-a", "session-a", "what is A?");
    store.begin("q-b", "session-b", "what is B?");

    useSideQuestionStore.getState().retainSession("session-b");
    const entries = useSideQuestionStore.getState().entries;
    expect(entries.map((entry) => entry.id)).toEqual(["q-b"]);
    // The old session's question is no longer visible after switching back.
    expect(entriesForSession(entries, "session-a")).toEqual([]);
  });

  it("clear only drops the current session's entries when given an id", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-a", "session-a", "what is A?");
    store.begin("q-b", "session-b", "what is B?");

    useSideQuestionStore.getState().clear("session-a");
    expect(useSideQuestionStore.getState().entries.map((entry) => entry.id)).toEqual(["q-b"]);

    useSideQuestionStore.getState().clear();
    expect(useSideQuestionStore.getState().entries).toEqual([]);
  });

  it("trims the retained tail without dropping the session id", () => {
    const store = useSideQuestionStore.getState();
    for (let index = 0; index < SIDE_QUESTION_LIMIT + 3; index++) {
      store.begin(`q-${index}`, "session-a", `question ${index}`);
    }
    const entries = useSideQuestionStore.getState().entries;
    expect(entries).toHaveLength(SIDE_QUESTION_LIMIT);
    expect(entries.every((entry) => entry.sessionId === "session-a")).toBe(true);
  });
});

describe("sideQuestionsForFeed", () => {
  beforeEach(reset);

  it("derives main-feed items for the current session only", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-a", "session-a", "what is A?");
    store.applyDelta("q-a", "session-a", "partial");
    store.begin("q-b", "session-b", "what is B?");
    store.fail("q-b", "session-b", "boom");

    const items = sideQuestionsForFeed(useSideQuestionStore.getState().entries, "session-a");
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({
      id: "side-question:q-a",
      kind: "side_question",
      sessionId: "session-a",
      title: "what is A?",
      body: "partial",
      status: "running",
    });
    // A side question is never a timeline/assistant item: nothing else renders it.
    expect(items[0].kind).not.toBe("assistant");
  });

  it("renders a failed side question with its error and no items for other sessions", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-b", "session-b", "what is B?");
    store.fail("q-b", "session-b", "boom");

    expect(sideQuestionsForFeed(useSideQuestionStore.getState().entries, "session-a")).toEqual([]);
    const items = sideQuestionsForFeed(useSideQuestionStore.getState().entries, "session-b");
    expect(items[0]).toMatchObject({ status: "failed", error: "boom", body: "" });
  });

  it("returns nothing when there is no current session", () => {
    const store = useSideQuestionStore.getState();
    store.begin("q-a", "session-a", "what is A?");
    expect(sideQuestionsForFeed(useSideQuestionStore.getState().entries, undefined)).toEqual([]);
    expect(sideQuestionsForFeed(useSideQuestionStore.getState().entries, "")).toEqual([]);
  });
});
