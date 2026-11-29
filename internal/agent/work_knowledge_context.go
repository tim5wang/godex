package agent

import (
	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// WorkKnowledgeInjection is one resolved derived-knowledge page selection for a
// turn.
//
// Source describes exactly what was rendered, so capture-only diagnostics can
// never claim pages that never reached the request. Ack is called only after a
// successful model request, and receives the page IDs that actually arrived; it
// is what lets usage, rather than a trust state, earn pages extra prompt space.
type WorkKnowledgeInjection struct {
	Source protocol.ContextSource
	Ack    func(confirmedIDs []string)
}

// SetWorkKnowledgeSource registers the optional per-turn resolver for derived
// desktop knowledge pages. Passing nil removes it; sessions without a work
// desktop never register one, and their ContextSources stay byte-identical.
func (a *Agent) SetWorkKnowledgeSource(source func() WorkKnowledgeInjection) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.workKnowledgeSource = source
	a.mu.Unlock()
}

// workKnowledgeInjection resolves the registered injection outside the lock so a
// slow lookup cannot block other agent state writes. Callers must resolve once
// per turn and reuse the result, otherwise Source and Ack could describe
// different selections.
func (a *Agent) workKnowledgeInjection() WorkKnowledgeInjection {
	if a == nil {
		return WorkKnowledgeInjection{}
	}
	a.mu.Lock()
	source := a.workKnowledgeSource
	a.mu.Unlock()
	if source == nil {
		return WorkKnowledgeInjection{}
	}
	return source()
}
