package taskboard

import (
	"context"
	"testing"
)

// Ticking acceptance items one per roundtrip was the single largest avoidable
// cost in the recorded history: 418 check calls, 76% of them inside consecutive
// runs (longest 18), so 105 chains spent 439 calls where 105 would do. The
// `checks` array lets one call cover a whole chain.
func TestChecklistBatchChecksSeveralItemsInOneCall(t *testing.T) {
	// Read the ledger directly: the tool's `get` returns a compact view with
	// counters only, so per-item evidence is not visible through the tool.
	ledger := openTestLedger(t)
	raw, ok := NewTaskboardTool(ledger).(toolRunner)
	if !ok {
		t.Fatal("tool does not implement Execute")
	}
	tool := raw

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "batch card",
		"checklist": []interface{}{"one", "two", "three"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	res = mustExec(t, tool, map[string]interface{}{
		"action":       "checklist",
		"card_id":      cardID,
		"version":      version,
		"check_action": "check",
		"checks": []interface{}{
			map[string]interface{}{"index": float64(0), "evidence": "proof-0"},
			map[string]interface{}{"index": float64(1), "evidence": "proof-1"},
			map[string]interface{}{"index": float64(2), "evidence": "proof-2"},
		},
	})
	if got := int(res["checklist_done"].(float64)); got != 3 {
		t.Fatalf("expected all 3 items checked in one call, got %v", res["checklist_done"])
	}

	// Every item kept its own evidence, so batching did not collapse attribution.
	card, err := ledger.GetCard(cardID)
	if err != nil {
		t.Fatalf("read card: %v", err)
	}
	want := []string{"proof-0", "proof-1", "proof-2"}
	if len(card.Checklist) != len(want) {
		t.Fatalf("expected %d items, got %d", len(want), len(card.Checklist))
	}
	for i, item := range card.Checklist {
		if !item.Done {
			t.Fatalf("item %d not done: %+v", i, item)
		}
		if item.Evidence != want[i] {
			t.Fatalf("item %d evidence = %q, want %q", i, item.Evidence, want[i])
		}
	}
}

// The legacy single-index form must keep working: prompts and workers already
// use it, and the batch form is an addition, not a replacement.
func TestChecklistSingleIndexStillWorks(t *testing.T) {
	tool := newTool(t)

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "single card",
		"checklist": []interface{}{"only", "second"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	res = mustExec(t, tool, map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "check", "index": float64(1), "evidence": "solo",
	})
	if got := int(res["checklist_done"].(float64)); got != 1 {
		t.Fatalf("expected 1 checked item, got %v", res["checklist_done"])
	}
}

// Passing both forms is a caller bug: silently preferring one would check items
// the caller did not intend to touch.
func TestChecklistRejectsIndexAndChecksTogether(t *testing.T) {
	tool := newTool(t)

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "mixed card",
		"checklist": []interface{}{"a", "b"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "check",
		"index":        float64(0),
		"checks":       []interface{}{map[string]interface{}{"index": float64(1)}},
	})
	if err == nil {
		t.Fatal("expected mixing index and checks to be refused")
	}
}

// An out-of-range index inside a batch must fail the call rather than silently
// checking the valid prefix and reporting success.
func TestChecklistBatchFailsOnOutOfRangeIndex(t *testing.T) {
	tool := newTool(t)

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "range card",
		"checklist": []interface{}{"a", "b"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	_, err := tool.Execute(context.Background(), map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "check",
		"checks": []interface{}{
			map[string]interface{}{"index": float64(0)},
			map[string]interface{}{"index": float64(9)},
		},
	})
	if err == nil {
		t.Fatal("expected out-of-range batch index to fail")
	}
}

// The batch form must also support uncheck, because a worker correcting a
// mistaken tick should not need one roundtrip per item either.
func TestChecklistBatchUnchecks(t *testing.T) {
	tool := newTool(t)

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "uncheck card",
		"checklist": []interface{}{"a", "b"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	res = mustExec(t, tool, map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "check",
		"checks": []interface{}{
			map[string]interface{}{"index": float64(0)},
			map[string]interface{}{"index": float64(1)},
		},
	})
	version = resultVersion(res)

	res = mustExec(t, tool, map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "uncheck",
		"checks": []interface{}{
			map[string]interface{}{"index": float64(0)},
			map[string]interface{}{"index": float64(1)},
		},
	})
	if got := int(res["checklist_done"].(float64)); got != 0 {
		t.Fatalf("expected 0 checked items after batch uncheck, got %v", res["checklist_done"])
	}
}

// A call with neither form must still produce the actionable legacy error.
func TestChecklistCheckRequiresIndexOrChecks(t *testing.T) {
	tool := newTool(t)

	res := mustExec(t, tool, map[string]interface{}{
		"action":    "create",
		"title":     "empty card",
		"checklist": []interface{}{"a"},
	})
	cardID, _ := res["card"].(map[string]any)["id"].(string)
	version := resultVersion(res)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{
		"action": "checklist", "card_id": cardID, "version": version,
		"check_action": "check",
	}); err == nil {
		t.Fatal("expected missing index/checks to fail")
	}
}
