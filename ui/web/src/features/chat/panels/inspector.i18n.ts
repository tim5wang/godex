import { useLocaleStore } from "../../../store/locale";
import { statusWords } from "../../../lib/statusText";

const text = {
  en: {
    todo: "To do", runs: "Runs", context: "Context", timeline: "Timeline",
    subagents: "Subagents", longTasks: "LongTasks", background: "Background processes", turns: "Turns",
    compactions: "Compaction history", capture: "LLM capture",
    timelineSession: "Conversation", timelineSubagents: "By subagent",
    captureThisSession: "This conversation", captureAll: "All conversations",
    captureGlobalHint: "Capture is a server-wide switch: it records every conversation's model calls.",
    captureTurn: "turn", captureOther: "other conversation",
    tokens: "tokens", ofThreshold: "of compaction threshold", messages: "messages", window: "window", cacheHit: "cache hit",
    skills: "Skills", memory: "Memory", knowledge: "Knowledge pages", recall: "Recall", toolResults: "Large tool results", archives: "Archived transcripts",
    saTotal: "total", saActive: "active", saFailed: "need attention", saDone: "done",
    objective: "Objective", noObjective: "No objective recorded", calls: "calls", tools: "tools", budget: "budget", parentTurn: "from turn",
    passed: "passed", runningN: "running", failedN: "failed", blockedBy: "blocked by", graph: "Graph", nodes: "nodes",
    run: "Run", finalize: "Finalize", cancel: "Cancel", cancelNodeConfirm: "Cancel this LongTask node?",
    noSubagents: "No subagents in this conversation", noLongTasks: "No LongTasks in this conversation",
    validation: "validation", merge: "merge", commit: "commit", repair: "repair",
    currentTurn: "Current turn", moreFilters: "Filters", reset: "Reset", eventTypes: "Event types", searchEvents: "Search events", jobId: "job id", turnId: "turn id",
    perPage: "/ page", events: "events", page: "page", prev: "Previous page", next: "Next page",
    issuesOnly: "Issues / retries only", allEvents: "All events", clickForDetail: "Click an event for details", issue: "issue",
    saved: "saved", captureAt: "Call at",
    progress: "Progress", iterations: "Iterations", lastMessage: "Last message", error: "Error", writeScope: "Write scope", stories: "Stories",
  },
  zh: {
    todo: "待办", runs: "运行", context: "上下文", timeline: "时间线",
    subagents: "子 Agent", longTasks: "长任务", background: "后台进程", turns: "轮次",
    compactions: "压缩历史", capture: "LLM 抓包",
    timelineSession: "会话", timelineSubagents: "按子 Agent",
    captureThisSession: "当前会话", captureAll: "全部会话",
    captureGlobalHint: "抓包是全局开关：开启后会记录所有会话的模型调用。",
    captureTurn: "轮次", captureOther: "其他会话",
    tokens: "tokens", ofThreshold: "压缩阈值", messages: "条消息", window: "窗口", cacheHit: "缓存命中",
    skills: "技能", memory: "记忆", knowledge: "知识页", recall: "召回", toolResults: "大工具结果", archives: "归档对话",
    saTotal: "共", saActive: "进行中", saFailed: "需处理", saDone: "完成",
    objective: "目标", noObjective: "未记录目标", calls: "次调用", tools: "次工具", budget: "预算", parentTurn: "来自轮次",
    passed: "通过", runningN: "运行中", failedN: "失败", blockedBy: "阻塞于", graph: "流程图", nodes: "节点",
    run: "运行", finalize: "收尾", cancel: "取消", cancelNodeConfirm: "取消这个长任务节点？",
    noSubagents: "本会话没有子 Agent", noLongTasks: "本会话没有长任务",
    validation: "校验", merge: "合并", commit: "提交", repair: "修复",
    currentTurn: "当前轮次", moreFilters: "筛选", reset: "重置", eventTypes: "事件类型", searchEvents: "搜索事件", jobId: "job id", turnId: "turn id",
    perPage: "条 / 页", events: "个事件", page: "页", prev: "上一页", next: "下一页",
    issuesOnly: "只看问题 / 重试", allEvents: "全部事件", clickForDetail: "点击事件查看详情", issue: "问题",
    saved: "节省", captureAt: "调用于",
    progress: "进度", iterations: "迭代", lastMessage: "最近消息", error: "错误", writeScope: "写入范围", stories: "故事",
  },
};

export type InspectorText = (typeof text)["en"] & { status: Record<string, string> };

export function useInspectorText(): InspectorText {
  const locale = useLocaleStore((state) => state.locale);
  return { ...text[locale], status: statusWords(locale) };
}

/** A backend status word in the reader's language; an unknown word is shown as it came. */
export function statusLabel(it: InspectorText, status: string | undefined): string {
  const key = (status || "unknown").toLowerCase();
  return it.status[key] ?? status ?? it.status.unknown!;
}
