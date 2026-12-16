import { App as AntApp, Avatar, Button, Empty, Space, Tag, Tooltip, Typography } from "antd";
import { Fragment, memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircleFilled,
  CheckSquareOutlined,
  CloseCircleFilled,
  CommentOutlined,
  CopyOutlined,
  DownOutlined,
  EditOutlined,
  ForkOutlined,
  LoadingOutlined,
  RightOutlined,
  RobotOutlined,
  SaveOutlined,
  UserOutlined,
  WarningOutlined,
} from "@ant-design/icons";
import { Bubble, type BubbleItemType } from "@ant-design/x";
import { AttachmentList } from "./AttachmentList";
import { ChangesCard } from "./ChangesCard";
import { MarkdownContent } from "./MarkdownContent";
import { SubagentCard } from "./SubagentCard";
import { TodoCard } from "./TodoCard";
import { ToolDetails } from "./ToolDetails";
import { TTSPlayButton } from "./TTSPlayButton";
import { UiCardView, type UiCardData } from "./UiCardView";
import { useI18n } from "../i18n";
import { createPreviewImageResolver } from "../lib/previewUrl";
import { writeClipboardText } from "../lib/clipboard";
import { formatDurationMs, shortTurnId } from "../lib/timelineUtils";
import { toolIntent, toolOutcomeNote, isTechnicalSubject } from "./toolIntent";
import { splitTurnSegments } from "../store/chatFeedUtils";
import type { FeedItem, FeedSegment } from "../lib/types";

interface MessageFeedV2Props {
  items: FeedItem[];
  onToggleTool: (id: string) => void;
  onSaveToNote?: (item: FeedItem) => void;
  savingToNote?: boolean;
  hasNoteContext?: boolean;
  /** Session workspace root — enables the “Changed files” card + git diff. */
  workspaceDir?: string;
  /** Web token for authenticated git/file requests. */
  token?: string | null;
  /** Opens a changed file in the Files dock panel. */
  onOpenInFiles?: (path: string) => void;
  /**
   * Handles a link clicked in message prose (URL -> Preview dock, workspace
   * file -> Files dock). Returning false leaves the anchor's new-window
   * behaviour untouched. Absent, every link keeps opening a new window.
   */
  onOpenLink?: (href: string) => boolean | void;
  /** Submit a ui_card interaction value back to the running session. */
  onSubmitCard?: (value: string) => void;
  /** 语音已启用（meta.voice_enabled），控制消息 TTS 播放按钮显隐。 */
  voiceEnabled?: boolean;
  /** 从某条消息（turn）fork 出新 session。 */
  onForkTurn?: (item: FeedItem) => void;
  /** 重新编辑发送某条 user 消息（stop 后编辑重发场景）。 */
  onEditMessage?: (item: FeedItem) => void;
  /** Agent template identity (talent market): assistant avatars/headers. */
  botName?: string;
  botAvatar?: string;
  botColor?: string;
  /** 是否有会话正在运行（用于 turn 过程区默认展开/折叠）。 */
  running?: boolean;
  /** 当前正在运行的 turn id（用于判定某 turn 是否执行中）。 */
  activeTurnId?: string;
}

/**
 * Chat V2 message feed: assistant turns are pre-grouped (see
 * groupFeedItemsIntoTurns) so a single bubble interleaves text, compact tool
 * rows and todo cards in chronological order. Tool calls render as single-line
 * rows that expand in place, keeping the conversation scannable.
 */
