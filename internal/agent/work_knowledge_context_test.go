package agent

import (
	"testing"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
)

// TestContextSourcesExcludesKnowledgePagesWhenUnbound asserts a session with no
// work desktop keeps the pre-existing attribution list byte-for-byte.
func TestContextSourcesExcludesKnowledgePagesWhenUnbound(t *testing.T) {
	zero := protocol.ContextSource{}
	before := contextSourcesFor("sys", nil, protocol.Message{}, nil, nil, memory.ContextLayers{}, nil, 42, zero)
	after := append(buildContextSources("sys", nil, protocol.Message{}, nil, nil, memory.ContextLayers{}, nil),
		protocol.ContextSource{Name: "tool_schemas", EstimatedTokens: 42})
	if len(before) != len(after) {
		t.Fatalf("unbound session changed source count: %d != %d", len(before), len(after))
	}
	for i := range after {
		if before[i].Name != after[i].Name || before[i].EstimatedTokens != after[i].EstimatedTokens {
			t.Fatalf("source %d differs: %+v != %+v", i, before[i], after[i])
		}
	}
	for _, source := range before {
		if source.Name == "desktop_knowledge_pages" {
			t.Fatalf("unbound session must not claim knowledge pages")
		}
	}
}

// TestContextSourcesAppendsKnowledgePagesAttribution asserts a bound session
// surfaces the injected page IDs without copying page prose.
func TestContextSourcesAppendsKnowledgePagesAttribution(t *testing.T) {
	knowledge := protocol.ContextSource{
		Name:            "desktop_knowledge_pages",
		EstimatedTokens: 120,
		MemoryIDs:       []string{"rep-1"},
	}
	sources := contextSourcesFor("sys", nil, protocol.Message{}, nil, nil, memory.ContextLayers{}, nil, 42, knowledge)
	found := false
	for _, source := range sources {
		if source.Name == "desktop_knowledge_pages" {
			found = true
			if len(source.MemoryIDs) != 1 || source.MemoryIDs[0] != "rep-1" {
				t.Fatalf("attribution lost page ids: %+v", source)
			}
			if source.EstimatedTokens != 120 {
				t.Fatalf("attribution lost token estimate: %+v", source)
			}
		}
	}
	if !found {
		t.Fatalf("expected knowledge page attribution, got %+v", sources)
	}
	// tool_schemas stays last so existing consumers reading the tail keep working.
	if sources[len(sources)-1].Name != "tool_schemas" {
		t.Fatalf("tool_schemas must stay last, got %q", sources[len(sources)-1].Name)
	}
}

// TestWorkKnowledgeSourceHookIsOptional covers register/clear and the nil-safe
// read path used during every context build.
func TestWorkKnowledgeSourceHookIsOptional(t *testing.T) {
	a := newTestAgent(t, 100000)
	if injection := a.workKnowledgeInjection(); injection.Source.Name != "" || injection.Ack != nil {
		t.Fatalf("agent without a hook must report an empty injection: %+v", injection)
	}
	acked := []string(nil)
	a.SetWorkKnowledgeSource(func() WorkKnowledgeInjection {
		return WorkKnowledgeInjection{
			Source: protocol.ContextSource{Name: "desktop_knowledge_pages", MemoryIDs: []string{"rep-9"}},
			Ack:    func(ids []string) { acked = ids },
		}
	})
	injection := a.workKnowledgeInjection()
	if injection.Source.Name != "desktop_knowledge_pages" {
		t.Fatalf("hook not applied: %+v", injection)
	}
	if injection.Ack == nil {
		t.Fatalf("ack callback lost: %+v", injection)
	}
	injection.Ack([]string{"rep-9"})
	if len(acked) != 1 || acked[0] != "rep-9" {
		t.Fatalf("ack did not reach the resolver: %v", acked)
	}
	a.SetWorkKnowledgeSource(nil)
	if injection := a.workKnowledgeInjection(); injection.Source.Name != "" {
		t.Fatalf("cleared hook must report nothing: %+v", injection)
	}
}
