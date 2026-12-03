package taskboardexecution

import (
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

func delegationCard() taskboard.Card {
	return taskboard.Card{
		ID:          "t-1",
		Title:       "验证某项效果",
		Description: "背景说明：需要收集足够样本后再下结论。",
		Checklist: []taskboard.ChecklistItem{
			{Text: "输出对比表"},
			{Text: "贴真实输出样例"},
			{Text: "报告写入 docs/plans/"},
		},
	}
}

// The delegated message used to render the description and the acceptance list
// twice: the card prompt had already embedded them, and this renderer printed
// them again. On a real card that was 1580 of 3669 characters, 43% repetition.
func TestPromptDoesNotRepeatDescriptionAlreadyInCardPrompt(t *testing.T) {
	card := delegationCard()
	card.Prompt = "# 简报\n\n本次委派：" + card.Description

	out := prompt(card, "/work", "")

	if strings.Count(out, "背景说明：需要收集足够样本后再下结论。") != 1 {
		t.Fatalf("description should appear once, got %d", strings.Count(out, "背景说明：需要收集足够样本后再下结论。"))
	}
}

func TestPromptDoesNotRepeatChecklistItemsAlreadyInCardPrompt(t *testing.T) {
	card := delegationCard()
	card.Prompt = "验收：\n- 输出对比表\n- 贴真实输出样例\n"

	out := prompt(card, "/work", "")

	for _, item := range []string{"输出对比表", "贴真实输出样例"} {
		if got := strings.Count(out, item); got != 1 {
			t.Fatalf("checklist item %q should appear once, got %d", item, got)
		}
	}
	// The item the prompt did not mention must still be rendered, otherwise
	// hiding repeats would silently drop acceptance criteria.
	if !strings.Contains(out, "报告写入 docs/plans/") {
		t.Fatal("unrendered checklist item must still be shown")
	}
}

// Containment must be whitespace-insensitive: the same sentence pasted into a
// prompt usually differs only in newlines, and a false negative would print it
// twice again.
func TestPromptDeduplicatesAcrossWhitespaceDifferences(t *testing.T) {
	card := delegationCard()
	card.Prompt = "本次委派：背景说明：需要收集足够样本后再下结论。\n\n验收：\n- 输出对比表\n"

	out := prompt(card, "/work", "")

	if strings.Count(out, "背景说明：需要收集足够样本后再下结论。") != 1 {
		t.Fatalf("description repeated despite whitespace-only difference")
	}
	if strings.Count(out, "输出对比表") != 1 {
		t.Fatalf("checklist item repeated despite whitespace-only difference")
	}
}

// When the prompt carries none of the card fields, everything must still be
// rendered — dedup must not degrade the normal path.
func TestPromptRendersEverythingWhenPromptHasNoOverlap(t *testing.T) {
	card := delegationCard()
	card.Prompt = "# 只讲怎么做\n先读代码再动手。"

	out := prompt(card, "/work", "")

	for _, want := range []string{"背景说明", "输出对比表", "贴真实输出样例", "报告写入 docs/plans/", "验收清单"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in prompt", want)
		}
	}
}

// The generic action list belongs to the taskboard tool schema, not to every
// card message: it was ~275 characters of identical boilerplate per card.
func TestPromptKeepsActionBoilerplateShort(t *testing.T) {
	card := delegationCard()
	out := prompt(card, "/work", "")

	for _, redundant := range []string{
		"状态确认：派工时卡片已自动置为 in_progress（StartExecution 置位），无需再 move；直接执行即可",
		"执行：按卡片 Prompt 干活，用 taskboard action=checklist 勾选验收项（附证据）",
		"动态观测：写文件后用 taskboard action=report_touched 上报实际改到的包路径（如 [\"internal/platform/tooling\"]）",
	} {
		if strings.Contains(out, redundant) {
			t.Fatalf("action boilerplate should come from the tool schema, found %q", redundant)
		}
	}
	// The parts that are NOT in the tool schema must survive.
	if !strings.Contains(out, "in_review") || !strings.Contains(out, "report_touched") {
		t.Fatal("completion and observation contract must remain in the message")
	}
}

// Managed deliveries carry employee instructions; the card prompt must still be
// included and no action list should be re-added.
func TestManagedPromptKeepsDeliveryInstructions(t *testing.T) {
	card := delegationCard()
	card.Prompt = "执行指令正文"

	out := ManagedPrompt(card, "/work", "员工交付指令：附测试结果。")

	if !strings.Contains(out, "员工交付指令") {
		t.Fatal("delivery instructions missing")
	}
	if !strings.Contains(out, "执行指令正文") {
		t.Fatal("card prompt missing")
	}
	if strings.Contains(out, "完成后 action=move to=in_review") {
		t.Fatal("managed path should not add the default action list")
	}
}