export function MessageFeedV2({ items, onToggleTool, onSaveToNote, savingToNote = false, hasNoteContext = false, workspaceDir, token, onOpenInFiles, onOpenLink, onSubmitCard, voiceEnabled = false, onForkTurn, onEditMessage, botName, botAvatar, botColor, running = false, activeTurnId }: MessageFeedV2Props) {
  const { message } = AntApp.useApp();
  const { t } = useI18n();

  const copyItem = useCallback(
    async (item: FeedItem) => {
      const text = copyTextForItem(item);
      if (!text) {
        return;
      }
      try {
        await writeClipboardText(text);
        void message.success(t("chat.copied"));
      } catch {
        void message.error(t("chat.copyFailed"));
      }
    },
    [message, t],
  );

  // Latest-ref indirection: ChatPageView rebuilds these callbacks on every
  // render. Exposing stable references lets the memoized FeedItemBody/turn
  // subtrees skip re-rendering for unchanged items, while every call still
  // reads the newest closure through the ref (behavior stays identical).
  const latestCallbacks = useRef({ onToggleTool, onSaveToNote, onOpenInFiles, onOpenLink, onSubmitCard, onForkTurn, onEditMessage });
  latestCallbacks.current = { onToggleTool, onSaveToNote, onOpenInFiles, onOpenLink, onSubmitCard, onForkTurn, onEditMessage };
  const stableOnToggleTool = useCallback((id: string) => latestCallbacks.current.onToggleTool(id), []);
  const stableOnSaveToNote = useCallback((item: FeedItem) => latestCallbacks.current.onSaveToNote?.(item), []);
  const stableOnOpenInFiles = useCallback((path: string) => latestCallbacks.current.onOpenInFiles?.(path), []);
  const stableOnOpenLink = useCallback((href: string) => latestCallbacks.current.onOpenLink?.(href), []);
  const stableOnSubmitCard = useCallback((value: string) => latestCallbacks.current.onSubmitCard?.(value), []);
  const stableOnForkTurn = useCallback((item: FeedItem) => latestCallbacks.current.onForkTurn?.(item), []);
  const stableOnEditMessage = useCallback((item: FeedItem) => latestCallbacks.current.onEditMessage?.(item), []);
  // Stable wrappers must not advertise actions absent from the session driver.
  const hasSaveHandler = Boolean(onSaveToNote);
  const hasForkHandler = Boolean(onForkTurn);
  const hasEditHandler = Boolean(onEditMessage);
  const latestTurnItemID = useMemo(
    () => [...items].reverse().find((item) => Boolean(item.segments?.length) && !item.archiveOnly)?.id ?? null,
    [items],
  );

  // Prose in the feed can point at workspace images ("![fix](docs/fix.png)").
  // Without a resolver those srcs stay relative and never load, so route them
  // through the same preview static helper the Files surfaces use. The base is
  // the session workspace root (that is what `workspaceDir` is), not the
  // directory of any one file; absent it, the resolver still builds `/api/...`
  // and lets the server pick the default workspace.
  const resolveImageUrl = useMemo(
    () =>
      createPreviewImageResolver({
        baseDir: ".",
        root: workspaceDir && workspaceDir !== "." ? workspaceDir : null,
        token,
      }),
    [workspaceDir, token],
  );

  // Rebuild the bubble list only when the feed or a rendering-relevant prop
  // actually changes; a re-render caused by unrelated props (e.g. `running`
  // flipping) no longer recreates every bubble element.
  const bubbleItems: BubbleItemType[] = useMemo(() => {
    if (items.length === 0) {
      return [];
    }
    return items.map((item) => ({
      key: item.id,
      role: item.kind === "user" ? "user" : item.kind === "subagent" || item.kind === "todo" || item.kind === "tool" ? "tool" : "ai",
      content: (
        <FeedItemBody
          item={item}
          onToggleTool={stableOnToggleTool}
          onCopyItem={copyItem}
          copyLabel={t("chat.copyMessage")}
          saveLabel={hasNoteContext ? t("chat.saveToCurrentNote") : t("chat.saveAsNote")}
          onSaveToNote={hasSaveHandler ? stableOnSaveToNote : undefined}
          savingToNote={savingToNote}
          workspaceDir={workspaceDir}
          token={token}
          resolveImageUrl={resolveImageUrl}
          onOpenInFiles={stableOnOpenInFiles}
          onOpenLink={stableOnOpenLink}
          onSubmitCard={stableOnSubmitCard}
          voiceEnabled={voiceEnabled}
          onForkTurn={hasForkHandler ? stableOnForkTurn : undefined}
          onEditMessage={hasEditHandler ? stableOnEditMessage : undefined}
          isLatestTurn={item.id === latestTurnItemID}
          running={running}
          activeTurnId={activeTurnId}
        />
      ),
      header: item.kind === "subagent" || item.kind === "todo" || item.kind === "tool" || item.kind === "side_question" ? undefined : renderHeader(item, botName, t),
      avatar: renderAvatar(item, { name: botName, avatar: botAvatar, color: botColor }),
      rootClassName: `chat-feed-v2-bubble chat-feed-v2-bubble-${item.kind}${item.segments ? " chat-feed-v2-bubble-turn" : ""}`,
      variant: item.kind === "user" ? "filled" : "borderless",
      shape: "corner",
    }));
  }, [items, stableOnToggleTool, stableOnSaveToNote, stableOnOpenInFiles, stableOnOpenLink, stableOnSubmitCard, stableOnForkTurn, stableOnEditMessage, hasSaveHandler, hasForkHandler, hasEditHandler, copyItem, savingToNote, hasNoteContext, workspaceDir, token, resolveImageUrl, voiceEnabled, running, activeTurnId, botName, botAvatar, botColor, t, latestTurnItemID]);

  if (items.length === 0) {
    return <Empty description="No messages yet" image={Empty.PRESENTED_IMAGE_SIMPLE} />;
  }

  return (
    <Bubble.List
      className="chat-feed-v2"
      items={bubbleItems}
      autoScroll
      role={{
        user: { placement: "end" },
        ai: { placement: "start" },
        tool: { placement: "start", variant: "borderless" },
        system: { placement: "start" },
      }}
    />
  );
}

