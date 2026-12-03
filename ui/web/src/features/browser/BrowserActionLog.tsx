import { useMemo } from "react";
import { Typography } from "antd";
import { godexPalette } from "../../theme/palette";
import { BROWSER_STEP_LIMIT, useBrowserViewStore, type BrowserStepInfo } from "./browserViewStore";

/**
 * Live action log for the agent's browser script.
 *
 * A frame stream only answers "what does the page look like"; it cannot answer
 * "what is the agent doing, and where did it fail". The backend already records
 * every executed primitive (op/target/ok/ms/error) as `browser.step` events, so
 * this renders that stream next to the picture — the behaviour mainstream
 * browser-use UIs have, and the thing that makes a 40-second script legible
 * instead of a silently changing image.
 *
 * Rendered as a tail window: a long script emits hundreds of steps and nobody
 * reads them all, so only the most recent visible slice is shown.
 */
export type BrowserActionLogProps = {
  /** Collapsed shows the tail only; expanded shows the full retained window. */
  expanded?: boolean;
  /** How many rows to render when collapsed. */
  tailCount?: number;
};

function stepLabel(step: BrowserStepInfo): string {
  const op = step.op || "step";
  return step.target ? `${op} ${step.target}` : op;
}

export function BrowserActionLog({ expanded = false, tailCount = 6 }: BrowserActionLogProps) {
  const steps = useBrowserViewStore((state) => state.steps);
  const running = useBrowserViewStore((state) => state.running);

  const visible = useMemo(() => {
    if (expanded) return steps;
    return steps.length <= tailCount ? steps : steps.slice(steps.length - tailCount);
  }, [steps, expanded, tailCount]);

  if (steps.length === 0) {
    return (
      <div style={{ padding: "4px 8px", borderBottom: "1px solid #f0f0f0" }} data-testid="browser-action-log-empty">
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          No browser steps yet.
        </Typography.Text>
      </div>
    );
  }

  const failed = steps.filter((step) => !step.ok).length;

  return (
    <div style={{ padding: "4px 8px", borderBottom: "1px solid #f0f0f0" }} data-testid="browser-action-log">
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {running ? "Running" : "Last run"} · {steps.length} step{steps.length === 1 ? "" : "s"}
          {failed > 0 ? ` · ${failed} failed` : ""}
        </Typography.Text>
        {steps.length > tailCount ? (
          <Typography.Text type="secondary" style={{ fontSize: 11 }}>
            showing last {expanded ? steps.length : Math.min(tailCount, steps.length)} / {BROWSER_STEP_LIMIT}
          </Typography.Text>
        ) : null}
      </div>
      <div style={{ maxHeight: expanded ? 220 : 96, overflowY: "auto", marginTop: 4 }}>
        {visible.map((step) => (
          <div
            key={`${step.index}-${step.receivedAt}`}
            data-testid={step.ok ? "browser-step-ok" : "browser-step-failed"}
            style={{
              display: "flex",
              gap: 6,
              alignItems: "baseline",
              fontSize: 12,
              lineHeight: "18px",
              fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
            }}
            title={step.error || stepLabel(step)}
          >
            <span style={{ color: "#999", minWidth: 20, textAlign: "right" }}>{step.index}</span>
            <span style={{ color: step.ok ? godexPalette.success : godexPalette.danger }}>{step.ok ? "✓" : "✕"}</span>
            <span
              style={{
                flex: 1,
                minWidth: 0,
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
                color: step.ok ? undefined : godexPalette.danger,
              }}
            >
              {stepLabel(step)}
            </span>
            <span style={{ color: "#999" }}>{step.ms}ms</span>
          </div>
        ))}
      </div>
      {failed > 0 ? (
        <Typography.Text type="danger" style={{ fontSize: 11, display: "block", marginTop: 2 }}>
          {steps.find((step) => !step.ok)?.error}
        </Typography.Text>
      ) : null}
    </div>
  );
}
