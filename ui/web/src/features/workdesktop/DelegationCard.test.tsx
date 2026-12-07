import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { renderToStaticMarkup } from "react-dom/server";
import { DelegationCard } from "./DelegationCard";

// The card is server-rendered: this repo's unit tests have no DOM environment
// (no jsdom/happy-dom), so "folded" and "expanded" are asserted as the two
// distinct markup shapes below rather than by clicking.
const tr = (key: string) => `workDesktop.${key}`;
const trLabel = (prefix: string, value: string) => `${prefix}.${value}`;

function render(props: Partial<Parameters<typeof DelegationCard>[0]> = {}): string {
  return renderToStaticMarkup(
    <DelegationCard
      delegation={{ id: "d1", title: "补充发布回滚 Runbook" }}
      // A realistic package: AcceptancePanel deliberately renders only a one-line
      // fallback when a card carries nothing structured, so the fixture has to have
      // content for the expanded-state assertions to mean anything.
      card={{
        id: "card-1",
        status: "in_review",
        title: "t",
        summary: "已补完回滚章节并自验。",
        checklist: [{ text: "回滚步骤齐全", done: true, evidence: "npx vitest run" }],
        observed_paths: ["docs/rollback.md"],
      } as never}
      readOnly={false}
      statusColor="gold"
      executionSession="session-9"
      tr={tr}
      trLabel={trLabel}
      onOpenExecution={() => undefined}
      onExecute={() => undefined}
      onReview={() => undefined}
      {...props}
    />,
  );
}

describe("DelegationCard fold", () => {
  it("renders the title row and status tag closed, with the body EMPTY", () => {
    const html = render();
    // The collapsed row still has to be identifiable and stateful: the title is the
    // toggle and the status tag is what tells an in_review card from a running one.
    expect(html).toContain("补充发布回滚 Runbook");
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain("cardStatus.in_review");
    // Everything that belongs to the acceptance package must be absent, so a reviewer
    // can never read a verdict row while folded.
    expect(html).not.toContain("workDesktop.acceptance");
    expect(html).not.toContain("workDesktop.cardState");
    expect(html).not.toContain("workDesktop.reviewAccept");
    expect(html).not.toContain("workDesktop.execute");
  });

  it("marks the card so CSS can drop antd's unconditional empty body", () => {
    // antd renders `div.ant-card-body` even when children is null, which is the blank
    // row (+ the head's bottom border above it) the user reported. The fix is a CSS
    // rule keyed on this attribute, so the attribute must be present in the DOM —
    // antd forwards unknown props to the root div through `...rest`.
    const closed = render();
    expect(closed).toContain('data-expanded="false"');
    expect(render({ defaultOpen: true })).toContain('data-expanded="true"');
  });

  it("renders the acceptance package and the actions once expanded", () => {
    const html = render({ defaultOpen: true });
    expect(html).toContain('aria-expanded="true"');
    // Regression guard: expanding must show the package, the state line and the
    // buttons — the fold is a reading aid, not a way to lose the controls.
    expect(html).toContain("workDesktop.acceptance");
    expect(html).toContain("workDesktop.cardState");
    expect(html).toContain("cardStatus.in_review");
    expect(html).toContain("card-1");
    expect(html).toContain("workDesktop.openExecution");
    expect(html).toContain("workDesktop.execute");
    expect(html).toContain("workDesktop.reviewAccept");
    expect(html).toContain("workDesktop.reviewReject");
  });

  it("keeps the review buttons for a card awaiting review only", () => {
    const running = render({ defaultOpen: true, card: { id: "c2", status: "in_progress" } as never });
    expect(running).toContain("workDesktop.execute");
    expect(running).not.toContain("workDesktop.reviewAccept");
  });

  it("hides the verdict buttons in a read-only stream", () => {
    const html = render({ defaultOpen: true, readOnly: true });
    expect(html).not.toContain("workDesktop.execute");
    expect(html).not.toContain("workDesktop.reviewAccept");
    // The state line and evidence stay readable: read-only removes actions, not proof.
    expect(html).toContain("workDesktop.acceptance");
  });

  it("says so in one line when the card is gone", () => {
    const html = render({ defaultOpen: true, card: undefined, statusColor: "default" });
    expect(html).toContain("workDesktop.cardMissing");
  });

  it("shows no acceptance prose when the card has nothing structured", () => {
    // The frozen delegation pack must never be rendered as the body (36k-50k chars of
    // JSON); a card with nothing to show gets one line instead.
    const html = render({ defaultOpen: true, card: { id: "c3", status: "todo" } as never });
    expect(html).toContain("workDesktop.noItems");
    expect(html).not.toContain("docs/rollback.md");
  });
});