const FeedItemBody = memo(function FeedItemBody({
  item,
  onToggleTool,
  onCopyItem,
  copyLabel,
  saveLabel,
  onSaveToNote,
  savingToNote,
  workspaceDir,
  token,
  resolveImageUrl,
  onOpenInFiles,
  onOpenLink,
  onSubmitCard,
  voiceEnabled,
  onForkTurn,
  onEditMessage,
  isLatestTurn = false,
  running = false,
  activeTurnId,
}: {
  item: FeedItem;
  onToggleTool: (id: string) => void;
  onCopyItem: (item: FeedItem) => void;
  copyLabel: string;
  saveLabel: string;
  onSaveToNote?: (item: FeedItem) => void;
  savingToNote: boolean;
  workspaceDir?: string;
  token?: string | null;
  /** Rewrites workspace-relative markdown image srcs; see MessageFeedV2. */
  resolveImageUrl?: (src: string) => string;
  onOpenInFiles?: (path: string) => void;
  onOpenLink?: (href: string) => boolean | void;
  onSubmitCard?: (value: string) => void;
  voiceEnabled?: boolean;
  onForkTurn?: (item: FeedItem) => void;
  onEditMessage?: (item: FeedItem) => void;
  isLatestTurn?: boolean;
  running?: boolean;
  activeTurnId?: string;
}) {
  const { t } = useI18n();
  const onSubmitCardForItem = item.archiveOnly ? undefined : onSubmitCard;
  // Grouped assistant turn: the process (thinking + tool calls) collapses as a
  // whole after the turn finishes (while it runs it stays expanded), and each
  // thinking segment can additionally be collapsed to a single line. The final
  // answer text always stays visible.
  if (item.segments?.length || item.delivery?.text) {
    // Trailing wrap-up lines (the "…记完台账，无新请求。" kind that follows a
    // work_context checkpoint/ack) must not take the answer slot; see splitTurnSegments.
    const segments = item.segments ?? [];
    const { process, answer } = splitTurnSegments(segments);
    const deliveredText = item.delivery?.text;
    const processSegments = deliveredText
      ? process.filter((segment) => segment.type !== "text" || segment.thinking || !deliveredText.includes(segment.text?.trim() ?? ""))
      : process;
    const answerSegments: FeedSegment[] = deliveredText
      ? [{ type: "text", text: deliveredText }, ...answer.filter((segment) => segment.type !== "text")]
      : answer;
    const hasProcess = processSegments.some((segment) => segment.type !== "text" || segment.thinking);
    // Plain text-only turn (no thinking/tools): nothing to fold, so render every remaining
    // segment with the original divider-based layout. Concatenating the split's two halves
    // equals the filtered segment list, which keeps the bookkeeping calls out here too.
    if (!hasProcess) {
      const visible = [...processSegments, ...answerSegments];
      return (
        <div className="chat-feed-v2-turn">
          {visible.map((segment, index) => (
            <Fragment key={segmentKey(segment, index)}>
              {shouldShowTurnDivider(visible, index) ? <hr className="chat-feed-v2-divider" /> : null}
              <TurnSegment segment={segment} onToggleTool={onToggleTool} onOpenLink={onOpenLink} onSubmitCard={onSubmitCardForItem} resolveImageUrl={resolveImageUrl} />
            </Fragment>
          ))}
          {item.attachments?.length ? <AttachmentList attachments={item.attachments} /> : null}
          <ChangesCard segments={segments} workspaceDir={workspaceDir} token={token} isLatestTurn={isLatestTurn} onOpenInFiles={onOpenInFiles} />
          <TurnActions item={item} onCopy={() => onCopyItem(item)} copyLabel={copyLabel} saveLabel={saveLabel} onSaveToNote={onSaveToNote} savingToNote={savingToNote} token={token} voiceEnabled={voiceEnabled} onForkTurn={item.archiveOnly ? undefined : onForkTurn} />
        </div>
      );
    }
    const toolCount = processSegments.filter((segment) => segment.type === "tool").length;
    // "消息" = assistant text segments in the process (thinking bubbles + the
    // short process-text segments streamed between tool calls).
    const messageCount = processSegments.filter((segment) => segment.type === "text").length;
    return (
      <div className="chat-feed-v2-turn">
        <TurnProcess
          segments={processSegments}
          toolCount={toolCount}
          messageCount={messageCount}
          isActive={Boolean(running && activeTurnId && item.turnId && item.turnId === activeTurnId)}
          onToggleTool={onToggleTool}
          onOpenLink={onOpenLink}
          onSubmitCard={onSubmitCardForItem}
          resolveImageUrl={resolveImageUrl}
        />
        {answerSegments.length > 0 ? (
          <>
            <hr className="chat-feed-v2-divider" />
            {answerSegments.map((segment, index) => (
              <TurnSegment key={segmentKey(segment, index)} segment={segment} onToggleTool={onToggleTool} onOpenLink={onOpenLink} onSubmitCard={onSubmitCardForItem} resolveImageUrl={resolveImageUrl} />
            ))}
          </>
        ) : null}
        {item.attachments?.length ? <AttachmentList attachments={item.attachments} /> : null}
        <ChangesCard segments={segments} workspaceDir={workspaceDir} token={token} isLatestTurn={isLatestTurn} onOpenInFiles={onOpenInFiles} />
        <TurnActions item={item} onCopy={() => onCopyItem(item)} copyLabel={copyLabel} saveLabel={saveLabel} onSaveToNote={onSaveToNote} savingToNote={savingToNote} token={token} voiceEnabled={voiceEnabled} onForkTurn={item.archiveOnly ? undefined : onForkTurn} />
      </div>
    );
  }

  if (item.kind === "tool") {
    const card = parseUiCardOutput(item);
    if (card && onSubmitCardForItem) {
      return (
        <div className="chat-feed-v2-uicard">
          <UiCardView card={card} onSubmitCard={onSubmitCardForItem} />
        </div>
      );
    }
    return <ToolCallRow item={item} onToggle={() => onToggleTool(item.id)} />;
  }
  if (item.kind === "todo") {
    return <TodoCard item={item} />;
  }
  if (item.kind === "subagent") {
    return <SubagentCard item={item} onToggle={() => onToggleTool(item.id)} />;
  }
  if (item.kind === "summary") {
    return <CompactionSummary item={item} />;
  }
  if (item.kind === "side_question") {
    return <SideQuestionFeedCard item={item} />;
  }

  const copyable = Boolean(copyTextForItem(item));
  const canSaveToNote = Boolean(onSaveToNote && item.kind === "assistant" && item.body.trim());
  const canEditResend = Boolean(onEditMessage && !item.archiveOnly && item.kind === "user" && item.body.trim());
  const inFlight = item.status === "sending" || item.status === "running";
  return (
    <div className="message-copy-frame chat-feed-v2-plain">
      <Space direction="vertical" size={10} style={{ width: "100%" }}>
        {item.body ? <MarkdownContent content={item.body} forceMarkdown={item.kind === "user"} resolveImageUrl={resolveImageUrl} onOpenLink={onOpenLink} /> : null}
        {item.attachments?.length ? <AttachmentList attachments={item.attachments} /> : null}
        {inFlight ? (
          <Space size={6}>
            <LoadingOutlined spin />
            <Typography.Text type="secondary">
              {item.kind === "user" ? t("chat.sendingMessage") : t("chat.runningCommand", { name: item.title })}
            </Typography.Text>
          </Space>
        ) : null}
      </Space>
      {copyable || canSaveToNote || canEditResend ? (
        <Space className="message-action-buttons" size={2}>
          {(item.turnId || item.timestamp) && (item.kind === "user" || item.kind === "assistant") ? (
            <Typography.Text className="chat-feed-v2-meta" type="secondary">
              {item.turnId ? shortTurnId(item.turnId) : ""}
              {item.turnId && item.timestamp ? " · " : ""}
              {shortTime(item.timestamp)}
            </Typography.Text>
          ) : null}
          {voiceEnabled && item.kind === "assistant" ? <TTSPlayButton text={item.body} token={token} /> : null}
          {canEditResend ? (
            <Tooltip title={t("chat.editResend")}>
              <Button
                aria-label={t("chat.editResend")}
                icon={<EditOutlined />}
                onClick={(event) => {
                  event.stopPropagation();
                  onEditMessage?.(item);
                }}
                shape="circle"
                size="small"
                type="text"
              />
            </Tooltip>
          ) : null}
          {canSaveToNote ? (
            <Tooltip title={saveLabel}>
              <Button
                aria-label={saveLabel}
                icon={<SaveOutlined />}
                loading={savingToNote}
                onClick={(event) => {
                  event.stopPropagation();
                  onSaveToNote?.(item);
                }}
                shape="circle"
                size="small"
                type="text"
              />
            </Tooltip>
          ) : null}
          {copyable ? (
            <Tooltip title={copyLabel}>
              <Button
                aria-label={copyLabel}
                icon={<CopyOutlined />}
                onClick={(event) => {
                  event.stopPropagation();
                  onCopyItem(item);
                }}
                shape="circle"
                size="small"
                type="text"
              />
            </Tooltip>
          ) : null}
        </Space>
      ) : null}
    </div>
  );
});

