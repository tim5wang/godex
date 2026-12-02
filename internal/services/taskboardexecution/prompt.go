// Package taskboardexecution builds product-neutral execution instructions.
package taskboardexecution

import (
	"strings"

	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// Prompt returns the self-contained message a worker receives for one card.
// It names the taskboard contract explicitly so a reused worker session does
// not depend on an earlier execution's model context.
func Prompt(card taskboard.Card, rootDir string) string {
	return prompt(card, rootDir, "")
}

func ManagedPrompt(card taskboard.Card, rootDir, deliveryInstructions string) string {
	return prompt(card, rootDir, deliveryInstructions)
}

func prompt(card taskboard.Card, rootDir, deliveryInstructions string) string {
	var builder strings.Builder
	if deliveryInstructions == "" {
		builder.WriteString("任务看板有一条任务卡需要你在当前对话中认领并执行。用 taskboard 工具：\n")
		builder.WriteString("- 先 taskboard action=get 读卡片（含评论与验收清单）\n")
		builder.WriteString("- 状态确认：派工时卡片已自动置为 in_progress（StartExecution 置位），无需再 move；直接执行即可\n")
		builder.WriteString("- 执行：按卡片 Prompt 干活，用 taskboard action=checklist 勾选验收项（附证据）\n")
		builder.WriteString("- 动态观测：写文件后用 taskboard action=report_touched 上报实际改到的包路径（如 [\"internal/platform/tooling\"]）\n")
		builder.WriteString("- 完成：taskboard action=move to=in_review（提交人工验收）\n")
		builder.WriteString("完成后在对话里输出结构化总结（做了什么/改动文件/自验结果/剩余风险）。\n")
	} else {
		builder.WriteString("按文末的员工交付指令执行。任务卡已进入 in_progress，由 GoDex 管理状态。需要核对最新清单或评论时可用 taskboard action=get。实际改了文件后，用 taskboard action=report_touched 上报修改的路径。\n")
	}
	builder.WriteString("\n")
	builder.WriteString("# 任务 " + card.ID + "\n")
	builder.WriteString("标题: " + card.Title + "\n")
	if card.Description != "" {
		builder.WriteString("描述: " + card.Description + "\n")
	}
	if card.Prompt != "" {
		builder.WriteString("\n执行指令:\n" + card.Prompt + "\n")
	}
	if len(card.Checklist) > 0 {
		builder.WriteString("\n验收清单:\n")
		for _, item := range card.Checklist {
			builder.WriteString("- [ ] " + item.Text + "\n")
		}
	}
	if len(card.Comments) > 0 && deliveryInstructions == "" {
		builder.WriteString("\n评论（最新需求，先读后动）:\n")
		for _, comment := range card.Comments {
			builder.WriteString("- [" + comment.Author + "] " + comment.Text + "\n")
		}
	}
	if rootDir != "" {
		builder.WriteString("\n工作目录边界: " + rootDir + "\n")
	}
	writeResearch(&builder, card.Research)
	builder.WriteString(deliveryInstructions)
	return builder.String()
}

func writeResearch(builder *strings.Builder, research *taskboard.Research) {
	if research == nil || research.IsEmpty() {
		return
	}
	builder.WriteString("\n### 已由 PJM 验证（不必重复排查）\n")
	if len(research.Facts) > 0 {
		builder.WriteString("已验证事实:\n")
		for _, fact := range research.Facts {
			builder.WriteString("- " + fact + "\n")
		}
	}
	if len(research.Locations) > 0 {
		builder.WriteString("\n关键落点（文件:行号）:\n")
		for _, location := range research.Locations {
			builder.WriteString("- " + location + "\n")
		}
	}
	if len(research.ExcludedPaths) > 0 {
		builder.WriteString("\n排除路径（不必排查）:\n")
		for _, path := range research.ExcludedPaths {
			builder.WriteString("- " + path + "\n")
		}
	}
	builder.WriteString("\n### 执行时需自行验证的开放点\n")
	if len(research.OpenQuestions) > 0 {
		for _, question := range research.OpenQuestions {
			builder.WriteString("- " + question + "\n")
		}
		return
	}
	builder.WriteString("（无待验证项，按已验证事实推进）\n")
}