// The fold fix itself lives in CSS (antd always emits div.ant-card-body), so the rule is
// asserted here rather than left to a comment: a later cleanup that drops it would
// silently bring the blank row back, and no behaviour test can see a painted gap.
describe("delegation card fold CSS contract", () => {
  const css = readFileSync(new URL("./workDesktop.css", import.meta.url), "utf8");

  it("hides antd's always-rendered body when the card is folded", () => {
    expect(css).toMatch(/\.wd-task\[data-expanded="false"\]\s*>\s*\.ant-card-body\s*\{[^}]*display:\s*none/);
  });

  it("also drops the head's divider, which only separated it from that body", () => {
    expect(css).toMatch(/\.wd-task\[data-expanded="false"\]\s*>\s*\.ant-card-head\s*\{[^}]*border-bottom:\s*0/);
  });

  it("removes the height by deleting padding, not by clamping or negative margins", () => {
    const root = css.match(/\.wd-task\s*\{([^}]*)\}/);
    expect(root).not.toBeNull();
    const body = root![1];
    expect(body).toMatch(/padding:\s*0;/);
    // A clamp/mask would make the row look fixed while still occupying (or hiding)
    // the space; the rule above removes the box outright.
    expect(body).not.toMatch(/max-height|height:/);
    expect(css).not.toMatch(/\.wd-task[^{]*\{[^}]*margin-top:\s*-/);
  });

  it("gives the shared status filter explicit colours instead of antd's defaults", () => {
    // Both filters (plan + delegation) use .wd-status-filter, so they cannot drift.
    // The track token is --godex-bg on purpose: --godex-panel-muted leaves the accent
    // pill at only 2.78:1 in dark mode, under the 3:1 non-text floor.
    expect(css).toMatch(/\.wd-status-filter\s*\{[^}]*background:\s*var\(--godex-bg\)/);
    expect(css).toMatch(/\.wd-status-filter\s*\{[^}]*color:\s*var\(--godex-text\)/);
    // rc-segmented paints the selection on TWO elements (thumb while animating,
    // -item-selected otherwise), so both must be styled or the accent blinks.
    expect(css).toContain(".wd-status-filter .ant-segmented-thumb,");
    expect(css).toContain(".wd-status-filter .ant-segmented-item-selected");
    expect(css).toMatch(/\.wd-status-filter \.ant-segmented-item-selected[^{]*\{[^}]*background:\s*var\(--godex-accent\)/);
  });
});

// ---------------------------------------------------------------------------
// 取消执行 / 接管恢复
//
// A stuck run is the one case the user reported as "找不到能操作的地方", so the card
// must offer the two controls the task board already has, under the SAME rule. The
// rendered markup is asserted rather than a click because this suite has no DOM; the
// decision logic itself is unit-tested in src/lib/taskboardExecution.test.ts.
// ---------------------------------------------------------------------------
describe("DelegationCard rescue actions", () => {
  const running = (host?: { session_id?: string; turn_id?: string }, extra: Record<string, unknown> = {}) => [
    { id: "exec-1", status: "running", host, ...extra },
  ];

  function rescue(props: Partial<Parameters<typeof DelegationCard>[0]> = {}) {
    return render({
      defaultOpen: true,
      onCancelExecution: () => undefined,
      onRecoverExecution: () => undefined,
      ...props,
    });
  }

  it("shows 取消执行 for the bound-but-stuck card (running, turn_id, no delivery)", () => {
    const html = rescue({ card: { id: "c", status: "in_progress", executions: running({ turn_id: "turn-1" }) } as never });
    expect(html).toContain("workDesktop.cancelExecution");
    // Cancel and recover are mutually exclusive states, not two buttons for one run.
    expect(html).not.toContain("workDesktop.recoverPlaceholder");
  });

  it("shows the take-over input for the unbound stuck card (running, no turn_id)", () => {
    const html = rescue({ card: { id: "c", status: "in_progress", executions: running({ session_id: "s1" }) } as never });
    expect(html).toContain("workDesktop.recoverPlaceholder");
    expect(html).toContain("workDesktop.recover");
    expect(html).not.toContain("workDesktop.cancelExecution");
    // Blank input must not be submittable.
    expect(html).toMatch(/<button[^>]*disabled[^>]*>[\s\S]*?workDesktop\.recover/);
  });

  it("never offers cancel for a delivered or finished run", () => {
    const delivered = rescue({ card: { id: "c", status: "in_review", executions: running({ turn_id: "t" }, { delivery_id: "d1" }) } as never });
    expect(delivered).not.toContain("workDesktop.cancelExecution");
    expect(delivered).not.toContain("workDesktop.recoverPlaceholder");
    const done = rescue({ card: { id: "c", status: "done", executions: running({ turn_id: "t" }) } as never });
    expect(done).not.toContain("workDesktop.cancelExecution");
    const noRun = rescue({ card: { id: "c", status: "in_progress", executions: [] } as never });
    expect(noRun).not.toContain("workDesktop.cancelExecution");
    expect(noRun).not.toContain("workDesktop.recoverPlaceholder");
  });

  it("decides from the LATEST execution only", () => {
    // The first attempt still says running/turn_id, but the card was re-dispatched and
    // the newest run is delivered: acting on the first one would cancel a dead attempt.
    const executions = [
      { id: "exec-old", status: "running", host: { turn_id: "turn-old" } },
      { id: "exec-new", status: "completed", delivery_id: "d1", host: { turn_id: "turn-new" } },
    ];
    const html = rescue({ card: { id: "c", status: "in_review", executions } as never });
    expect(html).not.toContain("workDesktop.cancelExecution");
  });

  it("keeps the danger behind the fold: a collapsed row gets one compact entry, not the button", () => {
    // Folded: the destructive control is absent, and instead there is a single icon
    // that opens the card — the "stuck and nothing to click" gap the card addresses.
    const html = render({ card: { id: "c", status: "in_progress", executions: running({ turn_id: "turn-1" }) } as never });
    expect(html).not.toContain("workDesktop.cancelExecution");
    // Tooltip renders only its child in static markup, so the entry point is asserted
    // through the button's accessible name (which must exist anyway) and its class.
    expect(html).toContain("workDesktop.rescueAction");
    expect(html).toContain("wd-task-rescue");
  });

  it("shows no rescue entry once the run needs nothing", () => {
    const html = render({ card: { id: "c", status: "in_review", executions: [] } as never });
    expect(html).not.toContain("wd-task-rescue");
  });

  it("hides both controls in a read-only stream", () => {
    const html = rescue({ readOnly: true, card: { id: "c", status: "in_progress", executions: running({ turn_id: "turn-1" }) } as never });
    expect(html).not.toContain("workDesktop.cancelExecution");
    expect(html).not.toContain("workDesktop.recoverPlaceholder");
  });

  it("does not fold the card higher: the rescue entry is icon-only, sized like the tag", () => {
    const css = readFileSync(new URL("./workDesktop.css", import.meta.url), "utf8");
    const rule = css.match(/\.wd-task-rescue\.ant-btn\s*\{([^}]*)\}/);
    expect(rule).not.toBeNull();
    expect(rule![1]).toMatch(/height:\s*20px/);
    expect(rule![1]).toMatch(/padding:\s*0/);
    // The previous card got rid of invented height; a negative margin would be the
    // fake version of the same fix.
    expect(css).not.toMatch(/\.wd-task-rescue[^{]*\{[^}]*margin[^:]*:\s*-/);
  });
});