const CompactionSummary = memo(function CompactionSummary({ item }: { item: FeedItem }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <div className={`chat-feed-v2-compaction${open ? " chat-feed-v2-compaction-open" : ""}`}>
      <div className="chat-feed-v2-compaction-actions">
        <button
          aria-expanded={open}
          className="chat-feed-v2-process-toggle"
          onClick={() => setOpen((value) => !value)}
          type="button"
        >
          <span className="chat-feed-v2-process-chevron">{open ? <DownOutlined /> : <RightOutlined />}</span>
          <span className="chat-feed-v2-process-summary">{t("chat.compactionSummaryToggle")}</span>
        </button>
      </div>
      {open ? (
        <div className="chat-feed-v2-compaction-body">
          <MarkdownContent content={item.body} />
        </div>
      ) : null}
    </div>
  );
});

/** SideQuestionFeedCard renders a /btw side question inside the main feed.
 *
 *  Why this chrome instead of plain assistant text: a side question leaves no
 *  trace. The backend refuses to journal it, so it is not in the timeline, not in
 *  the conversation messages and not in the next model request. Showing it inline
 *  where the user asked for keeps the answer visible, while the dashed border,
 *  the muted surface and the explicit "side question" label keep it from reading
 *  as something the model said in this conversation.
 *
 *  Derived from the in-memory store (lib/sideQuestionFeed.ts): after a reload the
 *  item is simply gone. Do not persist it.
 */
