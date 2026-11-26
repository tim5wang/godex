import { useState, type ReactNode } from "react";
import { Button, Card, Empty, Input, Select, Space, Spin, Tag, Timeline, Typography } from "antd";
import {
  ApartmentOutlined,
  ArrowRightOutlined,
  ClockCircleOutlined,
  CommentOutlined,
  FileTextOutlined,
  FolderOutlined,
  LinkOutlined,
  ProfileOutlined,
  PlusOutlined,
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
import { ArchitectureEditorModal } from "./ArchitectureEditorModal";
import { ArchitectureDeliveries } from "./ArchitectureDeliveries";
import { WorkEmployee } from "./WorkEmployee";
import { FoldCard } from "./workDesktopFold";
import { LinkSessionPicker } from "./LinkSessionPicker";
import { OverviewPanel } from "./OverviewPanel";
import { ResourceChips } from "./ResourceChips";
import { TodoBoard } from "./TodoBoard";
import { formatTimestamp, otherSide } from "./workDesktopView";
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
 * The fusion moved the standalone desktop page's panels here (OverviewPanel,
 * TodoBoard, KnowledgeCard, ResourceChips, AttentionInbox) rather than
 * reimplementing them, so every board still edits in place exactly as before and
 * there is no second copy to drift. Only one board is mounted at a time, which is
 * why this is a switch and not six always-rendered sections.
 */
