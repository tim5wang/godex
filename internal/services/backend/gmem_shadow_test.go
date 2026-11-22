//go:build gmem_probe

package backend

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func TestDesktopShadowObservesBoundUserTurn(t *testing.T) {
	caller := &stubCaller{}
	for range 8 {
		caller.responses = append(caller.responses, protocol.Response{Content: []protocol.Block{protocol.TextBlock("done")}})
	}
	s := newTestService(newTestConfig(t), caller)
	pilot := createDesktopTest(t, s, "pilot")
	other := createDesktopTest(t, s, "unselected desktop")
	pilotFact := confirmedDesktopFact(t, s, pilot.ID)
	otherFact := confirmedDesktopFact(t, s, other.ID)
	pilotSession := linkDesktopTest(t, s, pilot.ID, "pilot session")
	otherSession := linkDesktopTest(t, s, other.ID, "other session")
	store, err := s.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := store.CreateFact(t.Context(), desktopTestScope(), pilot.ID, workcontext.FactInput{
		Title: "Vision OCR candidate", Content: "Vision OCR candidate lacks a review", Scope: `{"node":"mac-test"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	type sample struct {
		result memorymigration.DesktopShadowComparison
		err    error
	}
	samples := make(chan sample, 4)
	s.desktopRecallShadow = newDesktopRecallShadow(desktopTestScope(), pilot.ID, func(_ time.Duration, result memorymigration.DesktopShadowComparison, err error) {
		samples <- sample{result, err}
	})
	var submitted atomic.Int32
	observe := s.desktopRecallShadow.sample
	s.desktopRecallShadow.sample = func(query string, observed workcontext.RecallObservation, facts []workcontext.Fact, elapsed time.Duration) {
		submitted.Add(1)
		observe(query, observed, facts, elapsed)
	}
	before, err := store.Facts(t.Context(), desktopTestScope(), pilot.ID)
	if err != nil {
		t.Fatal(err)
	}
	request := func(session *sessionState, query, own, outside string) {
		t.Helper()
		caller.mu.Lock()
		start := len(caller.requests)
		caller.mu.Unlock()
		result, err := s.Submit(desktopOwnerContext(), session.id, message.NewTextEnvelope(message.SourceWeb, session.id, "user", query, time.Now()))
		if err != nil || result.Status != "completed" {
			t.Fatal(result, err)
		}
		caller.mu.Lock()
		defer caller.mu.Unlock()
		for _, req := range caller.requests[start:] {
			if strings.Contains(apiMessagesText(req.Messages), query) {
				raw, err := json.Marshal(req)
				if err != nil {
					t.Fatal(err)
				}
				text := string(raw)
				if !strings.Contains(text, workContextFeedbackPrefix) {
					continue
				}
				if !strings.Contains(text, own) || strings.Contains(text, outside) || strings.Contains(text, candidate.ID) {
					t.Fatal("model request did not receive only the existing scoped recall")
				}
				return
			}
		}
		t.Fatal("model did not receive the user turn")
	}
	request(pilotSession, "检查 Vision OCR", pilotFact.ID, otherFact.ID)
	select {
	case got := <-samples:
		if got.err != nil || got.result.Legacy != 1 || got.result.Shadow != 1 || got.result.Shared != 1 || !got.result.SameOrder {
			t.Fatalf("paired recall: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bound turn did not submit a shadow sample")
	}
	request(otherSession, "请检查 Vision OCR 节点", otherFact.ID, pilotFact.ID)
	if submitted.Load() != 1 {
		t.Fatalf("expected only the selected desktop to be sampled, got %d submissions", submitted.Load())
	}
	after, err := store.Facts(t.Context(), desktopTestScope(), pilot.ID)
	if err != nil || len(after) != len(before) {
		t.Fatalf("shadow changed fact count: %v", err)
	}
	for i, fact := range before {
		if after[i] != fact {
			t.Fatal("shadow changed source facts")
		}
	}
}

func TestDesktopShadowConfiguration(t *testing.T) {
	t.Setenv("GODEX_GMEM_SHADOW_DESKTOP", `{"tenant_id":"tenant","owner_id":"alice","desktop_id":"pilot"}`)
	shadow := configuredDesktopRecallShadow()
	if shadow == nil || shadow.scope != desktopTestScope() || shadow.desktop != "pilot" {
		t.Fatal("explicit desktop pilot did not load")
	}
	for _, bad := range []string{"", `{"owner_id":"alice"}`, `{"tenant":"wrong key","owner_id":"alice","desktop_id":"pilot"}`, `{"owner_id":"alice","desktop_id":"pilot"} {}`} {
		t.Setenv("GODEX_GMEM_SHADOW_DESKTOP", bad)
		if configuredDesktopRecallShadow() != nil {
			t.Fatalf("accepted invalid pilot configuration %q", bad)
		}
	}
}
