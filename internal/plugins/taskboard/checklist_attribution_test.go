package taskboard

import (
	"strings"
	"testing"
)

// The acceptance checklist is the gate a human reads before accepting a card. An
// agent may tick items (the lead does, deliberately), so the point of these tests is
// ATTRIBUTION rather than prohibition: a reviewer has to be able to tell which items
// were self-reported and therefore worth re-checking by hand.
//
// Before this, ChecklistCheck stamped only Done+Evidence, so a card could read
// "3/3 完成" with nothing distinguishing a verified item from one an agent ticked
// while reporting on its own work.

// TestChecklistCheckRecordsWhoAndWhen pins the attribution on the happy path.
func TestChecklistCheckRecordsWhoAndWhen(t *testing.T) {
	l := openTestLedger(t)
	project := seedProject(t, l)
	card, err := l.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "验收留痕", Checklist: []string{"能被复现"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	updated, err := l.ChecklistCheck(card.ID, card.Version, "web-session-abcd", 0, "go test ./... 通过")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	item := updated.Checklist[0]
	if item.CheckedBy != "web-session-abcd" {
		t.Fatalf("CheckedBy = %q, want the session that ticked it", item.CheckedBy)
	}
	if strings.TrimSpace(item.CheckedAt) == "" {
		t.Fatal("CheckedAt not recorded")
	}
	if item.Evidence != "go test ./... 通过" {
		t.Fatalf("Evidence = %q, want it preserved", item.Evidence)
	}
}

// TestChecklistUncheckClearsAttribution: a cleared check must not keep naming an
// actor, or the card would claim an attribution for a verdict that no longer exists.
func TestChecklistUncheckClearsAttribution(t *testing.T) {
	l := openTestLedger(t)
	project := seedProject(t, l)
	card, err := l.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "撤销留痕", Checklist: []string{"能被复现"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	checked, err := l.ChecklistCheck(card.ID, card.Version, "agent-x", 0, "自测通过")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	cleared, err := l.ChecklistUncheck(checked.ID, checked.Version, "human", 0)
	if err != nil {
		t.Fatalf("uncheck: %v", err)
	}
	item := cleared.Checklist[0]
	if item.CheckedBy != "" || item.CheckedAt != "" {
		t.Fatalf("attribution survived an uncheck: by=%q at=%q", item.CheckedBy, item.CheckedAt)
	}
	if item.Done || item.Evidence != "" {
		t.Fatalf("done/evidence survived an uncheck: done=%v evidence=%q", item.Done, item.Evidence)
	}
}

// TestChecklistAttributionIsPerItem: each item carries its own record, so a card
// where an agent ticked one line and a human ticked another stays readable.
func TestChecklistAttributionIsPerItem(t *testing.T) {
	l := openTestLedger(t)
	project := seedProject(t, l)
	card, err := l.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "混合留痕", Checklist: []string{"agent 自测", "人工复核"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	step, err := l.ChecklistCheck(card.ID, card.Version, "agent-lead", 0, "自测")
	if err != nil {
		t.Fatalf("check 0: %v", err)
	}
	step, err = l.ChecklistCheck(step.ID, step.Version, "human", 1, "人工确认")
	if err != nil {
		t.Fatalf("check 1: %v", err)
	}
	if step.Checklist[0].CheckedBy != "agent-lead" {
		t.Fatalf("item0 attribution = %q, want agent-lead", step.Checklist[0].CheckedBy)
	}
	if step.Checklist[1].CheckedBy != "human" {
		t.Fatalf("item1 attribution = %q, want human", step.Checklist[1].CheckedBy)
	}
}