export const SideQuestionFeedCard = memo(function SideQuestionFeedCard({ item }: { item: FeedItem }) {
  const { t } = useI18n();
  // Long answers start collapsed; while streaming the card is open so deltas are visible.
  const running = item.status === "running";
  const [open, setOpen] = useState(running);
  const body = item.body || "";
  const failed = item.status === "failed";
  const preview = body.trim().split("\n").find(Boolean) ?? "";
  return (
    <div className="chat-feed-v2-side-question" data-status={item.status ?? "completed"} data-testid="feed-side-question">
      <div className="chat-feed-v2-side-question-head">
        <Tag color="purple" variant="filled" className="chat-feed-v2-side-question-tag">
          {t("chat.sideQuestionFeedTag", undefined, "侧问")}
        </Tag>
        <Typography.Text className="chat-feed-v2-side-question-question" strong>
          {item.title}
        </Typography.Text>
        {running ? <LoadingOutlined spin className="chat-feed-v2-side-question-spin" /> : null}
        {typeof item.durationMs === "number" && item.durationMs > 0 ? (
          <Typography.Text type="secondary" className="chat-feed-v2-side-question-meta">
            {`${item.durationMs} ms`}
          </Typography.Text>
        ) : null}
        <button
          aria-expanded={open}
          className="chat-feed-v2-process-toggle chat-feed-v2-side-question-toggle"
          onClick={() => setOpen((value) => !value)}
          type="button"
        >
          <span className="chat-feed-v2-process-chevron">{open ? <DownOutlined /> : <RightOutlined />}</span>
          <span className="chat-feed-v2-process-summary">
            {open
              ? t("chat.sideQuestionFeedCollapse", undefined, "收起")
              : t("chat.sideQuestionFeedExpand", undefined, "展开回答")}
          </span>
        </button>
      </div>
      {running && !body ? (
        <Typography.Text type="secondary" className="chat-feed-v2-side-question-status">
          {t("chat.sideQuestionRunning", undefined, "正在侧问…")}
        </Typography.Text>
      ) : null}
      {open ? (
        <div className="chat-feed-v2-side-question-body">
          {body ? <MarkdownContent content={body} /> : null}
          {failed ? (
            <Typography.Text type="danger" className="chat-feed-v2-side-question-error">
              {item.error || t("chat.sideQuestionFailed", undefined, "失败")}
            </Typography.Text>
          ) : null}
        </div>
      ) : (body || failed) ? (
        <Typography.Text type="secondary" ellipsis className="chat-feed-v2-side-question-preview">
          {failed ? item.error || t("chat.sideQuestionFailed", undefined, "失败") : preview}
        </Typography.Text>
      ) : null}
      <Typography.Text type="secondary" className="chat-feed-v2-side-question-footnote">
        {t(
          "chat.sideQuestionFeedFootnote",
          undefined,
          "一次性侧问：不写入历史，模型下一轮不会记得；刷新后消失。",
        )}
      </Typography.Text>
    </div>
  );
});

const TurnSegment = memo(function TurnSegment({ segment, onToggleTool, onOpenLink, onSubmitCard, resolveImageUrl }: { segment: FeedSegment; onToggleTool: (id: string) => void; onOpenLink?: (href: string) => boolean | void; onSubmitCard?: (value: string) => void; resolveImageUrl?: (src: string) => string }) {
  if (segment.type === "text") {
    if (!segment.text?.trim()) {
      return null;
    }
    if (segment.thinking) {
      return <ThinkingSegment text={segment.text} />;
    }
    return (
      <div className="chat-feed-v2-text">
        <MarkdownContent content={segment.text} resolveImageUrl={resolveImageUrl} onOpenLink={onOpenLink} />
      </div>
    );
  }
  if (segment.type === "tool" && segment.item) {
    const card = parseUiCardOutput(segment.item);
    if (card && onSubmitCard) {
      return (
        <div className="chat-feed-v2-uicard">
          <UiCardView card={card} onSubmitCard={onSubmitCard} />
        </div>
      );
    }
    return <ToolCallRow item={segment.item} onToggle={() => onToggleTool(segment.item!.id)} />;
  }
  if (segment.type === "todo" && segment.item) {
    return (
      <div className="chat-feed-v2-todo">
        <TodoCard item={segment.item} />
      </div>
    );
  }
  if (segment.type === "subagent" && segment.item) {
    return <SubagentCard item={segment.item} onToggle={() => onToggleTool(segment.item!.id)} />;
  }
  return null;
});

function segmentKey(segment: FeedSegment, index: number) {
  return segment.item?.id ?? `text-${index}`;
}

