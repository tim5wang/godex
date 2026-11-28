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
	restored, err := s.EditMemoryFact(ctx, owner, desk.ID, fact.ID, HumanFactEdit{Undo: true, Previous: &fact, IfVersion: stopped.Version, Reason: "Restore"})
	if err != nil || restored.Version != stopped.Version+1 || restored.Content != fact.Content || !restored.Current(time.Now()) || !restored.Frozen {
		t.Fatalf("restore = %+v %v", restored, err)
	}
	audit, err := verificationHistoryForTest(s, ctx, owner, desk.ID, "", "")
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
		claimed, err := s.ClaimMemoryExtraction(ctx, owner, desk.ID, false, time.Now())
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
	if err != nil || current.Version != fact.Version || current.Status != fact.Status || current.Content != fact.Content {
		t.Fatalf("shadow review published a fact: %+v %v", current, err)
	}
	runs, err := memoryRuns(t, ctx, s, owner, desk.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	stored := runs[0]["result"].(map[string]any)
	reviews := stored["evidence_reviews"].([]any)
	if len(reviews) != 1 || reviews[0].(map[string]any)["quote"] != "1 passed, 0 failed" {
		t.Fatalf("unverified review quote in audit: %+v", reviews)
	}
}

func TestDreamPersistsKnowledgePagesAndTranscriptReviews(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "knowledge pages")
	fact, err := s.CreateFact(ctx, owner, desk.ID, FactInput{
		Title: "Build command", Content: "Use make test for the scoped package",
		Kind: "method", Scope: `{"repo":"godex"}`,
		Source: "transcript://session", SourceSessionID: "session-1",
		SourceTurnID: "turn-1", SourceTranscript: "archive.json",
		ObservedAt: "2026-11-12T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	in, _, err := s.BeginDream(ctx, owner, desk.ID, false, false, now)
	if err != nil || in == nil {
		t.Fatalf("begin: %+v %v", in, err)
	}
	in.Transcripts = []DreamTranscriptEvidence{{
		SessionID: "session-1", TurnID: "turn-1", Ref: "archive.json",
		Text: "user: use make test\nassistant: make test passed", Digest: "digest",
	}}
	result := DreamResult{
		EvidenceReviews: []DreamEvidenceReview{{
			FactID: fact.ID, Verdict: "supported",
			Quote: "make test passed", Reason: "The transcript records the exact command result",
		}},
		Representations: []DreamRepresentation{{
			Kind: "learning", Title: "GoDex verification",
			Content: "Run make test for this repository.",
			Trigger: "before merging a GoDex change", FailureMode: "merging without regression coverage",
			ValidatedMethod: "run make test and inspect the failure output",
			Counterexample:  "a documentation-only edit still needs link checks",
			SourceFactIDs:   []string{fact.ID},
		}},
	}
	if err := s.FinishDream(ctx, owner, *in, result, nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	runs, err := memoryRuns(t, ctx, s, owner, desk.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %+v %v", runs, err)
	}
	stored := runs[0]["result"].(map[string]any)
	if reviews, ok := stored["evidence_reviews"].([]any); !ok || len(reviews) != 1 {
		t.Fatalf("transcript review was not retained: %+v", stored)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM wc_memory_representations WHERE tenant_id=? AND context_id=? AND kind='learning'`, owner.TenantID, desk.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("Dream representation rows = %d", count)
	}
}

func TestTranscriptReviewRejectsUnmatchedQuote(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "transcript validation")
	fact, err := s.CreateFact(ctx, owner, desk.ID, FactInput{
		Title: "Observed", Content: "The fixture passed", Kind: "fact",
		Scope: `{"fixture":"small"}`, Source: "transcript://session",
		SourceSessionID: "session-1", SourceTurnID: "turn-1",
		SourceTranscript: "archive.json", ObservedAt: "2026-11-12T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	in, _, err := s.BeginDream(ctx, owner, desk.ID, false, false, now)
	if err != nil {
		t.Fatal(err)
	}
	in.Transcripts = []DreamTranscriptEvidence{{
		SessionID: "session-1", TurnID: "turn-1", Ref: "archive.json",
		Text: "user: fixture small passed", Digest: "digest",
	}}
	result := DreamResult{EvidenceReviews: []DreamEvidenceReview{{
		FactID: fact.ID, Verdict: "supported", Quote: "production passed",
		Reason: "unsupported quote",
	}}}
	if err := s.FinishDream(ctx, owner, *in, result, nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	runs, _ := memoryRuns(t, ctx, s, owner, desk.ID)
	stored := runs[0]["result"].(map[string]any)
	if _, exists := stored["evidence_reviews"]; exists {
		t.Fatalf("invalid transcript review retained: %+v", stored)
	}
}

func TestMemoryReferenceTelemetryDoesNotDirtyDream(t *testing.T) {
	s := newTestStore(t)
	ctx, owner := t.Context(), testScope()
	desk := mustCreate(t, s, owner, "usage telemetry")
	fact, err := s.CreateFact(ctx, owner, desk.ID, FactInput{
		Title: "Referenced", Content: "used by a confirmed turn", Kind: "fact",
		Scope: `{"env":"test"}`, Source: "fixture://reference",
		ObservedAt: "2026-11-12T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := s.MemoryState(ctx, owner, desk.ID)
	if err := s.MarkFactsReferenced(ctx, owner, desk.ID, []string{fact.ID}); err != nil {
		t.Fatal(err)
	}
	after, _ := s.MemoryState(ctx, owner, desk.ID)
	if after.SourceSeq != before.SourceSeq {
		t.Fatalf("reference telemetry dirtied Dream: %+v -> %+v", before, after)
	}
	got, err := s.Fact(ctx, owner, desk.ID, fact.ID)
	if err != nil || got.LastReferencedAt == "" || got.Version != fact.Version {
		t.Fatalf("reference telemetry = %+v %v", got, err)
	}
}

func TestDreamCadenceUsesRecentRecallWithoutMovingWatermark(t *testing.T) {
	for _, tc := range []struct {
		name   string
		used   bool
		wantMS int64
	}{
		{"cold desktop backs off", false, 12 * 60 * 60 * 1000},
		{"hot desktop checks sooner", true, 3 * 60 * 60 * 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx, owner := t.Context(), testScope()
			desk := mustCreate(t, s, owner, tc.name)
			fact, err := s.CreateFact(ctx, owner, desk.ID, FactInput{
				Title: "hot", Content: "used",
				Kind: "fact", Scope: `{"env":"test"}`,
				Source: "fixture://cadence", ObservedAt: "2026-11-12T00:00:00Z",
			})
			if err != nil {
				t.Fatal(err)
			}
			fact, err = s.ReviewFact(ctx, owner, desk.ID, fact.ID, FactReview{Status: "confirmed", IfVersion: fact.Version})
			if err != nil {
				t.Fatal(err)
			}
			if tc.used {
				if err := s.MarkFactsReferenced(ctx, owner, desk.ID, []string{fact.ID}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC()
			in, _, err := s.BeginDream(ctx, owner, desk.ID, false, false, now)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := s.MemoryState(ctx, owner, desk.ID)
			if err := s.FinishDream(ctx, owner, *in, DreamResult{}, nil, now); err != nil {
				t.Fatal(err)
			}
			after, _ := s.MemoryState(ctx, owner, desk.ID)
			if after.SourceSeq != before.SourceSeq {
				t.Fatalf("cadence changed source watermark: %+v -> %+v", before, after)
			}
			next, err := time.Parse(time.RFC3339Nano, after.NextRunAt)
			if err != nil {
				t.Fatal(err)
			}
			if got := next.Sub(now).Milliseconds(); got != tc.wantMS {
				t.Fatalf("next cadence = %dms, want %dms: %s", got, tc.wantMS, after.NextRunAt)
			}
		})
	}
}
