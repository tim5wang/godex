import { useState, type ReactNode } from "react";
import { Button, Empty, Input, Modal, Segmented, Select, Space, Spin, Tag, Timeline, Tooltip, Typography } from "antd";
import {
  ArrowRightOutlined,
  ClockCircleOutlined,
  CommentOutlined,
  FileTextOutlined,
  LinkOutlined,
  ProfileOutlined,
  PlusOutlined,
  RobotOutlined,
  SearchOutlined,
} from "@ant-design/icons";
import { useQuery } from "@tanstack/react-query";
import { useSettingsStore } from "../../store/settings";
import { useNodeContextStore } from "../../store/nodeContext";
import { workContextQueryKey } from "../../lib/apiWorkContext";
import { getWorkMemoryVerifications } from "../../lib/apiWorkMemoryCuration";
import { DesktopMemoryGraph } from "./DesktopMemoryGraph";
import { InfoHint } from "./workDesktopHints";
import { WorkEventEntry } from "./WorkEventEntry";
import { AttentionInbox } from "./AttentionInbox";
import { AttentionLedger } from "./AttentionLedger";
import { KnowledgeCard } from "./KnowledgeCard";
import { WorkMemoryPanel } from "./WorkMemoryPanel";
import { InlineEdit } from "./workDesktopInline";
import { DelegationCard } from "./DelegationCard";
import { BlueprintView } from "./BlueprintView";
import { useBlueprintActions } from "./useBlueprintActions";
import { ArchitectureEditorModal } from "./ArchitectureEditorModal";
import { ArchitectureDeliveries, usePendingArchitectureDraft } from "./ArchitectureDeliveries";
import { WorkEmployee } from "./WorkEmployee";
import { FoldCard } from "./workDesktopFold";
import { LinkSessionPicker } from "./LinkSessionPicker";
import { OverviewPanel } from "./OverviewPanel";
import { ResourceChips } from "./ResourceChips";
import { TodoBoard } from "./TodoBoard";
import { DELEGATION_STATUS_FILTERS, filterDelegationsByStatus, type DelegationStatusFilter } from "./delegationFilterModel";
import { otherSide } from "./workDesktopView";
import { useWorkDesktopStore, sectionForTarget } from "./workDesktopStore";
import { useOpenWorkConversation, type WorkDesktopData } from "./useWorkDesktopData";
import type { WorkFact, WorkTodo, WorkTodoInput } from "../../lib/apiWorkContext";

// Fixed palette per status: a status never borrows another status's colour, so the
// rail, the header and the delegation rows cannot disagree about what "in_review" looks like.
const cardStatusColor: Record<string, string> = { backlog: "default", todo: "blue", in_progress: "processing", in_review: "gold", done: "green" };
const factStatusColor: Record<string, string> = { candidate: "gold", verification_blocked: "red", confirmed: "green", stale: "orange", superseded: "default", rejected: "default" };

/** Board header: icon + title + hover hint, plus actions. */
function SectionHead(props: { icon: ReactNode; title: string; hint?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="wd-inline-head">
      <Space size={6} align="center">
        {props.icon}
        <Typography.Text strong>{props.title}</Typography.Text>
        {props.hint}
      </Space>
      {props.actions ? <Space size={6} wrap>{props.actions}</Space> : null}
    </div>
  );
}

/**
 * The desktop's boards, rendered inside the chat right dock.
 *
 * Five tabs. Two of them stack boards that used to be tabs of their own (work = delegated
 * cards + plan, records = conversations + resources + timeline): each of those boards is a
 * short list, and a tab per short list made the switcher longer than the content it led
 * to. Only one tab is mounted at a time, which is why this is a switch.
 */
