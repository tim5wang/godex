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
