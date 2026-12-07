import { Dropdown } from "antd";
import { CloseOutlined } from "@ant-design/icons";
import type { TabsState } from "./fileTabs";

/**
 * File tab strip, shared by the /files page and the chat Files dock.
 *
 * Why a component: both surfaces show open files as tabs, and the rules a tab strip must
 * get right are the same in both places — an ellipsised label, an unsaved dot, a close
 * affordance, and a right-click menu. Two hand-written copies is how the dock and the page
 * drift apart again (they already did once, on the icon mapping).
 *
 * "Close all" lives in the tab's CONTEXT MENU rather than as a button in the strip: the
 * strip is the scarcest horizontal space in a dock panel, and a permanent button there
 * competes with the file names the user actually needs. The context menu is where
 * bulk actions belong.
 */
export function FileTabStrip(props: {
  state: TabsState;
  /** Test id for the strip itself, e.g. "files-page-tabs". */
  stripTestId: string;
  /** Prefix for each tab, e.g. "files-tab" → `files-tab-<name>` and
   *  `files-tab-close-<name>`. Kept separate from the strip id so the two surfaces can
   *  have distinct strips while sharing one tab-id scheme. */
  tabTestIdPrefix: string;
  onSelect: (path: string) => void;
  onClose: (path: string) => void;
  onCloseAll: () => void;
  labels: { close: string; closeAll: string };
  /** Bare name for a path; the dock and the page both show the last segment. */
  fileName?: (path: string) => string;
}) {
  const { state, stripTestId, tabTestIdPrefix } = props;
  if (state.tabs.length === 0) return null;
  const nameOf = props.fileName ?? ((path: string) => path.split("/").pop() || path);

  return (
    <div
      data-testid={stripTestId}
      style={{
        display: "flex",
        alignItems: "center",
        gap: 2,
        padding: "2px 6px",
        borderBottom: "1px solid var(--border, #30363d)",
        overflowX: "auto",
        overflowY: "hidden",
        flexShrink: 0,
        fontSize: 12,
        // The strip must be able to shrink inside a flex column without pushing the
        // preview off-screen.
        minWidth: 0,
      }}
    >
      {state.tabs.map((tab) => {
        const isActive = tab.path === state.activePath;
        const name = nameOf(tab.path);
        return (
          <Dropdown
            key={tab.path}
            trigger={["contextMenu"]}
            menu={{
              items: [
                {
                  key: "close",
                  label: props.labels.close,
                  icon: <CloseOutlined />,
                  onClick: () => props.onClose(tab.path),
                },
                { type: "divider" },
                {
                  key: "close-all",
                  label: props.labels.closeAll,
                  danger: true,
                  onClick: () => props.onCloseAll(),
                },
              ],
            }}
          >
            <div
              data-testid={`${tabTestIdPrefix}-${name}`}
              data-active={isActive}
              data-path={tab.path}
              title={tab.path}
              onClick={() => props.onSelect(tab.path)}
              onAuxClick={(e) => {
                // Middle click closes, the way every browser-style tab strip behaves.
                if (e.button === 1) {
                  e.preventDefault();
                  props.onClose(tab.path);
                }
              }}
              style={{
                display: "flex",
                alignItems: "center",
                gap: 4,
                padding: "3px 4px 3px 8px",
                borderRadius: 4,
                cursor: "pointer",
                // Shrinkable, not fixed: a narrow dock must show several tabs rather
                // than one 200px tab and a scrollbar. Long names ellipsise instead.
                flex: "0 1 auto",
                minWidth: 48,
                maxWidth: 160,
                color: isActive ? "var(--godex-text, #e6edf3)" : "var(--godex-muted, #8b949e)",
                background: isActive ? "color-mix(in oklab, var(--godex-accent, #1f6feb) 20%, transparent)" : "transparent",
                border: isActive
                  ? "1px solid color-mix(in oklab, var(--godex-accent, #1f6feb) 45%, transparent)"
                  : "1px solid transparent",
              }}
            >
              <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", minWidth: 0 }}>
                {name}
              </span>
              {/* The dot is the unsaved marker; it sits in the strip so a dirty
                  background tab is visible without switching to it. */}
              {tab.dirty ? (
                <span aria-label="unsaved" style={{ color: "var(--godex-warning, #d29922)", lineHeight: 1, flexShrink: 0 }}>
                  ●
                </span>
              ) : null}
              <CloseOutlined
                aria-label={`${props.labels.close} ${name}`}
                data-testid={`${tabTestIdPrefix}-close-${name}`}
                onClick={(e) => {
                  e.stopPropagation();
                  props.onClose(tab.path);
                }}
                style={{ fontSize: 10, opacity: 0.75, flexShrink: 0 }}
              />
            </div>
          </Dropdown>
        );
      })}
    </div>
  );
}
