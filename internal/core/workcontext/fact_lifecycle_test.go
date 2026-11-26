package workcontext

import (
	"errors"
	"testing"
)

func TestFactLifecycleClassifiesPersistedPhases(t *testing.T) {
	tests := []struct {
		name                 string
		state                factLifecycle
		legacy, frozen, gmem bool
		writable             bool
	}{
		{name: "legacy", writable: true, legacy: true},
		{name: "frozen", state: factLifecycle{Operation: "op", Phase: FactCutoverFrozen}, frozen: true},
		{name: "gmem", state: factLifecycle{Operation: "op", Phase: FactCutoverGmem}, gmem: true, writable: true},
		{name: "unknown", state: factLifecycle{Operation: "op", Phase: "unknown"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.state.Legacy(); got != test.legacy {
				t.Fatalf("legacy = %v, want %v", got, test.legacy)
			}
			if got := test.state.Frozen(); got != test.frozen {
				t.Fatalf("frozen = %v, want %v", got, test.frozen)
			}
			if got := test.state.Gmem(); got != test.gmem {
				t.Fatalf("gmem = %v, want %v", got, test.gmem)
			}
			err := test.state.writable()
			if (err == nil) != test.writable {
				t.Fatalf("writable error = %v, want writable=%v", err, test.writable)
			}
			if err != nil && !errors.Is(err, ErrConflict) {
				t.Fatalf("lifecycle error should be ErrConflict: %v", err)
			}
		})
	}
}
