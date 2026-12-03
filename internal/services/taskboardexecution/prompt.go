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
		// Only what the taskboard tool description does not already say. The old
		// five-line block restated action names that the tool schema lists, so it
		// was paid on every card for nothing.
		builder.WriteString("任务看板有一条任务卡需要你在当前对话中执行。卡片已置 in_progress，无需 move。\n")
		builder.WriteString("- 需要验收清单或评论时用 taskboard action=get\n")
		builder.WriteString("- 写文件后用 action=report_touched 上报改到的包路径\n")
		builder.WriteString("- 完成后 action=move to=in_review 提交人工验收，并给出结构化总结（做了什么/改动文件/自验结果/剩余风险）\n")
	} else {
		builder.WriteString("按文末的员工交付指令执行。任务卡已进入 in_progress，由 GoDex 管理状态。需要核对最新清单或评论时可用 taskboard action=get。实际改了文件后，用 taskboard action=report_touched 上报修改的路径。\n")
	}
	builder.WriteString("\n")
	builder.WriteString("# 任务 " + card.ID + "\n")
	builder.WriteString("标题: " + card.Title + "\n")
	// Guard against a card whose prompt already embeds the description or the
	// acceptance text. Whoever built the prompt may legitimately have copied it
	// in; rendering it a second time here is what produced 43% literal
	// repetition on a real delegation, so containment decides who wins.
	if card.Description != "" && !alreadyRendered(card.Prompt, card.Description) {
		builder.WriteString("描述: " + card.Description + "\n")
	}
	if card.Prompt != "" {
		builder.WriteString("\n执行指令:\n" + card.Prompt + "\n")
	}
	if pending := unrenderedChecklist(card.Prompt, card.Checklist); len(pending) > 0 {
		builder.WriteString("\n验收清单:\n")
		for _, item := range pending {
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

// alreadyRendered reports whether body already carries text, so the caller can
// skip a second copy. Whitespace-insensitive, because the same sentence pasted
// into a prompt usually differs only in trailing newlines.
func alreadyRendered(prompt, text string) bool {
	text = strings.TrimSpace(text)
	if prompt == "" || text == "" {
		return false
	}
	return strings.Contains(strings.Join(strings.Fields(prompt), " "), strings.Join(strings.Fields(text), " "))
}

// unrenderedChecklist drops acceptance items the prompt already states.
func unrenderedChecklist(prompt string, checklist []taskboard.ChecklistItem) []taskboard.ChecklistItem {
	pending := make([]taskboard.ChecklistItem, 0, len(checklist))
	for _, item := range checklist {
		if alreadyRendered(prompt, item.Text) {
			continue
		}
		pending = append(pending, item)
	}
	return pending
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
