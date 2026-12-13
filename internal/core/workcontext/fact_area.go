package workcontext

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Usable reports whether a fact may be handed to an agent automatically.
//
// It used to be Current alone: only a fact a human had confirmed. In practice nobody confirms
// facts one by one, so what the desktop learned on its own never came back to the agent and
// the ledger filled with knowledge nothing could use. Review is now the exception instead of
// the gate: an observation is used, labelled as unverified, until someone rejects it.
// Candidates stay out: they are proposals to replace another fact, which exist to be reviewed.
func (f Fact) Usable(now time.Time) bool {
	if f.Status != "confirmed" && f.Status != "observed" {
		return false
	}
	if f.ValidUntil == "" {
		return true
	}
	until, err := time.Parse(time.RFC3339, f.ValidUntil)
	return err == nil && now.Before(until)
}

// scopeArea reads the "area" dimension of a fact scope: the blueprint node the fact is about.
func scopeArea(scope string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(scope), &obj) != nil {
		return ""
	}
	area, _ := obj["area"].(string)
	return strings.TrimSpace(area)
}

// ScopeForArea builds the scope of a fact written from inside a desktop. An area is a
// dimension of the existing scope object rather than a new column: scope already means
// "where this applies", and every reader and store of facts carries it through unchanged.
func ScopeForArea(contextID, area string) string {
	obj := map[string]string{"work_context": contextID}
	if area = strings.TrimSpace(area); area != "" {
		obj["area"] = area
	}
	raw, _ := json.Marshal(obj)
	return string(raw)
}

// AreaOf files a fact under a blueprint node.
//
// An explicit area wins. Otherwise the fact is placed by what it talks about: the longest
// claimed path it mentions, else a node it names. That is what lets facts written before
// areas existed, and facts captured automatically, be filtered by area without rewriting them.
func (arch Architecture) AreaOf(f Fact) string {
	if len(arch.Nodes) == 0 {
		return ""
	}
	if explicit := scopeArea(f.Scope); explicit != "" {
		if _, ok := findArchitectureNode(arch.Nodes, explicit); ok {
			return explicit
		}
	}
	text := strings.ToLower(f.Title + "\n" + f.Content + "\n" + f.Subject + "\n" + f.SourceExcerpt)
	best, bestLen := "", 0
	for _, node := range arch.Nodes {
		for _, claim := range node.Paths {
			prefix := strings.ToLower(strings.Trim(claim, "/"))
			if len(prefix) > bestLen && len(prefix) >= 3 && strings.Contains(text, prefix) {
				best, bestLen = node.ID, len(prefix)
			}
		}
	}
	if best != "" {
		return best
	}
	for _, node := range arch.Nodes {
		name := strings.ToLower(strings.TrimSpace(node.Name))
		// Two runes is the shortest name that is a word rather than a coincidence.
		if n := len([]rune(name)); n >= 2 && n > bestLen && strings.Contains(text, name) {
			best, bestLen = node.ID, n
		}
	}
	return best
}

// AnnotateAreas sets the derived Area of each fact for a reader. Area is never stored: it is
// recomputed from the scope and the blueprint, so redrawing the blueprint refiles the facts.
func (s *Store) AnnotateAreas(ctx context.Context, scope Scope, contextID string, facts []Fact) []Fact {
	tenant, owner := scopeArgs(scope)
	arch, err := readArchitecture(ctx, s.db, tenant, owner, contextID)
	if err != nil || len(arch.Nodes) == 0 {
		return facts
	}
	out := make([]Fact, len(facts))
	for i, f := range facts {
		if f.ContextID == contextID {
			f.Area = arch.AreaOf(f)
		}
		out[i] = f
	}
	return out
}

// FilterArea keeps the facts filed under one blueprint node or any node inside it.
func (s *Store) FilterArea(ctx context.Context, scope Scope, contextID, area string, facts []Fact) []Fact {
	area = strings.TrimSpace(area)
	if area == "" {
		return facts
	}
	tenant, owner := scopeArgs(scope)
	arch, err := readArchitecture(ctx, s.db, tenant, owner, contextID)
	if err != nil {
		return facts
	}
	within := map[string]bool{area: true}
	for grew := true; grew; {
		grew = false
		for _, node := range arch.Nodes {
			if within[node.ParentID] && !within[node.ID] {
				within[node.ID], grew = true, true
			}
		}
	}
	out := facts[:0:0]
	for _, f := range facts {
		if within[arch.AreaOf(f)] {
			f.Area = arch.AreaOf(f)
			out = append(out, f)
		}
	}
	return out
}