export function WorkDesktopSectionBoard(props: { section: string; data: WorkDesktopData }) {
  const [showArchivedFacts, setShowArchivedFacts] = useState(false);
  const [factStatus, setFactStatus] = useState("all");
  // Transient like the plan filter: which slice you last looked at is not a property
  // of the delegated cards, so remounting the dock shows every delegation again.
  const [delegationFilter, setDelegationFilter] = useState<DelegationStatusFilter>("all");
  const [focusedFact, setFocusedFact] = useState<{ contextId: string; id: string }>();
  // The architecture editor edits a whole DOCUMENT, so its open state lives here rather than
  // in the shared store: nothing else opens it, and a store-held modal would survive a stream
  // switch and then save onto the wrong stream.
  const [architectureEditorId, setArchitectureEditorId] = useState<string | null>(null);
  const { data } = props;
  const {
    tr, trLabel, selected, readOnly, contextId, contexts,
    facts, relations, sessions, delegations, events, todos, focusChanges, lastSeenAt, architecture,
    scopedAttention, attentionQuery, attentionMetrics, scopedDeferred,
    attentionActionMutation, attentionUndoMutation, contextResources, recallResult,
  } = data;
  const openEditor = useWorkDesktopStore((state) => state.openEditor);
  const openDelegateEditor = useWorkDesktopStore((state) => state.openDelegateEditor);
  const setSection = useWorkDesktopStore((state) => state.setSection);
  const setContextId = useWorkDesktopStore((state) => state.setContextId);
  const attentionScope = useWorkDesktopStore((state) => state.attentionScope);
  const setAttentionScope = useWorkDesktopStore((state) => state.setAttentionScope);
  const recallQuery = useWorkDesktopStore((state) => state.recallQuery);
  const setRecallQuery = useWorkDesktopStore((state) => state.setRecallQuery);
  const recallScope = useWorkDesktopStore((state) => state.recallScope);
  const setRecallScope = useWorkDesktopStore((state) => state.setRecallScope);
  const openConversation = useOpenWorkConversation();
  const token = useSettingsStore((state) => state.token) || null;
  const nodeID = useNodeContextStore((state) => state.nodeID);
  const mainSessionId = sessions.find((link) => link.role === "lead")?.session_id;
  const blueprintActions = useBlueprintActions(contextId, mainSessionId);
  const pendingDraft = usePendingArchitectureDraft(contextId ?? "");
  const revisions = useQuery({
    queryKey: workContextQueryKey(token, nodeID, "memory-verifications", contextId),
    queryFn: () => getWorkMemoryVerifications(token, contextId!),
    enabled: !!contextId && props.section === "knowledge",
  });

  // The desktop's own boards need a selected desktop; the attention inbox does not
  // (it is cross-desktop by design), so it is the one board that renders without one.
  if (!selected && props.section !== "attention") {
    return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noContexts")} />;
  }

  if (props.section === "work") {
    return <div className="wd-stack">{delegationBoard()}{planBoard()}</div>;
  }

  if (props.section === "records") {
    return (
      <div className="wd-stack">
        {conversationBoard()}
        {resourceBoard()}
        {/* Folded: the timeline is the audit trail, read when something needs explaining
            rather than every time the tab opens. */}
        <FoldCard
          defaultOpen={false}
          openLabel={tr("foldExpand")}
          closeLabel={tr("foldCollapse")}
          className="wd-timeline-card"
          title={<Space size={6}><ClockCircleOutlined aria-hidden="true" />{tr("timeline")}<span className="wd-muted">{events.length}</span></Space>}
        >
          {events.length ? <Timeline items={events.map((event) => ({ content: <WorkEventEntry contextId={contextId!} event={event} /> }))} /> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noChanges")} />}
        </FoldCard>
      </div>
    );
  }

  if (props.section === "knowledge") {
    const knownFacts = showArchivedFacts ? data.detail?.facts ?? facts : facts.filter((fact) => !["archived", "superseded", "rejected"].includes(fact.status));
    const visibleFacts = knownFacts.filter((fact) =>
      (!focusedFact || focusedFact.contextId !== contextId || focusedFact.id === fact.id) &&
      (factStatus === "all" || (factStatus === "frozen" ? fact.frozen : fact.status === factStatus)) &&
      (!showArchivedFacts || !recallQuery || [fact.title, fact.content, fact.source].some((text) => text.toLowerCase().includes(recallQuery.toLowerCase()))),
    );
    const history = new Map<string, NonNullable<Parameters<typeof KnowledgeCard>[0]["history"]>>();
    for (const record of revisions.data ?? []) {
      for (const entry of record.entries) {
        for (const change of entry.changes ?? []) {
          const items = history.get(change.after.id) ?? [];
          items.push({ actor: record.actor_id || "", at: record.created_at, reason: entry.reason, ...change });
          history.set(change.after.id, items);
        }
      }
    }
    return (
      <div className="wd-stack">
        <WorkMemoryPanel contextId={contextId!} readOnly={readOnly} onChanged={data.invalidateDetail} facts={facts} />
        <DesktopMemoryGraph key={contextId} contextId={contextId!} onFact={(factId) => {
          setFocusedFact({ contextId: contextId!, id: factId });
          setFactStatus("all");
          setRecallScope("current");
          setRecallQuery("");
          setShowArchivedFacts(true);
        }} />
        <SectionHead
          icon={<FileTextOutlined aria-hidden="true" />}
          title={tr("knowledge")}
          hint={<InfoHint title={tr("showHint")} text={`${tr("recallHint")} ${tr("governanceHint")}`} />}
          actions={<>
            <Typography.Text type="secondary">{tr("searchCount", { count: visibleFacts.length })}</Typography.Text>
            <Button size="small" onClick={() => setShowArchivedFacts(!showArchivedFacts)}>{tr(showArchivedFacts ? "hideArchivedFacts" : "showArchivedFacts")}</Button>
            <Button size="small" icon={<PlusOutlined aria-hidden="true" />} disabled={readOnly} onClick={() => openEditor("fact")}>{tr("addFact")}</Button>
          </>}
        />
        <div className="wd-recall-tools">
          <Input prefix={<SearchOutlined aria-hidden="true" />} aria-label={tr("recallPlaceholder")} placeholder={tr("recallPlaceholder")} value={recallQuery} allowClear onChange={(event) => setRecallQuery(event.target.value)} />
          <Select aria-label={tr("recallScope")} value={recallScope} onChange={setRecallScope} options={[{ value: "current", label: tr("scopeCurrent") }, { value: "related", label: tr("scopeRelated") }, { value: "all", label: tr("scopeAll") }]} />
          <Select aria-label={tr("factFilter")} value={factStatus} onChange={(status) => { setFactStatus(status); if (status === "archived") setShowArchivedFacts(true); }} options={[
            { value: "all", label: tr("factAll") }, { value: "frozen", label: tr("factFrozen") },
            ...["confirmed", "observed", "candidate", "stale", "archived"].map((value) => ({ value, label: trLabel("factStatus", value) })),
          ]} />
          {focusedFact?.contextId === contextId && <Button size="small" onClick={() => setFocusedFact(undefined)}>{tr("factClearFocus")}</Button>}
        </div>
        {recallResult.isLoading ? <Spin /> : visibleFacts.length ? visibleFacts.map((fact) => <KnowledgeCard
          key={fact.id}
          fact={fact}
          contextTitle={contexts.find((item) => item.id === fact.context_id)?.title}
          statusColor={factStatusColor[fact.status] ?? "default"}
          readOnly={readOnly || fact.context_id !== contextId}
          tr={tr}
          trLabel={trLabel}
          onAccept={(item: WorkFact, evidence) => data.reviewMutation.mutate({ factId: item.id, status: "confirmed", version: item.version, evidence })}
          onDismiss={(item: WorkFact) => data.reviewMutation.mutate({ factId: item.id, status: "rejected", version: item.version })}
          onPromote={(item: WorkFact) => data.promoteMutation.mutate(item.id)}
          onArchive={fact.context_id === contextId ? (item) => data.reviewMutation.mutate({ factId: item.id, status: "archived", version: item.version }) : undefined}
          history={history.get(fact.id)}
          onEdit={(item, input) => data.factEditMutation.mutateAsync({ fact: item, input })}
        />) : <Empty description={tr("noChanges")} />}
      </div>
    );
  }

  if (props.section === "attention") {
    return (
      <div className="wd-stack">
        <AttentionInbox
          items={scopedAttention}
          loading={attentionQuery.isLoading}
          onOpen={(id, target) => { setContextId(id); setSection(sectionForTarget(target)); }}
          scope={attentionScope}
          onScopeChange={setAttentionScope}
          deferred={scopedDeferred}
          onAction={(contextId, itemKey, verb, opts) => attentionActionMutation.mutate({ contextId, itemKey, verb, reason: opts?.reason, untilAt: opts?.untilAt })}
          onUndo={(contextId, itemKey) => attentionUndoMutation.mutate({ contextId, itemKey })}
          onDelegate={openDelegateEditor}
        />
        {/* The ledger sits UNDER the list and starts folded: it answers "is my
            attention being spent well?", which is worth asking occasionally and not
            worth permanent screen space. It renders nothing until the numbers exist,
            so a failed read degrades to exactly the old inbox rather than an empty box. */}
        {attentionMetrics ? <AttentionLedger metrics={attentionMetrics} tr={tr} /> : null}
      </div>
    );
  }

  // Overview (default). Order is by how fast each part can be read: the picture of where
  // the work stands, then the three lines of what happens next, and only then the prose —
  // which starts folded, because background and history are looked up, not re-read.
  return (
    <div className="wd-stack">
      <section className="wd-bp-card" data-testid="wd-blueprint-card">
        <BlueprintView
          architecture={architecture}
          delegations={delegations}
          sessions={sessions}
          readOnly={readOnly}
          onMark={(updates) => blueprintActions.mark.mutate(updates)}
          // No main conversation, nobody to ask: the buttons are simply not offered.
          onAskAgent={mainSessionId ? (kind) => blueprintActions.ask.mutate(kind) : undefined}
          asking={blueprintActions.ask.isPending}
          hasPendingDraft={!!pendingDraft}
          onEdit={() => setArchitectureEditorId(contextId!)}
          // A card is read and acted on in ONE place, the work tab, so the map links there
          // instead of growing a second card view.
          onOpenTasks={() => setSection("work")}
          onOpenSession={(sessionId) => void openConversation(sessionId)}
          tr={tr}
          trLabel={trLabel}
        />
        {/* Drafts the agent saved and the owner has not ruled on: they belong next to the
            map they would replace. */}
        <ArchitectureDeliveries contextId={contextId!} revision={architecture?.revision ?? 0} />
        {architectureEditorId === contextId && <ArchitectureEditorModal
          key={contextId}
          architecture={architecture}
          saving={data.architectureMutation.isPending}
          onCancel={() => setArchitectureEditorId(null)}
          onSave={(nodes, edges, revision) => data.architectureMutation.mutate({ nodes, edges, revision }, {
            onSuccess: () => setArchitectureEditorId((current) => current === contextId ? null : current),
          })}
          tr={tr}
          trLabel={trLabel}
        />}
      </section>
      <OverviewPanel
        contextId={contextId!}
        background={selected!.background}
        goal={selected!.goal}
        checkpoint={selected!.checkpoint}
        focusChanges={focusChanges}
        lastSeenAt={lastSeenAt}
        readOnly={readOnly}
        markSeenPending={data.markSeenMutation.isPending}
        onMarkSeen={() => data.markSeenMutation.mutate()}
        onPatchContext={(patch) => data.patchContextMutation.mutateAsync({ id: selected!.id, version: selected!.version, ...patch })}
        onPatchCheckpoint={(patch) => data.checkpointMutation.mutateAsync(patch)}
        tr={tr}
      >
        <WorkEmployee key={contextId} contextId={contextId!} readOnly={readOnly} mainSessionId={mainSessionId} />
      </OverviewPanel>
      <FoldCard
        defaultOpen={false}
        openLabel={tr("foldExpand")}
        closeLabel={tr("foldCollapse")}
        className="wd-relations-card"
        title={<Space size={6}><LinkOutlined aria-hidden="true" />{tr("relationsTitle")}<span className="wd-muted">{relations.length}</span></Space>}
        extra={<Button size="small" disabled={readOnly} onClick={() => openEditor("relation")}>{tr("addRelation")}</Button>}
      >
        {relationList()}
      </FoldCard>
      <Space wrap className="wd-lifecycle">{readOnly
        ? <Button size="small" onClick={() => data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: "active" })}>{tr("restore")}</Button>
        : <>
          <Button size="small" type="text" onClick={() => data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: selected!.status === "active" ? "paused" : "active" })}>{tr(selected!.status === "active" ? "pause" : "resume")}</Button>
          <Button size="small" type="text" danger onClick={() => { if (window.confirm(tr("archive"))) data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: "archived" }); }}>{tr("archive")}</Button>
        </>}
      </Space>
    </div>
  );

  function planBoard() {
    return (
      <>
        <SectionHead
          icon={<ProfileOutlined aria-hidden="true" />}
          title={tr("todoTitle")}
          hint={<InfoHint title={tr("showHint")} text={tr("inlineHint")} />}
          actions={<Typography.Text type="secondary">{tr("pendingCount", { count: todos.filter((item) => item.status !== "done").length })}</Typography.Text>}
        />
        <TodoBoard
          todos={todos}
          readOnly={readOnly}
          onCreate={(input: WorkTodoInput) => data.todoCreateMutation.mutateAsync(input)}
          onPatch={(todo: WorkTodo, patch) => data.todoPatchMutation.mutateAsync({ todo, patch })}
          onDelete={(todo: WorkTodo) => data.todoDeleteMutation.mutateAsync(todo)}
        />
      </>
    );
  }

  function delegationBoard() {
    // Filtered, never re-sorted: the delegations arrive newest-first from the API and
    // a status filter must not shuffle that order.
    const visibleDelegations = filterDelegationsByStatus(delegations, delegationFilter);
    return (
      <>
        <SectionHead
          icon={<ProfileOutlined aria-hidden="true" />}
          title={tr("tasks")}
          hint={<InfoHint title={tr("taskBoundary")} text={tr("delegationHint")} />}
          actions={<Button size="small" type="primary" icon={<PlusOutlined aria-hidden="true" />} disabled={readOnly} onClick={() => openEditor("delegate")}>{tr("delegate")}</Button>}
        />
        {/* The filter sits directly under the section head, above the list: the top of
            the board is where the eye lands, and it is the only place it stays visible
            while scrolling a long list. Hidden when there is nothing to filter, so an
            empty board does not spend a row on a useless control. */}
        {delegations.length > 0 ? (
          <Segmented<DelegationStatusFilter>
            className="wd-status-filter"
            size="small"
            block
            aria-label={tr("delegationFilterLabel")}
            value={delegationFilter}
            onChange={setDelegationFilter}
            options={DELEGATION_STATUS_FILTERS.map((value) => ({
              value,
              label: value === "all" ? tr("delegationFilterAll") : trLabel("cardStatus", value),
            }))}
          />
        ) : null}
        {/* Two distinct empty states. "No cards at all" is the existing message; a
            filtered-out list gets its own text naming the filter as the cause, because
            an identical message would read as "your cards are gone". */}
        {delegations.length === 0 ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noTasks")} /> : null}
        {delegations.length > 0 && visibleDelegations.length === 0 ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("delegationFilterEmpty")} /> : null}
        {visibleDelegations.map((delegation) => {
          const card = delegation.card ?? undefined;
          const executionSession = card?.executions?.at(-1)?.host?.session_id;
          // One row per delegated card, FOLDED by default. The body is the acceptance
          // package (run summary, per-item evidence, touched paths, open questions);
          // several expanded cards in the dock's width read as a wall of text. The frozen
          // delegation pack is deliberately not a fallback body: it is a 36k–50k char JSON
          // document, and a card with nothing structured to show says so in one line.
          return <DelegationCard
            key={delegation.id}
            delegation={delegation}
            card={card}
            readOnly={readOnly}
            statusColor={card ? (cardStatusColor[card.status] ?? "default") : "default"}
            executionSession={executionSession}
            tr={tr}
            trLabel={trLabel}
            onOpenExecution={executionSession ? () => void openConversation(executionSession) : undefined}
            onExecute={card ? () => data.executeMutation.mutate(card.id) : undefined}
            onReview={card ? (action) => {
              if (action === "complete") {
                // The server's CompleteCard gate refuses an acceptance while checklist
                // items are unchecked unless force is set. Rejecting silently (which is
                // what happened before: the mutation sent no force, so the request just
                // failed) told the user nothing, and left the task board as the only place
                // that could accept such a card. Ask here instead, then pass force.
                const checks = card.checklist ?? [];
                const done = checks.filter((item) => item.done).length;
                if (done < checks.length) {
                  Modal.confirm({
                    // The desktop is a Drawer at zIndex 1300 (WorkDesktopPanel), and a
                    // default Modal.confirm sits at 1000 — it would open BEHIND the panel
                    // the user clicked in, which reads as "the button does nothing".
                    zIndex: 1300,
                    title: tr("acceptForceTitle"),
                    content: tr("acceptForceContent", { done, total: checks.length }),
                    okText: tr("acceptForceOk"),
                    cancelText: tr("cancel"),
                    okButtonProps: { danger: true },
                    onOk: () => data.reviewCardMutation.mutate({ cardId: card.id, version: card.version, action: "complete", force: true }),
                  });
                  return;
                }
                data.reviewCardMutation.mutate({ cardId: card.id, version: card.version, action: "complete", force: false });
                return;
              }
              data.reviewCardMutation.mutate({ cardId: card.id, version: card.version, action: "reject", reason: tr("reviewReject") });
            } : undefined}
            // Whether either control is even offered is decided INSIDE the card by the
            // shared gate (lib/taskboardExecution), from the LATEST execution. The
            // mutations only carry the id the card resolved, so this call site cannot
            // drift from that rule.
            onCancelExecution={card ? (executionId) => data.cancelExecutionMutation.mutate({ cardId: card.id, executionId }) : undefined}
            onRecoverExecution={card ? (executionId, message) => data.recoverExecutionMutation.mutate({ cardId: card.id, executionId, message }) : undefined}
            cancelling={data.cancelExecutionMutation.isPending}
            recovering={data.recoverExecutionMutation.isPending}
          />;
        })}
      </>
    );
  }

  function conversationBoard() {
    return (
      <>
        <SectionHead
          icon={<CommentOutlined aria-hidden="true" />}
          title={tr("conversations")}
          hint={<InfoHint title={tr("showHint")} text={tr("topicHint")} />}
          actions={<>
            <LinkSessionPicker contextId={contextId!} linkedIds={sessions.map((item) => item.session_id)} disabled={readOnly} onLinked={data.invalidateDetail} />
            <Button size="small" type="primary" icon={<PlusOutlined aria-hidden="true" />} disabled={readOnly} onClick={() => openEditor("session")}>{tr("newSession")}</Button>
          </>}
        />
        {sessions.length ? <div className="wd-topic-records">{sessions.map((link) => (
          <div className="wd-session-row" key={link.id}>
            <InlineEdit className="wd-title-edit" ariaLabel={tr("topicName")} editIconLabel={tr("editTopic")} value={link.topic} disabled={readOnly} required render={(value) => <span>{value || tr("topicName")}</span>} onSave={(next) => data.topicMutation.mutateAsync({ sessionId: link.session_id, topic: next })} />
            {/* Same rule as the rail's sub-row: the execution-Agent role is an icon whose
                meaning lives in a tooltip, so the row does not spend width on a word. The
                icon carries meaning, so it gets an accessible name instead of aria-hidden. */}
            <Space>{link.role === "lead" && <Tag color="blue">{tr("mainConversation")}</Tag>}{link.role === "worker" && (
              <Tooltip title={tr("workerConversation")}>
                <RobotOutlined className="wd-role-icon" aria-label={tr("workerConversation")} data-testid="wd-role-worker" />
              </Tooltip>
            )}</Space>
            <div className="wd-muted wd-wrap">{link.session_id}</div>
            <Space size={4} wrap>
              <Button size="small" icon={<CommentOutlined aria-hidden="true" />} onClick={() => void openConversation(link.session_id)}>{tr("openConversation")}</Button>
              {!readOnly && link.role !== "worker" && link.role !== "lead" && <Button size="small" loading={data.mainSessionMutation.isPending} onClick={() => data.mainSessionMutation.mutate(link.session_id)}>{tr("setMainConversation")}</Button>}
              {!readOnly && <Button size="small" danger onClick={() => { if (window.confirm(tr("unlinkConfirm"))) data.unlinkSessionMutation.mutate(link.session_id); }}>{tr("unlinkSession")}</Button>}
            </Space>
          </div>
        ))}</div> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noSessions")} />}
      </>
    );
  }

  function resourceBoard() {
    return (
      <>
        <SectionHead
          icon={<LinkOutlined aria-hidden="true" />}
          title={tr("resourcesTitle")}
          hint={<InfoHint title={tr("showHint")} text={tr("resourceHint")} />}
          actions={<Button size="small" disabled={readOnly} onClick={() => openEditor("resource")}>{tr("addResource")}</Button>}
        />
        <ResourceChips
          resources={contextResources}
          readOnly={readOnly}
          onUpdate={(resource, patch) => data.resourceUpdateMutation.mutateAsync({ resource, patch })}
          onRemove={(resource) => { if (window.confirm(tr("removeResourceConfirm"))) data.removeResourceMutation.mutate(resource.id); }}
        />
      </>
    );
  }

  function relationList() {
    if (!relations.length) return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noRelations")} />;
    return relations.map((relation) => {
      const otherId = otherSide(relation, contextId!);
      const other = contexts.find((item) => item.id === otherId);
      const directed = relation.kind === "depends_on";
      const label = (id: string) => (id === contextId ? selected!.title : contexts.find((item) => item.id === id)?.title ?? id);
      return <div className="wd-relation" key={relation.id}>
        <Tag color={directed ? "orange" : "default"}>{trLabel("relationKind", relation.kind)}</Tag>
        {directed && <div className="wd-muted">{label(relation.from_id)} → {label(relation.to_id)}</div>}
        <Button type="link" disabled={!other} onClick={() => other && setContextId(other.id)}>{other?.title ?? otherId} <ArrowRightOutlined aria-hidden="true" /></Button>
        {relation.condition && <div className="wd-muted">{relation.condition}</div>}
        {!readOnly && <Button size="small" danger onClick={() => data.removeRelationMutation.mutate(relation.id)}>{tr("removeRelation")}</Button>}
      </div>;
    });
  }
}
