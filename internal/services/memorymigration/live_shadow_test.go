//go:build gmem_probe

package memorymigration

import (
	"errors"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestDesktopShadowUsesCaptureTimeAndBudget(t *testing.T) {
	at := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	fact := workcontext.Fact{
		ID: "fact", ContextID: "pilot", Version: 2, Status: "confirmed",
		Title: "OCR", Content: "Vision OCR works with the reviewed configuration",
		ValidUntil: at.Add(time.Second).Format(time.RFC3339),
	}
	obs := workcontext.RecallObservation{At: at, Facts: []workcontext.Fact{fact}}
	got, err := CompareDesktopRecall(t.Context(), "Vision OCR", obs, []workcontext.Fact{fact})
	if err != nil || got.Shared != 1 || !got.SameOrder {
		t.Fatalf("valid at capture: %+v, %v", got, err)
	}
	obs.At = at.Add(time.Second)
	got, err = CompareDesktopRecall(t.Context(), "Vision OCR", obs, nil)
	if err != nil || got.Shadow != 0 || !got.SameOrder {
		t.Fatalf("expired at capture: %+v, %v", got, err)
	}
	obs.Facts = make([]workcontext.Fact, 101)
	if _, err := CompareDesktopRecall(t.Context(), "Vision OCR", obs, nil); !errors.Is(err, ErrShadowBudget) {
		t.Fatalf("over-budget snapshot: %v", err)
	}
}
