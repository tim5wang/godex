// Backend status words in the reader's language. One table, so a job reads "运行中" on its
// card, in the inspector and in the to-do list alike. An unknown word is shown as it came.
const words: Record<"en" | "zh", Record<string, string>> = {
  en: {
    running: "Running", pending: "Pending", completed: "Completed", failed: "Failed", error: "Error", canceled: "Canceled", cancelled: "Canceled",
    interrupted: "Interrupted", pending_approval: "Awaiting approval", resuming: "Resuming", merged: "Merged", no_changes: "No changes",
    timeout: "Timed out", timed_out: "Timed out", updated: "Updated", queued: "Queued", unknown: "Unknown", pass: "Pass", fail: "Fail",
    passed: "Passed", committed: "Committed", skipped: "Skipped", started: "Started", conflicted: "Conflicted",
  },
  zh: {
    running: "运行中", pending: "等待中", completed: "已完成", failed: "失败", error: "出错", canceled: "已取消", cancelled: "已取消",
    interrupted: "已中断", pending_approval: "等待审批", resuming: "恢复中", merged: "已合并", no_changes: "无改动",
    timeout: "超时", timed_out: "超时", updated: "已更新", queued: "排队中", unknown: "未知", pass: "通过", fail: "未通过",
    passed: "通过", committed: "已提交", skipped: "已跳过", started: "已开始", conflicted: "有冲突",
  },
};

export function statusText(locale: "en" | "zh", status: string | undefined): string {
  const key = (status || "unknown").toLowerCase();
  return words[locale][key] ?? status ?? words[locale].unknown!;
}

export function statusWords(locale: "en" | "zh"): Record<string, string> {
  return words[locale];
}
