import { useMemo, useState } from "react";
import type { TimelinePage, SessionTimelineEntry } from "../../../lib/types";
import { useI18n } from "../../../i18n";
import { Space, Empty, Typography, Button, Tag, Tooltip, Select, Input } from "antd";
import { type TimelineFilterState, timelineEventSummary, timelineEventFullText, stringFromPayload, timelineEventLabel, shortTurnId, formatTimelineTime, defaultTimelineFilters, defaultTimelineTypes, timelineEventTypeOptions, timelineEventTypeLabel, groupTimelineTurns, flattenTimelineEvents } from "../../../lib/timelineUtils";
import { FilterOutlined, LeftOutlined, RightOutlined, SearchOutlined } from "@ant-design/icons";
import { useInspectorText } from "./inspector.i18n";
import { EventDetailPanel } from "./EventDetailPanel";
import { TimelineOverview } from "./TimelineOverview";
import { TimelineGroupedList } from "./TimelineGroupedList";

export function TimelineList({
  page,
  fallbackItems,
  loading,
  filters,
  currentTurnId,
  canPrevious,
  pageIndex,
  onFiltersChange,
  onNextPage,
  onPreviousPage,
}: {
  page?: TimelinePage;
  fallbackItems: SessionTimelineEntry[];
  loading: boolean;
  filters: TimelineFilterState;
  currentTurnId: string;
  canPrevious: boolean;
  pageIndex?: number;
  onFiltersChange: (filters: TimelineFilterState) => void;
  onNextPage: () => void;
  onPreviousPage: () => void;
}) {
  const { t } = useI18n();
  const it = useInspectorText();
  const [selectedIndex, setSelectedIndex] = useState<number | null>(null);
  const [selected, setSelected] = useState<SessionTimelineEntry | null>(null);
  const items = page?.items ?? fallbackItems.slice().reverse();
  const total = page?.total ?? fallbackItems.length;
  const hasMore = page?.has_more ?? false;
  const groups = useMemo(() => groupTimelineTurns(items), [items]);
  const chronoEvents = useMemo(() => flattenTimelineEvents(groups), [groups]);
  const filterActive =
    !(
      filters.types.length === defaultTimelineTypes.length &&
      defaultTimelineTypes.every((type) => filters.types.includes(type)) &&
      !filters.q &&
      !filters.jobId &&
      !filters.turnId &&
      !filters.currentTurnOnly &&
      filters.limit === 50
    );
  if (items.length === 0) {
    return (
      <Space direction="vertical" size={12} style={{ width: "100%" }}>
        <TimelineFilters filters={filters} loading={loading} currentTurnId={currentTurnId} onChange={onFiltersChange} />
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={filterActive ? t("chat.noTimelineEventsMatch") : t("chat.noTimelineEvents")}>
          {filterActive ? (
            <Button size="small" onClick={() => onFiltersChange(defaultTimelineFilters())}>
              {t("chat.timelineResetFilters")}
            </Button>
          ) : null}
        </Empty>
      </Space>
    );
  }
  const handleSelect = (index: number) => {
    setSelectedIndex(index);
    const event = chronoEvents[index];
    if (event) {
      setSelected(event);
    }
  };
  const pager = (
    <Space size={2}>
      <Button size="small" type="text" icon={<LeftOutlined />} aria-label={it.prev} disabled={!canPrevious || loading} onClick={onPreviousPage} />
      <Button size="small" type="text" icon={<RightOutlined />} aria-label={it.next} disabled={!hasMore || loading} onClick={onNextPage} />
    </Space>
  );
  return (
    <Space direction="vertical" size={10} style={{ width: "100%" }}>
      <TimelineFilters filters={filters} loading={loading} currentTurnId={currentTurnId} onChange={onFiltersChange} />
      <Space style={{ width: "100%", justifyContent: "space-between" }}>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          {total} {it.events}{pageIndex !== undefined && (canPrevious || hasMore) ? ` · ${t("chat.timelinePage", { page: pageIndex + 1 })}` : ""}
        </Typography.Text>
        {canPrevious || hasMore ? pager : null}
      </Space>
      <TimelineOverview groups={groups} selectedIndex={selectedIndex} onSelect={handleSelect} />
      <TimelineGroupedList
        groups={groups}
        selectedIndex={selectedIndex}
        onSelect={handleSelect}
        onFilterTurn={(turnId) => onFiltersChange({ ...filters, turnId, currentTurnOnly: false })}
        onFilterJob={(jobId) => onFiltersChange({ ...filters, jobId })}
      />
      <EventDetailPanel event={selected} onClose={() => setSelected(null)} />
      {/* A second pager only where the list is long enough to have scrolled the first away. */}
      {(canPrevious || hasMore) && items.length > 20 ? <Space style={{ width: "100%", justifyContent: "flex-end" }}>{pager}</Space> : null}
    </Space>
  );
}

