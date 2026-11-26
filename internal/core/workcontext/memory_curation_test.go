package workcontext

import (
	"errors"
	"testing"
	"time"
)

func TestHumanMemoryCurationFreezesAndAudits(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "curation")
	before, err := s.CreateFact(ctx, owner, desk.ID, FactInput{Title: "Original", Content: "Old content", Kind: "fact", Scope: `{"platform":"ios"}`})
	if err != nil {
		t.Fatal(err)
	}
	frozen, content := true, "Corrected content"
	edit := HumanFactEdit{Content: &content, Frozen: &frozen, Confirm: true, Reason: "Verified against the test artifact", IfVersion: before.Version}
	fact, err := s.EditMemoryFact(ctx, owner, desk.ID, before.ID, edit)
	if err != nil || fact.Version != before.Version+1 || !fact.Frozen || !fact.Current(time.Now()) || fact.Content != content {
		t.Fatalf("edit = %+v, %v", fact, err)
	}
	if _, err := s.EditMemoryFact(ctx, owner, desk.ID, before.ID, edit); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	if _, err := s.EditMemoryFact(ctx, Scope{TenantID: owner.TenantID, OwnerID: "other"}, desk.ID, before.ID, edit); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign edit: %v", err)
	}
	if _, err := s.ApplyMemoryVerification(ctx, owner, desk.ID, "session", "turn", []VerificationOperation{{
		Action: "archive", FactID: fact.ID, IfVersion: fact.Version, Reason: "Retire old entry",
	}}); !errors.Is(err, errFrozenFact) {
		t.Fatalf("Agent changed locked fact: %v", err)
	}
	other, err := s.CreateFact(ctx, owner, desk.ID, FactInput{Title: "Competing", Content: "Different content", Kind: fact.Kind, Scope: fact.Scope})
	if err != nil {
		t.Fatal(err)
	}
	mutations, issues := planDreamOrganization(map[string]Fact{fact.ID: fact, other.ID: other}, DreamResult{Conflicts: [][]string{{fact.ID, other.ID}}}, time.Now())
	if len(issues) != 1 || len(mutations) != 1 || mutations[0].Before.ID != other.ID {
		t.Fatalf("Dream did not preserve owner decision: %+v %+v", mutations, issues)
	}
	use := false
	stopped, err := s.EditMemoryFact(ctx, owner, desk.ID, fact.ID, HumanFactEdit{Use: &use, IfVersion: fact.Version, Reason: "Stop using"})
	if err != nil || stopped.Current(time.Now()) || !stopped.Frozen {
		t.Fatalf("stop = %+v %v", stopped, err)
	}
	restored, err := s.EditMemoryFact(ctx, owner, desk.ID, fact.ID, HumanFactEdit{Undo: true, IfVersion: stopped.Version, Reason: "Restore"})
	if err != nil || restored.Version != stopped.Version+1 || restored.Content != fact.Content || !restored.Current(time.Now()) || !restored.Frozen {
		t.Fatalf("restore = %+v %v", restored, err)
	}
	audit, err := s.MemoryVerificationHistory(ctx, owner, desk.ID, "", "")
	if err != nil || len(audit) != 3 || audit[2].ActorID != owner.OwnerID || audit[2].Entries[0].Changes[0].Before.Content != before.Content {
		t.Fatalf("audit = %+v %v", audit, err)
	}
}

func TestBackgroundMemoryVerificationRequiresActualUserEvidence(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "background")
	for _, tc := range []struct {
		content, id, sourceKind, want string
		interactive, successful       bool
	}{
		{"用中文回答", "user", "user_statement", "confirmed", true, false},
		{"用英文回答", "user", "user_statement", "observed", true, false},
		{"用德文回答", "user", "user_statement", "observed", false, false},
		{"未经用户确认的偏好", "tool:run", "tool_result", "observed", false, true},
	} {
		job := ExtractionJob{ContextID: desk.ID, SessionID: "s", TurnID: tc.content,
			Sources: []ExtractionSource{{ID: tc.id, Kind: tc.sourceKind, Text: "记住这个桌面偏好：" + tc.content, SHA256: observationKey(FactInput{Content: tc.content}), Interactive: tc.interactive, Successful: tc.successful}}}
		if queued, err := s.EnqueueMemoryExtraction(ctx, owner, job); err != nil || !queued {
			t.Fatalf("queue = %v %v", queued, err)
		}
		claimed, err := s.ClaimMemoryExtraction(ctx, owner, desk.ID, time.Now())
		if err != nil || claimed == nil {
			t.Fatalf("claim = %v %v", claimed, err)
		}
		result := ExtractionResult{Observations: []ExtractedObservation{{Title: tc.content, Content: tc.content, Kind: "preference", SourceIDs: []string{tc.id}}}}
		if err := s.FinishMemoryExtraction(ctx, owner, *claimed, result, nil); err != nil {
			t.Fatal(err)
		}
		facts, err := s.Facts(ctx, owner, desk.ID)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range facts {
			if f.Content == tc.content {
				found = f.Status == tc.want
			}
		}
		if !found {
			t.Fatalf("%s: wanted %s, facts = %+v", tc.content, tc.want, facts)
		}
	}
}

func TestDreamEvidenceReviewIsVersionedAndDoesNotPublish(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "shadow")
	fact, _, err := s.CaptureObservation(ctx, owner, desk.ID, FactInput{
		Title: "Test run", Content: "The fixture passed", Kind: "fact", Scope: `{"fixture":"small"}`,
		Source: "extraction://fixture", SourceExcerpt: "tool:check [tool_result]: 1 passed, 0 failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	in, _, err := s.BeginDream(ctx, owner, desk.ID, false, false, now)
	if err != nil || in == nil {
		t.Fatalf("begin: %+v %v", in, err)
	}
	result := DreamResult{EvidenceReviews: []DreamEvidenceReview{
		{FactID: fact.ID, Verdict: "supported", Quote: "all production tests passed", Reason: "Overstated"},
		{FactID: fact.ID, Verdict: "supported", Quote: "1 passed, 0 failed", Reason: "The fixture result is explicit"},
	}}
	if err := s.FinishDream(ctx, owner, *in, result, nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := s.Fact(ctx, owner, desk.ID, fact.ID)
	if err != nil || current != fact {
		t.Fatalf("shadow review published a fact: %+v %v", current, err)
	}
	runs, err := s.DreamRuns(ctx, owner, desk.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	stored := runs[0]["result"].(map[string]any)
	reviews := stored["evidence_reviews"].([]any)
	if len(reviews) != 1 || reviews[0].(map[string]any)["quote"] != "1 passed, 0 failed" {
		t.Fatalf("unverified review quote in audit: %+v", reviews)
	}
}
