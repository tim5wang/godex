import { useMemo, useState } from "react";
import { Button, Empty, Segmented, Select, Space, Typography } from "antd";
import { KnowledgeCard, confirmEvidence } from "./KnowledgeCard";
import type { WorkArchitecture, WorkFact } from "../../lib/apiWorkContext";
import type { WorkFactEdit } from "../../lib/apiWorkMemoryCuration";

/**
 * The desktop's knowledge as a list one can read and tend.
 *
 * Three things changed from the flat stack of collapsed cards it replaces:
 *
 *   - It is grouped by AREA (the blueprint node an entry is filed under), and can be
 *     narrowed to one. A list of two hundred entries is unreadable; the twelve about the
 *     part being worked on are not.
 *   - The first filter is about what an entry needs from the reader, not its ledger state:
 *     "in use" (confirmed or observed — both are given to agents), "needs a decision"
 *     (a proposed replacement, a conflict, a blocked check), "retired".
 *   - Rows can be selected and ruled on together. Reviewing one entry per click, each
 *     behind its own form, is why nothing was ever reviewed.
 */

type Tr = (key: string, vars?: Record<string, string | number>) => string;
export type KnowledgeView = "active" | "attention" | "retired";

const UNFILED = "__unfiled__";
const PENDING = "__pending__";
const VIEW_STATUSES: Record<KnowledgeView, ReadonlyArray<string>> = {
  active: ["confirmed", "observed"],
  attention: ["candidate", "stale", "verification_blocked"],
  retired: ["archived", "superseded", "rejected"],
};

export function knowledgeViewOf(status: string): KnowledgeView {
  if (VIEW_STATUSES.attention.includes(status)) return "attention";
  if (VIEW_STATUSES.retired.includes(status)) return "retired";
  return "active";
}

