package channels

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIMReplySectionsKeepFullMixedTextAndDoNotRepeatHeader(t *testing.T) {
	body := strings.Repeat("架构 GoDex🚀。", 53)
	plan := ReplyPlan{Status: "completed", Text: body, Artifacts: []ReplyArtifact{{Name: "report"}}}
	var attempts []ReplyPlan
	send := imReplySender(func(_ context.Context, part ReplyPlan) error {
		attempts = append(attempts, part)
		if len(attempts) == 2 {
			return errors.New("retry continuation")
		}
		return nil
	})
	if err := send(t.Context(), plan); err == nil {
		t.Fatal("continuation failure was lost")
	}
	if err := send(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	head, tail, retry := attempts[0], attempts[1], attempts[2]
	if len(attempts) != 3 || utf8.RuneCountInString(head.Text) > 300 || head.Text+tail.Text != body ||
		tail.Text != retry.Text || len(head.Artifacts) != 1 || len(tail.Artifacts) != 0 {
		t.Fatalf("unexpected IM sends: %+v", attempts)
	}
	for _, status := range []string{"error", "pending_approval"} {
		got := 0
		send := imReplySender(func(_ context.Context, p ReplyPlan) error {
			got++
			if p.Text != body || len(p.Approvals) != 1 {
				t.Fatalf("status feedback was split: %+v", p)
			}
			return nil
		})
		if err := send(t.Context(), ReplyPlan{Status: status, Text: body, Approvals: []ReplyApproval{{RequestID: "approval"}}}); err != nil || got != 1 {
			t.Fatalf("status %s sends = %d, %v", status, got, err)
		}
	}
}
