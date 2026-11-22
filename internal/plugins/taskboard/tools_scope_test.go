package taskboard

import (
	"context"
	"strings"
	"testing"
)

// scopedRunner builds the desktop-scoped tool over a ledger holding two cards:
// one this desktop delegated, one it did not.
func scopedRunner(t *testing.T) (toolRunner, Card, Card) {
	t.Helper()
	ledger := openTestLedger(t)
	project := seedProject(t, ledger)
	mine, err := ledger.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "本桌面委派的卡"})
	if err != nil {
		t.Fatalf("create mine: %v", err)
	}
	theirs, err := ledger.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "别的桌面的卡"})
	if err != nil {
		t.Fatalf("create theirs: %v", err)
	}
	scope := &CardScope{
		Desktop: "Godex工作桌面完善",
		Authorize: func(context.Context, string) (func(string) bool, error) {
			return func(cardID string) bool { return cardID == mine.ID }, nil
		},
	}
	runner, ok := NewScopedTaskboardTool(ledger, nil, scope).(toolRunner)
	if !ok {
		t.Fatal("scoped tool does not implement Execute")
	}
	return runner, mine, theirs
}

func callScoped(t *testing.T, runner toolRunner, args map[string]interface{}) (map[string]any, error) {
	t.Helper()
	out, err := runner.Execute(context.Background(), args)
	if err != nil {
		return nil, err
	}
	return parseResult(t, out), nil
}

// TestScopedTaskboardListHidesOtherDesktopsCards pins the browse surface: a lead
// must not even SEE another desktop's cards, or it would try to act on them and
// every action would then be refused.
func TestScopedTaskboardListHidesOtherDesktopsCards(t *testing.T) {
	runner, mine, theirs := scopedRunner(t)
	result, err := callScoped(t, runner, map[string]interface{}{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	raw, _ := result["cards"].([]any)
	ids := map[string]bool{}
	for _, item := range raw {
		if card, ok := item.(map[string]any); ok {
			if id, ok := card["id"].(string); ok {
				ids[id] = true
			}
		}
	}
	if !ids[mine.ID] {
		t.Fatalf("own delegated card %s missing from list: %v", mine.ID, ids)
	}
	if ids[theirs.ID] {
		t.Fatalf("another desktop's card %s leaked into the scoped list", theirs.ID)
	}
	if count, _ := result["count"].(float64); int(count) != len(ids) {
		t.Fatalf("count = %v, want %d (must match visible rows)", result["count"], len(ids))
	}
}

// TestScopedTaskboardRefusesOtherDesktopsCard covers every action that names a
// card: reading it, mutating it, and dispatching it all belong to the other
// desktop's lead, not this one.
func TestScopedTaskboardRefusesOtherDesktopsCard(t *testing.T) {
	runner, _, theirs := scopedRunner(t)
	for _, action := range []string{"get", "move", "comment_add", "checklist", "dispatch", "observe"} {
		args := map[string]interface{}{"action": action, "card_id": theirs.ID, "version": 1, "to": "todo"}
		if action == "checklist" {
			args["check_action"] = "check"
			args["index"] = 0
		}
		_, err := runner.Execute(context.Background(), args)
		if err == nil {
			t.Fatalf("%s on a foreign card was allowed", action)
		}
		if !strings.Contains(err.Error(), "was not delegated from") {
			t.Fatalf("%s refusal is not actionable: %v", action, err)
		}
	}
}

// TestScopedTaskboardAllowsOwnCard is the counterweight: the window must not be
// so tight that the lead cannot use the card it created. Otherwise the fix would
// reproduce the original "delegation cannot close" complaint.
func TestScopedTaskboardAllowsOwnCard(t *testing.T) {
	runner, mine, _ := scopedRunner(t)
	result, err := callScoped(t, runner, map[string]interface{}{"action": "get", "card_id": mine.ID})
	if err != nil {
		t.Fatalf("get own card: %v", err)
	}
	if result["card"] == nil {
		t.Fatalf("own card not returned: %v", result)
	}
}

// TestScopedTaskboardRefusesReconcile pins the one board-wide action that cannot
// be narrowed: a partial sweep would report "no problems" while other desktops'
// stuck runs went unseen.
func TestScopedTaskboardRefusesReconcile(t *testing.T) {
	runner, _, _ := scopedRunner(t)
	_, err := runner.Execute(context.Background(), map[string]interface{}{"action": "reconcile"})
	if err == nil {
		t.Fatal("reconcile was allowed on a scoped desktop")
	}
	if !strings.Contains(err.Error(), "whole board") {
		t.Fatalf("reconcile refusal should say why: %v", err)
	}
}

// TestUnscopedTaskboardStillSeesWholeBoard guards the PJM: adding a scope must not
// narrow the board for the session whose job IS the board.
func TestUnscopedTaskboardStillSeesWholeBoard(t *testing.T) {
	ledger := openTestLedger(t)
	project := seedProject(t, ledger)
	if _, err := ledger.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.CreateCard(CreateCardInput{ProjectID: project.ID, Title: "b"}); err != nil {
		t.Fatal(err)
	}
	runner, ok := NewTaskboardTool(ledger).(toolRunner)
	if !ok {
		t.Fatal("tool does not implement Execute")
	}
	result, err := callScoped(t, runner, map[string]interface{}{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if count, _ := result["count"].(float64); int(count) != 2 {
		t.Fatalf("unscoped list count = %v, want 2", result["count"])
	}
}