/**
 * One row by default: search, "current turn", and a toggle for the rest. The five stacked
 * controls this replaces took a third of the tab before the first event; the less-used ones
 * (types, ids, page size) open on demand, and stay open while any of them is set.
 */
function TimelineFilters({
  filters,
  loading,
  currentTurnId,
  onChange,
}: {
  filters: TimelineFilterState;
  loading: boolean;
  currentTurnId: string;
  onChange: (filters: TimelineFilterState) => void;
}) {
  const it = useInspectorText();
  const update = (patch: Partial<TimelineFilterState>) => onChange({ ...filters, ...patch });
  const typesDefault = filters.types.length === defaultTimelineTypes.length && defaultTimelineTypes.every((type) => filters.types.includes(type));
  const advancedSet = !typesDefault || !!filters.jobId || (!!filters.turnId && !filters.currentTurnOnly) || filters.limit !== 50;
  const anySet = advancedSet || !!filters.q || filters.currentTurnOnly;
  const [more, setMore] = useState(false);
  const open = more || advancedSet;
  const effectiveTurnId = filters.currentTurnOnly ? currentTurnId : filters.turnId;
  return (
    <Space direction="vertical" size={6} style={{ width: "100%" }}>
      <div className="timeline-filter-row">
        <Input
          size="small"
          allowClear
          prefix={<SearchOutlined />}
          placeholder={it.searchEvents}
          value={filters.q}
          disabled={loading}
          onChange={(event) => update({ q: event.target.value })}
        />
        <Tooltip title={effectiveTurnId || undefined}>
          <Button
            size="small"
            type={filters.currentTurnOnly ? "primary" : "default"}
            disabled={loading || !currentTurnId}
            onClick={() => update({ currentTurnOnly: !filters.currentTurnOnly, turnId: filters.currentTurnOnly ? filters.turnId : "" })}
          >
            {it.currentTurn}
          </Button>
        </Tooltip>
        <Button size="small" type={open ? "primary" : "default"} ghost={open} icon={<FilterOutlined />} aria-label={it.moreFilters} onClick={() => setMore(!open)} />
        {anySet ? <Button size="small" type="text" disabled={loading} onClick={() => { setMore(false); onChange(defaultTimelineFilters()); }}>{it.reset}</Button> : null}
      </div>
      {open ? (
        <>
          <Select
            mode="multiple"
            size="small"
            allowClear
            maxTagCount={2}
            maxTagPlaceholder={(omitted) => `+${omitted.length}`}
            placeholder={it.eventTypes}
            popupMatchSelectWidth={false}
            style={{ width: "100%" }}
            value={filters.types}
            disabled={loading}
            onChange={(types) => update({ types })}
            options={timelineEventTypeOptions.map((type) => ({ value: type, label: timelineEventTypeLabel(type) }))}
          />
          <div className="timeline-filter-row">
            <Input size="small" allowClear placeholder={it.jobId} value={filters.jobId} disabled={loading} onChange={(event) => update({ jobId: event.target.value })} />
            <Input
              size="small"
              allowClear
              placeholder={it.turnId}
              value={filters.currentTurnOnly ? currentTurnId : filters.turnId}
              disabled={loading || filters.currentTurnOnly}
              onChange={(event) => update({ turnId: event.target.value })}
            />
            <Select
              size="small"
              value={filters.limit}
              disabled={loading}
              popupMatchSelectWidth={false}
              onChange={(limit) => update({ limit })}
              options={[25, 50, 100, 200].map((value) => ({ value, label: `${value} ${it.perPage}` }))}
            />
          </div>
        </>
      ) : null}
    </Space>
  );
}
