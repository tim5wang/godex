package workcontext

import (
	"testing"
	"time"
)

// The defect these cases pin: `draftStatus` returned "stale" for BOTH a version
// conflict and an expired review window, and the only user-facing wording said
// "this draft was drawn on an older blueprint". A draft whose blueprint had never
// moved (revision stayed 0) was therefore reported as a version conflict, which sent
// the operator looking for a concurrent edit that did not exist.
func TestDraftStatusSeparatesExpiryFromVersionConflict(t *testing.T) {
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour).Format(time.RFC3339Nano)
	past := now.Add(-time.Minute).Format(time.RFC3339Nano)

	cases := []struct {
		name    string
		status  string
		base    int
		current int
		expires string
		want    string
	}{
		{
			name:   "publishable while the revision matches and the window is open",
			status: draftStatusDraft, base: 0, current: 0, expires: future, want: draftStatusDraft,
		},
		{
			// THE reported case: revision never moved, only the TTL ran out.
			name:   "an elapsed window on an unchanged blueprint is expired, not stale",
			status: draftStatusDraft, base: 0, current: 0, expires: past, want: draftStatusExpired,
		},
		{
			// The mirror case: version moved on while the window is still open.
			name:   "a moved revision is stale even inside the window",
			status: draftStatusDraft, base: 1, current: 3, expires: future, want: draftStatusStale,
		},
		{
			// Both broken at once: the conflict is the more specific fact, because it
			// is the one that cannot be fixed by asking again.
			name:   "version conflict wins when both conditions hold",
			status: draftStatusDraft, base: 1, current: 3, expires: past, want: draftStatusStale,
		},
		{
			name:   "an unparseable deadline is an expiry, never a silent 'publishable'",
			status: draftStatusDraft, base: 0, current: 0, expires: "not-a-timestamp", want: draftStatusExpired,
		},
		{
			// Published drafts keep their own state: neither new state may overwrite it.
			name:   "a committed draft is not re-labelled",
			status: "committed", base: 0, current: 5, expires: past, want: "committed",
		},
		{
			name:   "a withdrawn draft is not re-labelled",
			status: "withdrawn", base: 0, current: 5, expires: past, want: "withdrawn",
		},
	}
	for _, tc := range cases {
		if got := draftStatus(tc.status, tc.base, tc.current, tc.expires, now); got != tc.want {
			t.Errorf("%s: draftStatus = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A draft must become expired exactly when the clock reaches the deadline — not a
// minute before (which would silently refuse a valid publish) and not after.
func TestDraftStatusExpiresAtTheDeadline(t *testing.T) {
	deadline := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	stamp := deadline.Format(time.RFC3339Nano)
	if got := draftStatus(draftStatusDraft, 0, 0, stamp, deadline.Add(-time.Second)); got != draftStatusDraft {
		t.Fatalf("one second before the deadline = %q, want draft", got)
	}
	if got := draftStatus(draftStatusDraft, 0, 0, stamp, deadline); got != draftStatusExpired {
		t.Fatalf("at the deadline = %q, want expired", got)
	}
}

// The TTL is a window, not the correctness guard: applyArchitectureChange re-checks the
// revision, so a longer TTL cannot let a draft overwrite newer work. This asserts the
// decision recorded in architecture_operations.go stays in force — a future change that
// shortens it back to 30 minutes re-opens the reported bug.
func TestArchitecturePreviewTTLLastsAWorkingDay(t *testing.T) {
	if architecturePreviewTTL < 4*time.Hour {
		t.Fatalf("architecturePreviewTTL = %v: too short to survive a coffee break and a meeting", architecturePreviewTTL)
	}
	if architecturePreviewTTL > 24*time.Hour {
		t.Fatalf("architecturePreviewTTL = %v: a day or more leaves stale proposals listed as pending", architecturePreviewTTL)
	}
}
