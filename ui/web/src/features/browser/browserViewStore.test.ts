import { beforeEach, describe, expect, it } from "vitest";
import { BROWSER_STEP_LIMIT, useBrowserViewStore } from "./browserViewStore";

const step = (index: number, overrides: Partial<{ op: string; ok: boolean; error: string }> = {}) => ({
  index,
  op: overrides.op ?? "click",
  target: "#go",
  ok: overrides.ok ?? true,
  ms: 12,
  error: overrides.error,
});

describe("browserViewStore steps", () => {
  beforeEach(() => {
    useBrowserViewStore.getState().clear();
  });

  it("accumulates steps and marks the run as running", () => {
    const store = useBrowserViewStore.getState();
    store.addStep(step(1, { op: "goto" }));
    store.addStep(step(2, { op: "snap" }));
    const state = useBrowserViewStore.getState();
    expect(state.steps.map((s) => s.op)).toEqual(["goto", "snap"]);
    expect(state.running).toBe(true);
    // receivedAt 由 store 打点，用于列表 key（同一 index 重新运行时不会撞 key）。
    expect(state.steps[0].receivedAt).toBeGreaterThan(0);
  });

  it("starts a fresh log when index resets to 1", () => {
    // 两段独立脚本不应读成一条连续日志：index 回到 1 即新一轮。
    const store = useBrowserViewStore.getState();
    store.addStep(step(1, { op: "goto" }));
    store.addStep(step(2, { op: "click" }));
    store.addStep(step(1, { op: "reload" }));
    const steps = useBrowserViewStore.getState().steps;
    expect(steps).toHaveLength(1);
    expect(steps[0].op).toBe("reload");
  });

  it("keeps only the tail window so a long script cannot grow unbounded", () => {
    const store = useBrowserViewStore.getState();
    for (let i = 1; i <= BROWSER_STEP_LIMIT + 10; i += 1) {
      store.addStep(step(i));
    }
    const steps = useBrowserViewStore.getState().steps;
    expect(steps).toHaveLength(BROWSER_STEP_LIMIT);
    // 保留的是最近的一段，不是最早的一段。
    expect(steps[steps.length - 1].index).toBe(BROWSER_STEP_LIMIT + 10);
    expect(steps[0].index).toBe(11);
  });

  it("records failures with their error text", () => {
    const store = useBrowserViewStore.getState();
    store.addStep(step(1, { ok: false, error: "element is not clickable" }));
    const [failed] = useBrowserViewStore.getState().steps;
    expect(failed.ok).toBe(false);
    expect(failed.error).toBe("element is not clickable");
  });

  it("stops reporting running once the tool call finishes", () => {
    const store = useBrowserViewStore.getState();
    store.addStep(step(1));
    expect(useBrowserViewStore.getState().running).toBe(true);
    store.setRunning(false);
    expect(useBrowserViewStore.getState().running).toBe(false);
    // 步骤历史保留：结束运行不等于清空日志。
    expect(useBrowserViewStore.getState().steps).toHaveLength(1);
  });
});
