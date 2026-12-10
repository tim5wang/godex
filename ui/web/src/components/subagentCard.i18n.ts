import { useLocaleStore } from "../store/locale";
import { statusText } from "../lib/statusText";

const text = {
  en: {
    show: "Show details", hide: "Hide details", current: "Now", budgetReached: "Subagent reached its turn budget",
    worktree: "Worktree", branch: "Git branch", allowedTools: "Allowed tools", capabilities: "Capabilities", prompt: "Prompt", recovery: "Recovery hint",
    turn: "turn", max: "max",
    meta: { objective: "objective", identity: "identity", turn: "turn", role: "role", budget: "budget", "max turns": "max turns", iter: "iter", calls: "calls", tools: "tools", model: "model", isolation: "isolation", origin: "origin", cleanup: "cleanup", merge: "merge", scope: "scope" } as Record<string, string>,
  },
  zh: {
    show: "展开详情", hide: "收起详情", current: "当前", budgetReached: "子 Agent 已用完轮次预算",
    worktree: "工作树", branch: "Git 分支", allowedTools: "可用工具", capabilities: "能力", prompt: "提示词", recovery: "恢复建议",
    turn: "轮", max: "上限",
    meta: { objective: "目标", identity: "身份", turn: "轮次", role: "角色", budget: "预算", "max turns": "轮次上限", iter: "迭代", calls: "调用", tools: "工具", model: "模型", isolation: "隔离", origin: "来源", cleanup: "清理", merge: "合并", scope: "写入范围" } as Record<string, string>,
  },
};

export function useSubagentCardText() {
  const locale = useLocaleStore((state) => state.locale);
  return { ...text[locale], status: (value: string | undefined) => statusText(locale, value) };
}
