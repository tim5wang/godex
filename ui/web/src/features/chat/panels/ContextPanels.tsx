import { useState } from "react";
import { godexPalette } from "../../../theme/palette";
import { RecallDiagnosticsPanel } from "./RecallDiagnosticsPanel";
import type { SessionContextInspector, SessionContextUsage, SkillActivation, ProtocolMessage, KnowledgePagePreview } from "../../../lib/types";
import { useI18n } from "../../../i18n";
import { Tag, Popover, Alert, Space, Descriptions, Card, Collapse, Typography, List, Popconfirm, Button, Progress, Empty, Modal } from "antd";
import { useMutation, useQuery } from "@tanstack/react-query";
import { DeleteOutlined, HistoryOutlined } from "@ant-design/icons";
import { getSessionTranscript } from "../../../lib/api";
import { useSettingsStore } from "../../../store/settings";
import { useInspectorText } from "./inspector.i18n";
import { type ContextStatusSummary, formatCompactNumber } from "../../../lib/timelineUtils";

export function ContextStatusInline({ summary, inspector, usage }: { summary: ContextStatusSummary; inspector?: SessionContextInspector | null; usage?: SessionContextUsage | null }) {
  const { t } = useI18n();
  const color = summary.suggestCompact || summary.budgetPercent >= 85 ? "gold" : summary.budgetPercent >= 65 ? "blue" : "default";
  const ctx = inspector?.context;
  const breakdown = ctx?.token_breakdown;
  const cache = ctx?.prefix_cache;
  const cacheStableSystem = cache?.stable_system_tokens ?? 0;
  const cacheStableTools = cache?.stable_tool_schema_tokens ?? 0;
  const cacheStableMemory = cache?.stable_memory_index_tokens ?? 0;
  const cacheStable = cacheStableSystem + cacheStableTools + cacheStableMemory;
  const cacheDynamic = cache?.dynamic_runtime_tokens ?? 0;
  const hasCache = cacheStable > 0 || cacheDynamic > 0;
  // Cacheable estimate = stable prefix + conversation history. History is
  // append-only, so it stays prefix-cacheable between turns; only the small
  // volatile tail (todos/inbox/notifications, appended after history) is
  // uncacheable. Ratio is measured against the whole prompt so the number
  // tracks the real hit rate instead of only the non-history slice.
  const historyTokens = breakdown?.history ?? 0;
  const promptTotal = breakdown?.total ?? 0;
  const cacheable = cacheStable + historyTokens;
  const cacheRatio = promptTotal > 0 ? ((cacheable / promptTotal) * 100) : 0;
  const dynamicSections = Object.entries(cache?.dynamic_section_tokens ?? {}).sort((a, b) => b[1] - a[1]);
  const realUsage = usage?.cache_usage ?? ctx?.cache_usage;
  const hasRealUsage = (realUsage?.calls ?? 0) > 0;
  const cumulativeTokens = usage?.cumulative_tokens ?? ctx?.cumulative_tokens ?? 0;
  const cumulativeInputTokens = usage?.cumulative_input_tokens ?? ctx?.cumulative_input_tokens ?? 0;
  const cumulativeOutputTokens = usage?.cumulative_output_tokens ?? ctx?.cumulative_output_tokens ?? 0;
  const sectionLabel = (key: string) => {
    const i18nKey = "chat.ctxPopoverSection" + key.split("_").map((part) => part.charAt(0).toUpperCase() + part.slice(1)).join("");
    const translated = t(i18nKey);
    return translated === i18nKey ? key.replace(/_/g, " ") : translated;
  };

  const content = (
    <div className="ctx-popover">
      <div className="ctx-popover-group">
        <div className="ctx-popover-group-title">{t("chat.ctxPopoverContext")}</div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverTokens")}</span>
          <span className="ctx-popover-value">
            {ctx ? `${formatCompactNumber(ctx.total_token_estimate ?? ctx.token_estimate ?? 0)} / ${formatCompactNumber(ctx.compress_threshold ?? 0)}` : "—"}
          </span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverOccupancy")}</span>
          <span className="ctx-popover-value">{summary.budgetPercent}%</span>
        </div>
        {ctx && ctx.retain_tokens ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.ctxPopoverRetention")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(ctx.retain_tokens)}</span>
          </div>
        ) : null}
      </div>
      <div className="ctx-popover-group">
        <div className="ctx-popover-group-title">{t("chat.ctxPopoverBreakdown")}</div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverSystem")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.system ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverHistory")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.history ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverMemory")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.memory ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverRuntime")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.runtime ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverToolSchemas")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.tool_schemas ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverToolResults")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.tool_results ?? 0)}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverAttachments")}</span>
          <span className="ctx-popover-value">{formatCompactNumber(breakdown?.attachments ?? 0)}</span>
        </div>
        {breakdown ? (
          <div className="ctx-popover-row ctx-popover-row-total">
            <span className="ctx-popover-label">{t("chat.ctxPopoverTotal")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(breakdown.total)}</span>
          </div>
        ) : null}
      </div>
      <div className="ctx-popover-group">
        <div className="ctx-popover-group-title">{t("chat.ctxPopoverSession")}</div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverMessages")}</span>
          <span className="ctx-popover-value">{ctx?.message_count ?? "—"}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverSkills")}</span>
          <span className="ctx-popover-value">{ctx?.active_skill_count ?? "—"}</span>
        </div>
        <div className="ctx-popover-row">
          <span className="ctx-popover-label">{t("chat.ctxPopoverApprovals")}</span>
          <span className="ctx-popover-value">{ctx?.pending_permission_count ?? "—"}</span>
        </div>
        {summary.modelSpeedTokensPerSecond !== undefined ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.ctxPopoverModelSpeed")}</span>
            <span className="ctx-popover-value">{summary.modelSpeedTokensPerSecond.toFixed(1)} t/s</span>
          </div>
        ) : null}
        {cumulativeTokens > 0 ? (
          <>
            <div className="ctx-popover-row">
              <span className="ctx-popover-label">{t("chat.ctxPopoverCumulative")}</span>
              <span className="ctx-popover-value">{formatCompactNumber(cumulativeTokens)}</span>
            </div>
            <div className="ctx-popover-row ctx-popover-row-sub">
              <span className="ctx-popover-label">{t("chat.ctxPopoverCumulativeIn")}</span>
              <span className="ctx-popover-value">{formatCompactNumber(cumulativeInputTokens)}</span>
            </div>
            <div className="ctx-popover-row ctx-popover-row-sub">
              <span className="ctx-popover-label">{t("chat.ctxPopoverCumulativeOut")}</span>
              <span className="ctx-popover-value">{formatCompactNumber(cumulativeOutputTokens)}</span>
            </div>
          </>
        ) : null}
        {ctx?.suggest_compact ? (
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.ctxPopoverCompaction")}</span>
            <span className="ctx-popover-value"><Tag color="gold" style={{ margin: 0 }}>{t("chat.ctxPopoverCompactionSuggested")}</Tag></span>
          </div>
        ) : null}
      </div>
      {hasCache ? (
        <div className="ctx-popover-group">
          <div className="ctx-popover-group-title">{t("chat.ctxPopoverPrefixCache")}</div>
          {hasRealUsage ? (
            <>
              <div className="ctx-popover-row">
                <span className="ctx-popover-label">{t("chat.ctxPopoverRealHitRate")}</span>
                <span className="ctx-popover-value">
                  {realUsage!.hit_rate_percent.toFixed(1)}%
                  <span className="ctx-popover-hint"> · {t("chat.ctxPopoverRealHitRateNote")}</span>
                </span>
              </div>
              <div className="ctx-popover-row ctx-popover-row-sub">
                <span className="ctx-popover-label">{t("chat.ctxPopoverCacheRead")}</span>
                <span className="ctx-popover-value">{formatCompactNumber(realUsage!.cache_read_tokens)}</span>
              </div>
              <div className="ctx-popover-row ctx-popover-row-sub">
                <span className="ctx-popover-label">{t("chat.ctxPopoverCacheWrite")}</span>
                <span className="ctx-popover-value">{formatCompactNumber(realUsage!.cache_write_tokens)}</span>
              </div>
              <div className="ctx-popover-row ctx-popover-row-sub">
                <span className="ctx-popover-label">{t("chat.ctxPopoverCacheCalls")}</span>
                <span className="ctx-popover-value">{realUsage!.calls}</span>
              </div>
            </>
          ) : null}
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.ctxPopoverStablePrefix")}</span>
            <span className="ctx-popover-value">
              {formatCompactNumber(cacheable)} ({Math.round(cacheRatio)}%)
              <span className="ctx-popover-hint"> · {t("chat.ctxPopoverStablePrefixNote")}</span>
            </span>
          </div>
          <div className="ctx-popover-row ctx-popover-row-sub">
            <span className="ctx-popover-label">{t("chat.ctxPopoverCacheSystem")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(cacheStableSystem)}</span>
          </div>
          <div className="ctx-popover-row ctx-popover-row-sub">
            <span className="ctx-popover-label">{t("chat.ctxPopoverCacheToolSchemas")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(cacheStableTools)}</span>
          </div>
          <div className="ctx-popover-row ctx-popover-row-sub">
            <span className="ctx-popover-label">{t("chat.ctxPopoverCacheMemoryIndex")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(cacheStableMemory)}</span>
          </div>
          <div className="ctx-popover-row ctx-popover-row-sub">
            <span className="ctx-popover-label">{t("chat.ctxPopoverHistory")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(historyTokens)}</span>
          </div>
          <div className="ctx-popover-row">
            <span className="ctx-popover-label">{t("chat.ctxPopoverDynamicRuntime")}</span>
            <span className="ctx-popover-value">{formatCompactNumber(cacheDynamic)}</span>
          </div>
          {dynamicSections.map(([key, tokens]) => (
            <div className="ctx-popover-row ctx-popover-row-sub" key={key}>
              <span className="ctx-popover-label">{sectionLabel(key)}</span>
              <span className="ctx-popover-value">{formatCompactNumber(tokens)}</span>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );

  return (
    <Popover content={content} trigger="hover" placement="top" overlayStyle={{ maxWidth: 360 }}>
      <Space size={4}>
        <Tag color={color} className="chat-context-status" style={{ cursor: "pointer", margin: 0 }}>
          {summary.text}
        </Tag>
        {summary.modelSpeedTokensPerSecond !== undefined ? (
          <Tag
            color="blue"
            title={t("chat.ctxPopoverModelSpeed")}
            style={{ flexShrink: 0, margin: 0, whiteSpace: "nowrap" }}
          >
            {summary.modelSpeedTokensPerSecond.toFixed(1)} t/s
          </Tag>
        ) : null}
      </Space>
    </Popover>
  );
}

const TOKEN_LAYER_COLORS: Record<string, string> = {
  system: godexPalette.info,
  history: godexPalette.success,
  memory: godexPalette.purple,
  runtime: godexPalette.warning,
  tool_schemas: "#13c2c2",
  tool_results: "#eb2f96",
  attachments: "#8c8c8c",
};

// TokenBreakdownBar renders the per-layer token usage as a horizontal stacked
// bar with a compact legend. Layers with zero tokens are hidden. Falls back to
// nothing when there is no total (no breakdown data).
function TokenBreakdownBar({ items, total }: { items: Array<{ key: string; label: string; value: number }>; total: number }) {
  const visible = items.filter((item) => item.value > 0);
  if (total <= 0 || visible.length === 0) {
    return null;
  }
  return (
    <Space direction="vertical" size={4} style={{ width: "100%", marginBottom: 10 }}>
      <div
        data-testid="token-breakdown-bar"
        style={{ display: "flex", height: 12, borderRadius: 4, overflow: "hidden", width: "100%", background: "#f0f0f0" }}
      >
        {visible.map((item) => (
          <div
            key={item.key}
            title={`${item.label}: ${item.value.toLocaleString()}`}
            style={{ width: `${(item.value / total) * 100}%`, background: TOKEN_LAYER_COLORS[item.key] ?? "#999" }}
          />
        ))}
      </div>
      <Space wrap size={[6, 4]}>
        {visible.map((item) => (
          <Typography.Text key={item.key} type="secondary" style={{ fontSize: 11 }}>
            <span
              style={{
                display: "inline-block",
                width: 8,
                height: 8,
                borderRadius: 2,
                marginRight: 4,
                background: TOKEN_LAYER_COLORS[item.key] ?? "#999",
              }}
            />
            {item.label} {formatCompactNumber(item.value)}
          </Typography.Text>
        ))}
      </Space>
    </Space>
  );
}

export function ContextRecallPanel({
  inspector,
  loading,
  activeSkills,
  activeSkillsLoading,
  unloadingSkill,
  onUnloadSkill,
  sessionId,
}: {
  inspector: SessionContextInspector | null;
  loading: boolean;
  activeSkills: SkillActivation[];
  activeSkillsLoading: boolean;
  unloadingSkill: ReturnType<typeof useMutation<SkillActivation, Error, string>>;
  onUnloadSkill: (skillId: string) => void;
  sessionId: string;
}) {
  const { t } = useI18n();
  const token = useSettingsStore((state) => state.token);
  const [archiveRef, setArchiveRef] = useState<string | null>(null);
  if (loading && !inspector) {
    return <Alert type="info" showIcon message={t("chat.contextInspectorLoading")} />;
  }
  const context = inspector?.context;
  const breakdown = context?.token_breakdown;
  const totalTokens = context?.total_token_estimate ?? context?.token_estimate ?? breakdown?.total ?? 0;
  const historyTokens = context?.history_token_estimate ?? breakdown?.history ?? 0;
  const compressionReasons = context?.compression_reasons ?? [];
  const largestSources = context?.largest_context_sources ?? [];
  const toolRefs = context?.tool_result_references ?? [];
  const budgetPercent =
    context && context.compress_threshold > 0 ? Math.min(100, Math.round((totalTokens / context.compress_threshold) * 100)) : 0;
  const cache = context?.prefix_cache;
  const cacheStableSystem = cache?.stable_system_tokens ?? 0;
  const cacheStableTools = cache?.stable_tool_schema_tokens ?? 0;
  const cacheStableMemory = cache?.stable_memory_index_tokens ?? 0;
  const cacheStable = cacheStableSystem + cacheStableTools + cacheStableMemory;
  const cacheDynamic = cache?.dynamic_runtime_tokens ?? 0;
  const hasCache = cacheStable > 0 || cacheDynamic > 0;
  const cacheable = cacheStable + (breakdown?.history ?? 0);
  const cacheRatio = totalTokens > 0 ? Math.round((cacheable / totalTokens) * 100) : 0;
  const realUsage = context?.cache_usage;
  const hasRealUsage = (realUsage?.calls ?? 0) > 0;
  const memoryPreview = {
    identity: inspector?.memory_preview?.identity ?? [],
    core: inspector?.memory_preview?.core ?? [],
    relevant: inspector?.memory_preview?.relevant ?? [],
  };
  const knowledgePages = inspector?.knowledge_pages ?? [];
  const breakdownItems = [
    { key: "system", label: t("chat.contextInspectorBreakdownSystem"), value: breakdown?.system ?? 0 },
    { key: "history", label: t("chat.contextInspectorBreakdownHistory"), value: breakdown?.history ?? historyTokens },
    { key: "memory", label: t("chat.contextInspectorBreakdownMemory"), value: breakdown?.memory ?? 0 },
    { key: "runtime", label: t("chat.contextInspectorBreakdownRuntime"), value: breakdown?.runtime ?? 0 },
    { key: "tool_schemas", label: t("chat.contextInspectorBreakdownToolSchemas"), value: breakdown?.tool_schemas ?? 0 },
    { key: "tool_results", label: t("chat.contextInspectorBreakdownToolResults"), value: breakdown?.tool_results ?? 0 },
    { key: "attachments", label: t("chat.contextInspectorBreakdownAttachments"), value: breakdown?.attachments ?? 0 },
  ];
  const it = useInspectorText();
  const threshold = context?.compress_threshold ?? 0;
  const memoryCount = memoryPreview.identity.length + memoryPreview.core.length + memoryPreview.relevant.length;
  const archives = inspector?.transcript_refs ?? [];
  const diagnostics = inspector?.recall_diagnostics ?? [];
  const n = (value: number) => (value ? <span className="inspector-count">{value}</span> : null);
  // The small facts that used to be nine bordered table rows. Only the ones that have a value.
  const facts = [
    `${context?.message_count ?? 0} ${it.messages}`,
    context?.context_window_tokens ? `${it.window} ${formatCompactNumber(context.context_window_tokens)}` : "",
    hasRealUsage && realUsage ? `${it.cacheHit} ${realUsage.hit_rate_percent.toFixed(0)}%` : hasCache ? `${t("chat.contextInspectorPrefixCache")} ${cacheRatio}%` : "",
  ].filter(Boolean);

  // Reference sections, one fold each. A section with nothing in it is left out rather than
  // shown as an empty card: nine cards, most of them saying "none", is what made this tab a scroll.
  const folds = [
    activeSkills.length || activeSkillsLoading ? {
      key: "skills",
      label: <span>{it.skills}{n(activeSkills.length)}</span>,
      children: (
        <List
          size="small"
          loading={activeSkillsLoading && activeSkills.length === 0}
          dataSource={activeSkills}
          renderItem={(item) => (
            <List.Item
              actions={[
                <Popconfirm key="unload" title={t("chat.unloadSkillConfirm")} onConfirm={() => onUnloadSkill(item.id)}>
                  <Button danger type="text" size="small" icon={<DeleteOutlined />} aria-label={t("chat.unloadSkill")} loading={unloadingSkill.isPending && unloadingSkill.variables === item.id} />
                </Popconfirm>,
              ]}
            >
              <List.Item.Meta
                title={item.name || item.id}
                description={item.description ? <Typography.Text type="secondary" ellipsis={{ tooltip: item.description }}>{item.description}</Typography.Text> : null}
              />
            </List.Item>
          )}
        />
      ),
    } : null,
    memoryCount ? {
      key: "memory",
      label: <span>{it.memory}{n(memoryCount)}</span>,
      children: (
        <Space direction="vertical" size={8} style={{ width: "100%" }}>
          {memoryPreview.identity.length ? <MemoryPreviewSection title={t("chat.contextInspectorMemoryIdentity")} items={memoryPreview.identity} /> : null}
          {memoryPreview.core.length ? <MemoryPreviewSection title={t("chat.contextInspectorMemoryCore")} items={memoryPreview.core} /> : null}
          {memoryPreview.relevant.length ? <MemoryPreviewSection title={t("chat.contextInspectorMemoryRelevant")} items={memoryPreview.relevant} /> : null}
        </Space>
      ),
    } : null,
    knowledgePages.length ? { key: "knowledge", label: <span>{it.knowledge}{n(knowledgePages.length)}</span>, children: <KnowledgePagesSection pages={knowledgePages} /> } : null,
    {
      key: "recall",
      label: it.recall,
      children: (
        <Space direction="vertical" size={6} style={{ width: "100%" }}>
          <Typography.Text>{inspector?.recall_query?.trim() || t("chat.contextInspectorNoQuery")}</Typography.Text>
          {inspector?.history_recall ? (
            <Tag color={inspector.history_recall.allow_tool ? "green" : "default"}>
              {inspector.history_recall.allow_tool ? t("chat.contextInspectorHistoryAllowed") : t("chat.contextInspectorHistoryBlocked")}
            </Tag>
          ) : null}
          <RecallDiagnosticsPanel diagnostics={diagnostics} mode={inspector?.recall_mode} />
        </Space>
      ),
    },
    toolRefs.length ? {
      key: "toolResults",
      label: <span>{it.toolResults}{n(toolRefs.length)}</span>,
      children: (
        <List
          size="small"
          dataSource={toolRefs}
          renderItem={(item) => (
            <List.Item>
              <Space direction="vertical" size={0} style={{ minWidth: 0 }}>
                <Typography.Text strong>{item.tool_name || item.tool_use_id || t("chat.contextInspectorToolResultUnknown")}</Typography.Text>
                <Typography.Text type="secondary" ellipsis={{ tooltip: item.artifact_path }} style={{ fontSize: 12 }}>
                  {[item.bytes ? `${formatCompactNumber(item.bytes)} B` : "", item.artifact_path].filter(Boolean).join(" · ")}
                </Typography.Text>
              </Space>
            </List.Item>
          )}
        />
      ),
    } : null,
    archives.length ? {
      key: "archives",
      label: <span>{it.archives}{n(archives.length)}</span>,
      children: (
        <List
          size="small"
          dataSource={archives}
          renderItem={(ref) => (
            <List.Item actions={[<Button key="view" type="text" size="small" icon={<HistoryOutlined />} aria-label={t("chat.contextArchiveView")} onClick={() => setArchiveRef(ref)} />]}>
              <Typography.Text code ellipsis={{ tooltip: ref }} style={{ maxWidth: 320 }}>{ref}</Typography.Text>
            </List.Item>
          )}
        />
      ),
    } : null,
  ].filter((item): item is NonNullable<typeof item> => item !== null);

  return (
    <Space direction="vertical" size={12} style={{ width: "100%" }}>
      {/* The one thing this tab is opened for: how full the context is, and with what. */}
      <div className="context-summary" data-testid="context-summary">
        <div className="context-summary-head">
          <span className="context-summary-number">{formatCompactNumber(totalTokens)}</span>
          <Typography.Text type="secondary">
            {threshold > 0 ? `/ ${formatCompactNumber(threshold)} ${it.tokens} · ${budgetPercent}% ${it.ofThreshold}` : it.tokens}
          </Typography.Text>
        </div>
        {threshold > 0 ? <Progress percent={budgetPercent} size="small" showInfo={false} status={budgetPercent > 85 ? "exception" : "normal"} /> : null}
        <TokenBreakdownBar items={breakdownItems} total={totalTokens} />
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>{facts.join(" · ")}</Typography.Text>
        {context?.suggest_compact ? <Alert type="warning" showIcon message={t("chat.contextInspectorSuggestCompact")} /> : null}
        {largestSources.length > 0 ? (
          <Typography.Text type="secondary" style={{ fontSize: 12 }} ellipsis={{ tooltip: true }}>
            {t("chat.contextInspectorLargestSources")}: {largestSources.slice(0, 4).map((item) => `${item.source} ${formatCompactNumber(item.tokens)}`).join(" · ")}
          </Typography.Text>
        ) : null}
        {compressionReasons.length > 0 ? <Space wrap size={4}>{compressionReasons.map((reason) => <Tag key={reason}>{reason}</Tag>)}</Space> : null}
      </div>
      <Collapse size="small" ghost className="inspector-folds" items={folds} />
      <TranscriptArchiveModal archiveRef={archiveRef} sessionId={sessionId} token={token} onClose={() => setArchiveRef(null)} />
    </Space>
  );
}

export function TranscriptArchiveModal({
  archiveRef,
  sessionId,
  token,
  onClose,
}: {
  archiveRef: string | null;
  sessionId: string;
  token: string | null;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const archiveQuery = useQuery({
    queryKey: ["session-transcript", token, sessionId, archiveRef],
    enabled: !!archiveRef && !!sessionId,
    queryFn: async () => getSessionTranscript(token || null, sessionId, archiveRef!),
  });
  const messages = archiveQuery.data?.messages ?? [];
  return (
    <Modal
      open={!!archiveRef}
      onCancel={onClose}
      footer={null}
      width={760}
      title={
        <Space size={8}>
          <HistoryOutlined />
          {t("chat.contextArchiveModalTitle")}
          {archiveRef ? <Typography.Text code>{archiveRef}</Typography.Text> : null}
        </Space>
      }
    >
      {archiveQuery.isLoading ? (
        <Alert type="info" showIcon message={t("chat.contextArchiveLoading")} />
      ) : archiveQuery.isError ? (
        <Alert type="error" showIcon message={t("chat.contextArchiveError")} />
      ) : messages.length === 0 ? (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t("chat.contextArchiveEmpty")} />
      ) : (
        <List
          size="small"
          dataSource={messages}
          renderItem={(msg) => <ArchiveMessageRow msg={msg} />}
          style={{ maxHeight: "60vh", overflowY: "auto" }}
        />
      )}
    </Modal>
  );
}

function ArchiveMessageRow({ msg }: { msg: ProtocolMessage }) {
  const text = msg.metadata?.text ?? msg.content?.filter((block) => block.type === "text").map((block) => block.text || "").join("") ?? "";
  const toolNames = msg.content?.filter((block) => block.type === "tool_use").map((block) => block.name || "tool") ?? [];
  const roleLabel = msg.role === "user" ? "You" : msg.role === "assistant" ? "GoDex" : msg.role || "message";
  return (
    <List.Item style={{ alignItems: "flex-start" }}>
      <Space direction="vertical" size={2} style={{ width: "100%" }}>
        <Space size={8}>
          <Tag color={msg.role === "user" ? "blue" : "green"}>{roleLabel}</Tag>
          {toolNames.length > 0 ? <Tag>tool: {toolNames.join(", ")}</Tag> : null}
        </Space>
        {text.trim() ? (
          <Typography.Paragraph style={{ marginBottom: 0, whiteSpace: "pre-wrap" }}>{text}</Typography.Paragraph>
        ) : toolNames.length === 0 ? (
          <Typography.Text type="secondary">—</Typography.Text>
        ) : null}
      </Space>
    </List.Item>
  );
}

/**
 * KnowledgePagesSection lists the derived knowledge pages automatic recall could
 * inject for the current query.
 *
 * It exists because the injected page IDs previously travelled only in the
 * capture-only ContextSources field, which never reaches the UI. The Inspector
 * showed memory layers but was silent about derived pages, so a user could not
 * tell whether a page was injected at all. Rows stay collapsed to title, kind and
 * the bounded excerpt the server already truncated, and the footer states the
 * budget rule instead of implying a guaranteed page count.
 */
export function KnowledgePagesSection({ pages }: { pages: KnowledgePagePreview[] }) {
  const { t } = useI18n();
  const kindLabel = (kind: string) => {
    const key = `chat.knowledgePageKind_${kind}`;
    const translated = t(key);
    return translated === key ? kind : translated;
  };
  return (
    <Card size="small" title={t("chat.contextInspectorKnowledgePages")} extra={<Tag>{pages.length}</Tag>}>
      <Space direction="vertical" size={6} style={{ width: "100%" }}>
        <Typography.Text type="secondary">{t("chat.contextInspectorKnowledgePagesHint")}</Typography.Text>
        {pages.length === 0 ? (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t("chat.contextInspectorKnowledgePagesEmpty")} />
        ) : (
          <List
            size="small"
            dataSource={pages}
            renderItem={(page) => (
              <List.Item>
                <Space direction="vertical" size={2} style={{ width: "100%" }}>
                  <Space wrap>
                    <Typography.Text strong>{page.title}</Typography.Text>
                    <Tag>{kindLabel(page.kind)}</Tag>
                  </Space>
                  <Typography.Text type="secondary">{page.content}</Typography.Text>
                  {page.validated_method ? (
                    <Typography.Text type="secondary">
                      {t("chat.contextInspectorKnowledgePageMethod", { method: page.validated_method })}
                    </Typography.Text>
                  ) : null}
                  {page.links?.length ? (
                    <Typography.Text type="secondary">
                      {t("chat.contextInspectorKnowledgePageLinks")} {page.links.join(", ")}
                    </Typography.Text>
                  ) : null}
                  <Typography.Text type="secondary">
                    {page.last_referenced_at
                      ? t("chat.contextInspectorKnowledgePageUsed", { time: new Date(page.last_referenced_at).toLocaleString() })
                      : t("chat.contextInspectorKnowledgePageNeverUsed")}
                  </Typography.Text>
                  <Space wrap>
                    {page.source_fact_ids.map((id) => (
                      <Tag key={id}>{id}</Tag>
                    ))}
                  </Space>
                </Space>
              </List.Item>
            )}
          />
        )}
      </Space>
    </Card>
  );
}

function MemoryPreviewSection({
  title,
  items,
}: {
  title: string;
  items: SessionContextInspector["memory_preview"]["identity"];
}) {
  return (
    <Card size="small" title={title} extra={<Tag>{items.length}</Tag>}>
      {items.length === 0 ? (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} />
      ) : (
        <List
          size="small"
          dataSource={items}
          renderItem={(item) => (
            <List.Item>
              <Space direction="vertical" size={2}>
                <Typography.Text strong>{item.title}</Typography.Text>
                <Typography.Text type="secondary">{item.summary}</Typography.Text>
                <Space wrap>
                  {item.score ? <Tag>score {item.score}</Tag> : null}
                  {(item.tags ?? []).map((tag) => (
                    <Tag key={tag}>{tag}</Tag>
                  ))}
                </Space>
              </Space>
            </List.Item>
          )}
        />
      )}
    </Card>
  );
}