/**
 * Turn-level process block: the thinking bubbles + tool rows + todos of a turn,
 * collapsible as a whole. While the turn is running (isActive) it stays
 * expanded; once the turn finishes it collapses to a summary row
 * "(xx次工具调用, yy条消息)" so re-entered conversations stay scannable.
 * Clicking the summary toggles the process open/closed.
 */
const TurnProcess = memo(function TurnProcess({
  segments,
  toolCount,
  messageCount,
  isActive,
  onToggleTool,
  onOpenLink,
  onSubmitCard,
  resolveImageUrl,
}: {
  segments: FeedSegment[];
  toolCount: number;
  messageCount: number;
  isActive: boolean;
  onToggleTool: (id: string) => void;
  onOpenLink?: (href: string) => boolean | void;
  onSubmitCard?: (value: string) => void;
  resolveImageUrl?: (src: string) => string;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState<boolean | null>(null);
  // Default: expanded while the turn is running, collapsed after it finishes.
  const expanded = open ?? isActive;
  const toggle = () => setOpen(!expanded);
  const summary = t("chat.processSummary", { tools: toolCount, messages: messageCount });
  return (
    <div className={`chat-feed-v2-process${expanded ? " chat-feed-v2-process-open" : ""}`}>
      <button aria-expanded={expanded} className="chat-feed-v2-process-toggle" onClick={toggle} type="button">
        <span className="chat-feed-v2-process-chevron">{expanded ? <DownOutlined /> : <RightOutlined />}</span>
        <span className="chat-feed-v2-process-summary">{summary}</span>
      </button>
      {expanded ? (
        <div className="chat-feed-v2-process-body">
          {segments.map((segment, index) => (
            <TurnSegment key={segmentKey(segment, index)} segment={segment} onToggleTool={onToggleTool} onOpenLink={onOpenLink} onSubmitCard={onSubmitCard} resolveImageUrl={resolveImageUrl} />
          ))}
        </div>
      ) : null}
    </div>
  );
});

/**
 * A single reasoning bubble ("Thinking…"). Collapsed by default: one line with
 * a trailing ellipsis; clicking expands the full thinking text.
 */
const ThinkingSegment = memo(function ThinkingSegment({ text }: { text: string }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const collapsedLine = text.replace(/\s+/g, " ").trim();
  return (
    <div className={`chat-feed-v2-thinking${open ? " chat-feed-v2-thinking-open" : ""}`}>
      <button aria-expanded={open} className="chat-feed-v2-thinking-toggle" onClick={() => setOpen((value) => !value)} type="button">
        <span className="chat-feed-v2-thinking-label">{t("chat.thinkingLabel")}</span>
        {open ? (
          <span className="chat-feed-v2-thinking-chevron">
            <DownOutlined />
          </span>
        ) : (
          <span className="chat-feed-v2-thinking-preview">{collapsedLine}</span>
        )}
      </button>
      {open ? (
        <div className="chat-feed-v2-thinking-body">
          <MarkdownContent content={text} />
        </div>
      ) : null}
    </div>
  );
});

/**
 * Parse a ui_card tool item's structured output (the tool echoes its card
 * JSON as the output string). Returns null when the item isn't a ui_card call
 * or the output isn't a valid card.
 */
function parseUiCardOutput(item: FeedItem): UiCardData | null {
  if (item.title !== "ui_card" || typeof item.output !== "string" || !item.output.trim()) {
    return null;
  }
  try {
    const card = JSON.parse(item.output) as UiCardData;
    if (card && typeof card === "object" && (card.kind === "form" || card.kind === "button_group" || card.kind === "card")) {
      return card;
    }
  } catch {
    // not a card payload
  }
  return null;
}

/**
 * Decide whether a divider belongs BEFORE the segment at `index` within an
 * assistant turn. Only one divider is wanted: between the leading "process"
 * (thinking + tool calls + todos) and the final answer. The final answer is
 * the last text segment; every other boundary stays un-divided so consecutive
 * tool rows don't each carry a horizontal rule.
 */
export function shouldShowTurnDivider(segments: FeedSegment[], index: number): boolean {
  if (index <= 0 || index >= segments.length) {
    return false;
  }
  const segment = segments[index];
  if (segment.type !== "text" || !segment.text?.trim()) {
    return false;
  }
  // Only the LAST text segment is the final answer.
  const isFinalText = !segments.slice(index + 1).some((s) => s.type === "text" && Boolean(s.text?.trim()));
  if (!isFinalText) {
    return false;
  }
  // Need some preceding process/content to separate from.
  return segments.slice(0, index).some((s) => (s.type === "text" ? Boolean(s.text?.trim()) : true));
}

/** Compact single-line tool call row that expands in place (URL-link style). */
export const ToolCallRow = memo(
  function ToolCallRow({ item, onToggle }: { item: FeedItem; onToggle: () => void }) {
    const open = Boolean(item.expanded);
    const hasDetails = Boolean(item.input || item.output || item.error);
    // What the call was FOR. The backend sends name + input only; the purpose is a
    // presentation question, so it is derived here (see toolIntent.ts) rather than
    // asked of the runtime. When the input carries nothing addressable the row
    // falls back to the plain tool name instead of guessing.
    const intent = toolIntent(item.title, item.input);
    // Paths, globs and shell commands are read character by character (a slash or a
    // flag matters), so they get the monospace face. Prose subjects — a delegated
    // task, a search query — read better in the text face.
    const subjectIsMono = intent.subject !== "" && isTechnicalSubject(item.title, item.input);
    const outcome = toolOutcomeNote(item.input, item.output, item.error);
    const duration = item.status === "running" && item.startedAt ? (
      <RunningToolElapsed startedAt={item.startedAt} />
    ) : item.durationMs ? (
      <span className="tool-call-row-duration">{formatDurationMs(item.durationMs)}</span>
    ) : null;
    return (
      <div className={`tool-call-row${open ? " tool-call-row-open" : ""}`} data-status={item.status || "finished"}>
        <button aria-expanded={open} className="tool-call-row-header" onClick={hasDetails ? onToggle : undefined} type="button">
          <ToolStatusIcon status={item.status} />
          {intent.verb ? <span className="tool-call-row-verb">{intent.verb}</span> : null}
          {intent.subject ? (
            <span className="tool-call-row-subject" data-mono={subjectIsMono ? "true" : undefined} title={intent.subject}>
              {intent.subject}
            </span>
          ) : intent.verb ? null : (
            <span className="tool-call-row-subject" title={item.title}>{item.title}</span>
          )}
          {outcome ? <span className="tool-call-row-outcome">{outcome}</span> : null}
          {duration}
          {hasDetails ? <span className="tool-call-row-chevron">{open ? <DownOutlined /> : <RightOutlined />}</span> : null}
        </button>
        {open && hasDetails ? (
          <ToolDetails item={item} />
        ) : null}
      </div>
    );
  },
  (prev, next) => {
    // Skip the onToggle comparison: the caller derives it from a stable
    // callback + stable item id, so recreated closures are semantically
    // identical while the item reference is unchanged.
    return prev.item === next.item;
  },
);

/** Live elapsed timer for a running tool call, ticking once per second. */
function RunningToolElapsed({ startedAt }: { startedAt: string }) {
  const [elapsedMs, setElapsedMs] = useState(() => elapsedSince(startedAt));
  useEffect(() => {
    setElapsedMs(elapsedSince(startedAt));
    const timer = window.setInterval(() => setElapsedMs(elapsedSince(startedAt)), 1000);
    return () => window.clearInterval(timer);
  }, [startedAt]);
  const seconds = Math.max(0, Math.floor(elapsedMs / 1000));
  const stuck = seconds >= 30;
  return (
    <span
      className={stuck ? "tool-call-row-duration tool-call-row-duration-stuck" : "tool-call-row-duration"}
      title={stuck ? "Still running — check the tool log for progress" : undefined}
    >
      {formatElapsedSeconds(seconds)}
    </span>
  );
}

function elapsedSince(iso: string): number {
  const started = Date.parse(iso);
  return Number.isNaN(started) ? 0 : Date.now() - started;
}

function formatElapsedSeconds(seconds: number): string {
  if (seconds < 60) {
    return `${seconds}s`;
  }
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  return rest ? `${minutes}m ${rest}s` : `${minutes}m`;
}

function ToolStatusIcon({ status }: { status?: string }) {
  if (status === "running") {
    return <LoadingOutlined className="tool-call-row-status tool-call-row-status-running" />;
  }
  if (status === "failed") {
    return <CloseCircleFilled className="tool-call-row-status tool-call-row-status-failed" />;
  }
  return <CheckCircleFilled className="tool-call-row-status tool-call-row-status-finished" />;
}

function TurnActions({
  item,
  onCopy,
  copyLabel,
  saveLabel,
  onSaveToNote,
  savingToNote,
  token,
  voiceEnabled,
  onForkTurn,
}: {
  item: FeedItem;
  onCopy: () => void;
  copyLabel: string;
  saveLabel: string;
  onSaveToNote?: (item: FeedItem) => void;
  savingToNote: boolean;
  token?: string | null;
  voiceEnabled?: boolean;
  onForkTurn?: (item: FeedItem) => void;
}) {
  const { t } = useI18n();
  // Copy / save act only on the final result text, not the process.
  const hasResult = Boolean(item.finalBody?.trim());
  if (!hasResult) {
    return null;
  }
  const canSaveToNote = Boolean(onSaveToNote);
  const canFork = Boolean(onForkTurn && item.turnId);
  return (
    <div className="chat-feed-v2-turn-actions">
      {item.turnId || item.timestamp ? (
        <Typography.Text className="chat-feed-v2-meta" type="secondary">
          {item.turnId ? shortTurnId(item.turnId) : ""}
          {item.turnId && item.timestamp ? " · " : ""}
          {shortTime(item.timestamp)}
        </Typography.Text>
      ) : null}
      {voiceEnabled && hasResult ? <TTSPlayButton text={item.finalBody ?? ""} token={token} /> : null}
      {canFork ? (
        <Tooltip title={t("chat.forkTurn")}>
          <Button
            aria-label={t("chat.forkTurn")}
            icon={<ForkOutlined />}
            onClick={(event) => {
              event.stopPropagation();
              onForkTurn?.(item);
            }}
            shape="circle"
            size="small"
            type="text"
          />
        </Tooltip>
      ) : null}
      {canSaveToNote ? (
        <Tooltip title={saveLabel}>
          <Button
            aria-label={saveLabel}
            icon={<SaveOutlined />}
            loading={savingToNote}
            onClick={(event) => {
              event.stopPropagation();
              onSaveToNote?.(item);
            }}
            shape="circle"
            size="small"
            type="text"
          />
        </Tooltip>
      ) : null}
      <Tooltip title={copyLabel}>
        <Button
          aria-label={copyLabel}
          icon={<CopyOutlined />}
          onClick={(event) => {
            event.stopPropagation();
            onCopy();
          }}
          shape="circle"
          size="small"
          type="text"
        />
      </Tooltip>
    </div>
  );
}

function copyTextForItem(item: FeedItem) {
  // Grouped turn: copy only the final result, not the process.
  if (item.segments?.length) {
    return (item.finalBody ?? "").trim();
  }
  if (item.kind === "tool") {
    const parts = [
      item.title ? `Tool: ${item.title}` : "",
      item.status ? `Status: ${item.status}` : "",
      item.input ? `Input:\n${JSON.stringify(item.input, null, 2)}` : "",
      item.output ? `Output:\n${item.output}` : "",
      item.error ? `Error:\n${item.error}` : "",
      !item.input && !item.output && !item.error && item.summary ? item.summary : "",
    ].filter(Boolean);
    return parts.join("\n\n").trim();
  }
  if (item.kind === "todo") {
    return item.body;
  }
  if (item.kind === "subagent") {
    const parts = [
      item.title ? `Subagent: ${item.title}` : "",
      item.jobId ? `Job: ${item.jobId}` : "",
      item.status ? `Status: ${item.status}` : "",
      item.body ? `Latest:\n${item.body}` : "",
      item.error ? `Error:\n${item.error}` : "",
    ].filter(Boolean);
    return parts.join("\n\n").trim();
  }
  const attachments = item.attachments?.map((attachment) => attachment.name || attachment.path || attachment.url).filter(Boolean) ?? [];
  return [item.body, attachments.length ? attachments.join("\n") : ""].filter(Boolean).join("\n\n").trim();
}

function shortTime(value?: string) {
  if (!value) {
    return "";
  }
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function renderHeader(item: FeedItem, botName: string | undefined, t: (key: string) => string) {
  const color = item.kind === "error" ? "red" : item.kind === "warning" ? "gold" : item.kind === "background" ? "blue" : undefined;
  const title = item.kind === "summary"
    ? t("chat.compactionSummaryTitle")
    : item.title || (item.kind === "assistant" && botName ? botName : "");
  return (
    <Space size={8} wrap>
      {title ? <Typography.Text strong>{title}</Typography.Text> : null}
      {item.status ? <Tag color={item.status === "failed" ? "red" : item.status === "running" ? "processing" : "default"}>{item.status}</Tag> : null}
      {color ? <Tag color={color}>{item.kind}</Tag> : null}
    </Space>
  );
}

function renderAvatar(item: FeedItem, bot?: { name?: string; avatar?: string; color?: string }) {
  if (item.kind === "user") {
    return <Avatar icon={<UserOutlined />} style={{ background: "#0f766e" }} />;
  }
  if (item.kind === "todo") {
    return <Avatar icon={<CheckSquareOutlined />} style={{ background: "#0f766e" }} />;
  }
  if (item.kind === "subagent") {
    return <Avatar icon={<RobotOutlined />} style={{ background: "#475569" }} />;
  }
  if (item.kind === "warning" || item.kind === "error") {
    return <Avatar icon={<WarningOutlined />} style={{ background: item.kind === "error" ? "#b42318" : "#b45309" }} />;
  }
  if (item.kind === "side_question") {
    // Visually distinct from the agent: a side question is not an answer the
    // model produced for this conversation and will not be remembered.
    return <Avatar icon={<CommentOutlined />} style={{ background: "#6d28d9" }} />;
  }
  // Assistant messages carry the agent template identity (talent market):
  // emoji or image URL avatar from the selected template, falling back to
  // the default robot icon.
  if (item.kind === "assistant" && bot?.avatar?.trim()) {
    const avatar = bot.avatar.trim();
    if (/^https?:\/\//.test(avatar)) {
      return <Avatar src={avatar} style={{ background: bot.color || undefined }} />;
    }
    return <Avatar style={{ background: bot.color || "#475569" }}>{avatar}</Avatar>;
  }
  return <Avatar icon={<RobotOutlined />} />;
}
