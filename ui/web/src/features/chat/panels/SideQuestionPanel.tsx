import { useState } from "react";
import { App as AntApp, Button, Empty, Input, Space, Spin, Tag, Tooltip, Typography } from "antd";
import { CommentOutlined, DeleteOutlined, SendOutlined } from "@ant-design/icons";
import { entriesForSession, useSideQuestionStore, type SideQuestionEntry } from "../sideQuestionStore";
import { submitSideQuestion } from "../../../lib/api";
import { useI18n } from "../../../i18n";

/** SideQuestionPanel is the /btw surface for the Web chat.
 *
 *  Why it is a separate panel instead of chat output: a side question leaves no
 *  trace by design. The backend refuses to journal its four event types, so it
 *  is not in the timeline, not in the conversation messages, not in /context and
 *  not in the next model request. Rendering it inline would visually contradict
 *  that contract — the user would reasonably assume the model will remember it.
 *
 *  Answers arrive as side_query_* events on the session stream (routed by
 *  useChatSessionState) or are re-fetched by id after a reload, because nothing
 *  is persisted and the timeline cannot be the source of truth here.
 *
 *  The main feed also renders these entries (lib/sideQuestionFeed.ts) with a
 *  distinct "side question" chrome: the UX contract adjusted deliberately — the
 *  answer is visible inline, but it is marked as not part of what the model
 *  remembers. Both surfaces filter by session: an entry belongs to exactly one
 *  conversation.
 */
export function SideQuestionPanel({ sessionId, token, enabled }: { sessionId?: string; token: string | null; enabled: boolean }) {
  const { t } = useI18n();
  const { message } = AntApp.useApp();
  const allEntries = useSideQuestionStore((state) => state.entries);
  const entries = entriesForSession(allEntries, sessionId);
  const begin = useSideQuestionStore((state) => state.begin);
  const clear = useSideQuestionStore((state) => state.clear);
  const [question, setQuestion] = useState("");
  const [submitting, setSubmitting] = useState(false);

  if (!enabled) {
    // Codex conversations have no godex agent to ask; say so instead of showing
    // a composer that can only fail.
    return (
      <div className="side-question-panel">
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={t("chat.sideQuestionUnsupported", undefined, "Side questions are only available in a GoDex conversation.")}
        />
      </div>
    );
  }

  const submit = async () => {
    const text = question.trim();
    if (!text || !sessionId) {
      return;
    }
    setSubmitting(true);
    try {
      const result = await submitSideQuestion(token, sessionId, text);
      // Record the submission immediately: the model call may take seconds and
      // an empty panel would look like the click did nothing.
      begin(result.side_query_id, sessionId, text);
      setQuestion("");
    } catch (caught) {
      message.error(caught instanceof Error ? caught.message : String(caught));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="side-question-panel">
      <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 8 }}>
        {t(
          "chat.sideQuestionSubtitle",
          undefined,
          "一次性的侧问：复用当前会话上下文，不调用任何工具，不写入历史、不影响下一次主请求。",
        )}
      </Typography.Paragraph>
      <Space.Compact style={{ width: "100%", marginBottom: 8 }}>
        <Input
          value={question}
          onChange={(event) => setQuestion(event.target.value)}
          onPressEnter={() => void submit()}
          placeholder={t("chat.sideQuestionPlaceholder", undefined, "问一句，不会打断主任务…")}
          disabled={!sessionId || submitting}
          prefix={<CommentOutlined />}
          data-testid="side-question-input"
        />
        <Button
          type="primary"
          icon={<SendOutlined />}
          loading={submitting}
          disabled={!sessionId || !question.trim()}
          onClick={() => void submit()}
          data-testid="side-question-submit"
        >
          {t("chat.sideQuestionSend", undefined, "侧问")}
        </Button>
      </Space.Compact>
      {entries.length === 0 ? (
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={t("chat.sideQuestionEmpty", undefined, "还没有侧问。答案不会进入对话历史。")}
        />
      ) : (
        <Space direction="vertical" size={10} style={{ width: "100%" }}>
          {entries
            .slice()
            .reverse()
            .map((entry) => (
              <SideQuestionCard key={entry.id} entry={entry} />
            ))}
          <Button size="small" type="text" icon={<DeleteOutlined />} onClick={() => clear(sessionId)}>
            {t("chat.sideQuestionClear", undefined, "清空侧问")}
          </Button>
        </Space>
      )}
    </div>
  );
}

function SideQuestionCard({ entry }: { entry: SideQuestionEntry }) {
  const { t } = useI18n();
  const running = entry.status === "running";
  return (
    <div
      className="side-question-card"
      data-testid="side-question-card"
      data-status={entry.status}
      style={{ border: "1px solid var(--godex-border)", borderRadius: 8, padding: 10 }}
    >
      <Typography.Text strong style={{ fontSize: 13 }}>
        {entry.question}
      </Typography.Text>
      <div style={{ marginTop: 6 }}>
        {running && !entry.answer ? (
          <Space size={6}>
            <Spin size="small" />
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {t("chat.sideQuestionRunning", undefined, "正在侧问…")}
            </Typography.Text>
          </Space>
        ) : (
          <Typography.Paragraph style={{ marginBottom: 0, whiteSpace: "pre-wrap" }}>
            {entry.answer || entry.error || ""}
          </Typography.Paragraph>
        )}
      </div>
      <Space size={6} style={{ marginTop: 6 }} wrap>
        {entry.status === "failed" ? <Tag color="red">{t("chat.sideQuestionFailed", undefined, "失败")}</Tag> : null}
        {entry.model ? <Tag>{entry.model}</Tag> : null}
        {typeof entry.durationMs === "number" && entry.durationMs > 0 ? <Tag>{`${entry.durationMs} ms`}</Tag> : null}
        {entry.suppressedToolCalls ? (
          <Tooltip
            title={t(
              "chat.sideQuestionSuppressedHint",
              undefined,
              "模型写出了工具调用但未执行（侧问没有工具），已回注「此项未执行」。",
            )}
          >
            <Tag color="orange">{`${entry.suppressedToolCalls} × ${t("chat.sideQuestionSuppressed", undefined, "未执行")}`}</Tag>
          </Tooltip>
        ) : null}
      </Space>
    </div>
  );
}