export function KnowledgeList(props: {
  facts: WorkFact[];
  contextId: string;
  architecture?: WorkArchitecture | null;
  contextTitles: Map<string, string>;
  statusColor: Record<string, string>;
  readOnly: boolean;
  view: KnowledgeView;
  onViewChange: (view: KnowledgeView) => void;
  history: Map<string, NonNullable<Parameters<typeof KnowledgeCard>[0]["history"]>>;
  onReview: (fact: WorkFact, status: "confirmed" | "rejected" | "archived", evidence?: { observed_at: string; source: string }) => void;
  /** Rules on many entries with one request each and a single refresh at the end. */
  onBulk: (facts: WorkFact[], action: "confirm" | "retire") => Promise<void>;
  onPromote: (fact: WorkFact) => void;
  onEdit: (fact: WorkFact, input: WorkFactEdit) => Promise<WorkFact>;
  tr: Tr;
  trLabel: (prefix: string, value: string) => string;
}) {
  const { facts, contextId, architecture, view, tr } = props;
  const [area, setArea] = useState("");
  const [selected, setSelected] = useState<Set<string>>(() => new Set());
  const [busy, setBusy] = useState(false);
  const [opened, setOpened] = useState<Set<string>>(() => new Set());

  const nodes = architecture?.nodes ?? [];
  const nodeName = useMemo(() => new Map(nodes.map((node) => [node.id, node.name])), [nodes]);
  const counts = useMemo(() => {
    const out: Record<KnowledgeView, number> = { active: 0, attention: 0, retired: 0 };
    for (const fact of facts) out[knowledgeViewOf(fact.status)] += 1;
    return out;
  }, [facts]);

  // "In use" is the working view, so it also carries what is waiting for a decision, pinned
  // first: an entry that needs the reader must not hide behind a second tab.
  const inView = facts.filter((fact) => VIEW_STATUSES[view].includes(fact.status));
  const pending = view === "active" ? facts.filter((fact) => VIEW_STATUSES.attention.includes(fact.status)) : [];
  const areaOf = (fact: WorkFact) => (fact.area && nodeName.has(fact.area) ? fact.area : UNFILED);
  const perArea = new Map<string, WorkFact[]>();
  for (const fact of inView) perArea.set(areaOf(fact), [...(perArea.get(areaOf(fact)) ?? []), fact]);
  // Blueprint order, then whatever is not filed anywhere.
  const groups = [
    ...(pending.length && !area ? [{ id: PENDING, name: tr("factView_attention"), facts: pending }] : []),
    ...[...nodes.map((node) => node.id), UNFILED]
      .filter((id) => perArea.has(id) && (!area || area === id))
      .map((id) => ({ id, name: id === UNFILED ? tr("factUnfiled") : nodeName.get(id)!, facts: perArea.get(id)! })),
  ];
  const visible = groups.flatMap((group) => group.facts);
  const chosen = visible.filter((fact) => selected.has(fact.id) && fact.context_id === contextId);

  const toggle = (fact: WorkFact, on: boolean) => setSelected((prev) => {
    const next = new Set(prev);
    if (on) next.add(fact.id); else next.delete(fact.id);
    return next;
  });
  const selectGroup = (items: WorkFact[]) => setSelected((prev) => {
    const own = items.filter((fact) => fact.context_id === contextId && !fact.frozen);
    const all = own.every((fact) => prev.has(fact.id));
    const next = new Set(prev);
    for (const fact of own) { if (all) next.delete(fact.id); else next.add(fact.id); }
    return next;
  });
  const bulk = async (action: "confirm" | "retire") => {
    setBusy(true);
    try {
      await props.onBulk(chosen, action);
      setSelected(new Set());
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="wd-stack" data-testid="wd-knowledge-list">
      <div className="wd-knowledge-bar">
        <Segmented
          size="small"
          value={view}
          onChange={(value) => { props.onViewChange(value as KnowledgeView); setSelected(new Set()); }}
          options={(["active", "attention", "retired"] as const).map((key) => ({ value: key, label: `${tr(`factView_${key}`)} ${counts[key]}` }))}
        />
        {nodes.length ? (
          <Select
            size="small"
            className="wd-knowledge-area"
            aria-label={tr("factArea")}
            data-testid="wd-knowledge-area"
            value={area}
            onChange={setArea}
            popupMatchSelectWidth={false}
            options={[
              { value: "", label: tr("factAreaAll") },
              ...[...nodes.map((node) => node.id), UNFILED].filter((id) => perArea.has(id)).map((id) => ({
                value: id,
                label: `${id === UNFILED ? tr("factUnfiled") : nodeName.get(id)} ${perArea.get(id)!.length}`,
              })),
            ]}
          />
        ) : null}
      </div>

      {chosen.length ? (
        <div className="wd-knowledge-bulk" data-testid="wd-knowledge-bulk">
          <Typography.Text strong>{tr("factSelected", { count: chosen.length })}</Typography.Text>
          <Space size={6}>
            {view !== "retired" ? <Button size="small" type="primary" loading={busy} onClick={() => void bulk("confirm")}>{tr("accept")}</Button> : null}
            {view !== "retired" ? <Button size="small" danger loading={busy} onClick={() => void bulk("retire")}>{tr("factRetire")}</Button> : null}
            <Button size="small" type="text" onClick={() => setSelected(new Set())}>{tr("cancel")}</Button>
          </Space>
        </div>
      ) : null}

      {groups.length ? groups.map((group) => (
        <section key={group.id} className="wd-knowledge-group" data-area={group.id === UNFILED || group.id === PENDING ? "" : group.id}>
          {/* A heading per area only when there is a blueprint to file things under. */}
          {nodes.length || group.id === PENDING ? (
            <div className="wd-knowledge-group-head">
              <Typography.Text strong>{group.name}</Typography.Text>
              <span className="wd-muted">{group.facts.length}</span>
              {!props.readOnly && view !== "retired" ? <Button size="small" type="link" onClick={() => selectGroup(group.facts)}>{tr("factSelectAll")}</Button> : null}
            </div>
          ) : null}
          {group.facts.map((fact) => {
            const own = fact.context_id === contextId;
            return (
              <KnowledgeCard
                key={fact.id}
                fact={fact}
                contextTitle={own ? undefined : props.contextTitles.get(fact.context_id)}
                areaName={fact.area ? nodeName.get(fact.area) : undefined}
                statusColor={props.statusColor[fact.status] ?? "default"}
                readOnly={props.readOnly || !own}
                open={opened.has(fact.id)}
                onOpenChange={(item, on) => setOpened((prev) => {
                  const next = new Set(prev);
                  if (on) next.add(item.id); else next.delete(item.id);
                  return next;
                })}
                selected={selected.has(fact.id)}
                onSelect={own && !fact.frozen && view !== "retired" ? toggle : undefined}
                tr={tr}
                trLabel={props.trLabel}
                onAccept={(item, evidence) => props.onReview(item, "confirmed", evidence ?? confirmEvidence(item))}
                onDismiss={(item) => props.onReview(item, "rejected")}
                onArchive={own ? (item) => props.onReview(item, "archived") : undefined}
                onPromote={props.onPromote}
                history={props.history.get(fact.id)}
                onEdit={props.onEdit}
              />
            );
          })}
        </section>
      )) : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr(`factEmpty_${view}`)} />}
    </div>
  );
}