export function WorkDesktopSectionBoard(props: { section: string; data: WorkDesktopData }) {
  const [showArchivedFacts, setShowArchivedFacts] = useState(false);
  const [factStatus, setFactStatus] = useState("all");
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

  if (props.section === "plan") {
    return (
      <div className="wd-stack">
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

  if (props.section === "delegations") {
    return (
      <div className="wd-stack">
        <SectionHead
          icon={<ProfileOutlined aria-hidden="true" />}
          title={tr("tasks")}
          hint={<InfoHint title={tr("taskBoundary")} text={tr("delegationHint")} />}
          actions={<Button size="small" type="primary" icon={<PlusOutlined aria-hidden="true" />} disabled={readOnly} onClick={() => openEditor("delegate")}>{tr("delegate")}</Button>}
        />
        {delegations.length ? delegations.map((delegation) => {
          const card = delegation.card ?? undefined;
          const executionSession = card?.executions?.at(-1)?.host?.session_id;
          // One row per delegated card, FOLDED by default. The body is the acceptance
          // package (run summary, per-item evidence, touched paths, open questions);
          // several expanded cards in the dock's width read as a wall of text.
          // NOTE the removed `fallback={delegation.pack}`: pack is the frozen delegation
          // snapshot, a JSON document measured at 36k–50k chars, and rendering it was
          // what made one card taller than the viewport whenever the card had no
          // checklist. A card with nothing structured to show now says so in one line.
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
                data.reviewCardMutation.mutate({ cardId: card.id, version: card.version, action: "complete" });
                return;
              }
              data.reviewCardMutation.mutate({ cardId: card.id, version: card.version, action: "reject", reason: tr("reviewReject") });
            } : undefined}
          />;
        }) : <Empty description={tr("noTasks")} />}
      </div>
    );
  }

  if (props.section === "timeline") {
    return (
      <div className="wd-stack">
        <SectionHead icon={<ClockCircleOutlined aria-hidden="true" />} title={tr("timeline")} hint={<InfoHint title={tr("showHint")} text={tr("timelineHint")} />} />
        {events.length ? <Timeline items={events.map((event) => ({ content: <WorkEventEntry contextId={contextId!} event={event} /> }))} /> : <Empty description={tr("noChanges")} />}
      </div>
    );
  }

  if (props.section === "resources") {
    return (
      <div className="wd-stack">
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
      </div>
    );
  }

  if (props.section === "conversations") {
    return (
      <div className="wd-stack">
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
            <Space>{link.role === "lead" && <Tag color="blue">{tr("mainConversation")}</Tag>}{link.role === "worker" && <Tag>{tr("workerConversation")}</Tag>}</Space>
            <div className="wd-muted wd-wrap">{link.session_id}</div>
            <Space size={4} wrap>
              <Button size="small" icon={<CommentOutlined aria-hidden="true" />} onClick={() => void openConversation(link.session_id)}>{tr("openConversation")}</Button>
              {!readOnly && link.role !== "worker" && link.role !== "lead" && <Button size="small" loading={data.mainSessionMutation.isPending} onClick={() => data.mainSessionMutation.mutate(link.session_id)}>{tr("setMainConversation")}</Button>}
              {!readOnly && <Button size="small" danger onClick={() => { if (window.confirm(tr("unlinkConfirm"))) data.unlinkSessionMutation.mutate(link.session_id); }}>{tr("unlinkSession")}</Button>}
            </Space>
          </div>
        ))}</div> : <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={tr("noSessions")} />}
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

  // overview (default): the desktop's own summary + relationships + lifecycle.
  return (
    <div className="wd-stack">
      <div className="wd-stat-row">
        <span><FolderOutlined aria-hidden="true" /> {tr("resourcesCount", { count: contextResources.length })}</span>
        <span><CommentOutlined aria-hidden="true" /> {tr("sessionsCount", { count: sessions.length })}</span>
        <span><ProfileOutlined aria-hidden="true" /> {tr("tasksCount", { count: delegations.length })}</span>
        <span><ClockCircleOutlined aria-hidden="true" /> {tr("savedAt")} · {formatTimestamp(selected!.checkpoint.created_at) || tr("noItems")}</span>
      </div>
      {/* The blueprint comes FIRST, before any of the prose cards: the complaint that
          started this was that the overview opened onto paragraphs. A map answers "what
          is this stream and what is happening in it" before the reader commits to
          reading, and every node clicking through to the real card keeps it a map of the
          work rather than a decoration.
          Folded by default would hide the one thing this board exists for; it is open,
          and the other sections keep their own folds. */}
      <FoldCard
        openLabel={tr("foldExpand")}
        closeLabel={tr("foldCollapse")}
        className="wd-blueprint-card"
        title={<Space size={6}><ApartmentOutlined aria-hidden="true" />{tr("blueprintTitle")}<InfoHint title={tr("blueprintTitle")} text={tr("blueprintHint")} /></Space>}
      >
        <BlueprintView
          streamTitle={selected!.title}
          delegations={delegations}
          sessions={sessions}
          nextActions={selected!.checkpoint.next_actions ?? []}
          // Declared architecture wins over deriving one from the work. Undefined here means
          // the stream has not declared any yet, and the map says so in its hint.
          architecture={architecture}
          // Freezing the derived skeleton is what turns the map into an authored artifact;
          // the mutation replaces the whole document and the detail invalidation redraws it.
          onDeclare={(nodes) => data.architectureMutation.mutate({ nodes, revision: architecture?.revision ?? 0 })}
          onEdit={() => setArchitectureEditorId(contextId!)}
          // Clicking a task in the module panel opens the board that owns it. The card
          // itself is not opened from here: its detail (evidence, acceptance) lives in the
          // 委派 board, so switching there keeps ONE place where a card is read and acted on.
          onOpenCard={() => setSection("delegations")}
          onOpenSession={(sessionId) => void openConversation(sessionId)}
          tr={tr}
          trLabel={trLabel}
        />
        <ArchitectureDeliveries contextId={contextId!} />
        {/* Lives inside the fold, next to the map it edits: the editor is only meaningful in
            the context of this stream's architecture. */}
        {architectureEditorId === contextId && <ArchitectureEditorModal
          key={contextId}
          architecture={architecture}
          saving={data.architectureMutation.isPending}
          onCancel={() => setArchitectureEditorId(null)}
          onSave={(nodes, revision) => data.architectureMutation.mutate({ nodes, revision }, {
            onSuccess: () => setArchitectureEditorId((current) => current === contextId ? null : current),
          })}
          tr={tr}
          trLabel={trLabel}
        />}
      </FoldCard>
      <WorkEmployee key={contextId} contextId={contextId!} readOnly={readOnly} />
      <OverviewPanel
        contextId={contextId!}
        background={selected!.background}
        goal={selected!.goal}
        checkpoint={selected!.checkpoint}
        events={events}
        focusChanges={focusChanges}
        lastSeenAt={lastSeenAt}
        readOnly={readOnly}
        markSeenPending={data.markSeenMutation.isPending}
        onMarkSeen={() => data.markSeenMutation.mutate()}
        onPatchContext={(patch) => data.patchContextMutation.mutateAsync({ id: selected!.id, version: selected!.version, ...patch })}
        onPatchCheckpoint={(patch) => data.checkpointMutation.mutateAsync(patch)}
        tr={tr}
      />
      <Card size="small" title={<Space size={6}><LinkOutlined aria-hidden="true" />{tr("relationsTitle")}</Space>} extra={<Button size="small" disabled={readOnly} onClick={() => openEditor("relation")}>{tr("addRelation")}</Button>}>
        {relationList()}
      </Card>
      <Card size="small"><Space wrap>{readOnly
        ? <Button onClick={() => data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: "active" })}>{tr("restore")}</Button>
        : <>
          <Button onClick={() => data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: selected!.status === "active" ? "paused" : "active" })}>{tr(selected!.status === "active" ? "pause" : "resume")}</Button>
          <Button danger onClick={() => { if (window.confirm(tr("archive"))) data.patchContextMutation.mutate({ id: selected!.id, version: selected!.version, status: "archived" }); }}>{tr("archive")}</Button>
        </>}
      </Space></Card>
    </div>
  );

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
