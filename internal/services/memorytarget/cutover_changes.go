package memorytarget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverJournal = "godex-g04-journal"

type Change struct {
	ID        uuid.UUID        `json:"request_id"`
	IfVersion int              `json:"if_version"`
	After     workcontext.Fact `json:"after"`
}

type Receipt struct {
	InputHash    string           `json:"input_hash"`
	BatchID      string           `json:"batch_id,omitempty"`
	EffectiveAt  string           `json:"effective_at,omitempty"`
	IfVersion    int              `json:"if_version"`
	Fact         workcontext.Fact `json:"fact"`
	Projection   int              `json:"gmem_version,omitempty"`
	ProjectionAt int64            `json:"gmem_created_at,omitempty"`
	Invalid      int64            `json:"gmem_invalid,omitempty"`
	MemoryID     string           `json:"gmem_id,omitempty"`
}

type Target struct {
	MemoryID string
	Body     string
	Episode  string
	Version  int
	Created  int64
	Invalid  int64
}

func (t Authority) useTarget(ctx context.Context, c workcontext.FactCutover, use func(store.Ports) error) error {
	db, err := sqlite.Open(ctx, sqlite.Config{Path: t.DatabasePath(c.MappingHash)})
	if err != nil {
		return err
	}
	return errors.Join(use(db.Ports()), db.Close())
}

func (t Authority) change(ctx context.Context, ports store.Ports, c workcontext.FactCutover, baseline []workcontext.Fact, input Change) (Receipt, error) {
	var receipt Receipt
	data, err := json.Marshal(input)
	if err != nil {
		return receipt, err
	}
	inputHash := digest(data)
	id := "godex-g04-change:" + input.ID.String()
	err = ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
		ok, err := t.ReadEpisode(ctx, tx, id, &receipt)
		if err != nil {
			return err
		}
		if ok {
			if receipt.InputHash != inputHash {
				return workcontext.ErrConflict
			}
			return nil
		}
		journal, facts, targets, err := t.ReplayJournal(ctx, tx, c, baseline)
		if err != nil {
			return err
		}
		before := facts[input.After.ID]
		if before.ID == "" && input.After.Status != "candidate" {
			return fmt.Errorf("%w: new CLI facts start as candidates", workcontext.ErrInvalid)
		}
		if input.After.SupersedesID != before.SupersedesID ||
			(input.After.Status == "confirmed" && input.After.SupersedesID != "") {
			return fmt.Errorf("%w: use the desktop fact editor to coordinate a replacement", workcontext.ErrConflict)
		}
		at := time.Now().UTC()
		receipt, err = t.ApplyFactChange(ctx, ports, tx, targets, before, input, inputHash, "", at)
		if err != nil {
			return err
		}
		return t.WriteEpisode(ctx, tx, cutoverJournal, append(journal, id), at)
	})
	return receipt, err
}

func (t Authority) ApplyFactChange(ctx context.Context, ports store.Ports, tx store.Store, targets map[string]Target, before workcontext.Fact, input Change, inputHash, batchID string, at time.Time) (Receipt, error) {
	id := "godex-g04-change:" + input.ID.String()
	if input.IfVersion != before.Version {
		return Receipt{}, workcontext.ErrConflict
	}
	after, err := t.NextFact(input.After, before, batchID, at)
	if err != nil {
		return Receipt{}, err
	}
	if (strings.HasPrefix(batchID, "dream:") || strings.HasPrefix(batchID, "issue:")) && after.Status == "confirmed" {
		after.VerifiedAt = before.VerifiedAt
		if err := workcontext.ValidateCutoverFact(after); err != nil {
			return Receipt{}, err
		}
	}
	receipt := Receipt{InputHash: inputHash, BatchID: batchID, EffectiveAt: at.Format(time.RFC3339Nano), IfVersion: input.IfVersion, Fact: after}
	current := targets[after.ID]
	projection := t.projectionID(after.ID, current)
	// Candidates and withdrawn records remain in the journal. A previously
	// indexed memory receives an invalidated version to end its recall window.
	active := after.Current(at)
	if active || current.Version > 0 {
		if until, _ := time.Parse(time.RFC3339Nano, after.ValidUntil); !until.IsZero() {
			receipt.Invalid = expirySecond(until)
		}
		if !active && (receipt.Invalid == 0 || receipt.Invalid > at.Unix()) {
			receipt.Invalid = at.Unix()
		}
		projection, err = t.PlanProjection(ctx, tx, &receipt, current, projection, active, at.Unix())
		if err != nil {
			return Receipt{}, err
		}
		if projection != memoryID(t.Key(), after.ID) {
			receipt.MemoryID = projection
		}
	}
	if err := t.WriteEpisode(ctx, tx, id, receipt, at); err != nil {
		return Receipt{}, err
	}
	if receipt.Projection != 0 {
		result, err := recall.NewWriter(ports).PutMemory(ctx, store.Memory{
			ID: projection, Scope: store.ScopeProject, Kind: store.KindSemantic, Content: after.Content,
			TValid: at.Unix(), TCreated: max(at.Unix(), receipt.ProjectionAt), TInvalid: receipt.Invalid, SourceEpisode: id,
		})
		if err != nil {
			return Receipt{}, err
		}
		m, err := tx.GetMemory(ctx, projection)
		if err != nil || result.Version != receipt.Projection || m.TInvalid != receipt.Invalid {
			return Receipt{}, errors.New("gmem cannot express this lifecycle transition")
		}
	}
	return receipt, nil
}

func (t Authority) PlanProjection(ctx context.Context, tx store.Store, receipt *Receipt,
	current Target, memoryID string, active bool, at int64) (string, error) {
	receipt.Projection = current.Version + 1
	if current.Created != 0 {
		receipt.ProjectionAt = max(at, current.Created+1)
	}
	// gmem carries an invalidation to the next version when no expiry is
	// supplied. An explicit reactivation starts a new lineage once the old
	// versions are out of the system-time window.
	if receipt.BatchID == "" || !active || current.Invalid == 0 || current.Invalid > at {
		return memoryID, nil
	}
	query := store.MemoryQuery{IncludeInvalid: true, IncludeExpired: true}
	var rows []store.Memory
	var err error
	if lookup, ok := tx.(store.MemoryLookup); ok {
		rows, err = lookup.ListMemoriesByID(ctx, query, []string{memoryID})
	} else {
		rows, err = tx.ListMemories(ctx, query)
	}
	if err != nil {
		return "", err
	}
	receipt.Projection, receipt.ProjectionAt = 1, at
	for _, m := range rows {
		if m.ID == memoryID {
			receipt.ProjectionAt = max(receipt.ProjectionAt, m.TExpired)
		}
	}
	return t.reactivatedProjectionID(receipt.Fact), nil
}

func (t Authority) projectionID(factID string, current Target) string {
	if current.MemoryID != "" {
		return current.MemoryID
	}
	return memoryID(t.Key(), factID)
}

func (t Authority) reactivatedProjectionID(f workcontext.Fact) string {
	return memoryID(t.Key()+":reactivation", fmt.Sprintf("%s:%d", f.ID, f.Version))
}

func (t Authority) ProjectionFromReceipt(id string, entry Receipt) Target {
	projection := entry.MemoryID
	if projection == "" {
		projection = memoryID(t.Key(), entry.Fact.ID)
	}
	return Target{MemoryID: projection, Body: entry.Fact.Content, Episode: id,
		Version: entry.Projection, Created: entry.ProjectionAt, Invalid: entry.Invalid}
}

func (t Authority) NextFact(after, before workcontext.Fact, batchID string, at time.Time) (workcontext.Fact, error) {
	if after.ContextID != "" && after.ContextID != t.desktop {
		return workcontext.Fact{}, workcontext.ErrInvalid
	}
	verifiedReplacement := after.Status == "confirmed" && after.SupersedesID != "" && after.Provenance == "system_query" &&
		strings.HasPrefix(after.Source, "verification://")
	verifiedCapture := strings.HasPrefix(batchID, "capture:") && after.Status == "confirmed" &&
		(after.Kind == "preference" || after.Kind == "decision") && after.Provenance == "human_report" &&
		after.Source == "extraction://"+strings.TrimPrefix(batchID, "capture:")
	if before.ID == "" && after.Status != "candidate" && after.Status != "observed" && !verifiedReplacement && !verifiedCapture {
		return workcontext.Fact{}, fmt.Errorf("%w: a new fact requires review", workcontext.ErrInvalid)
	}
	if (before.ID != "" && after.SupersedesID != before.SupersedesID) || after.MemoryCandidateID != before.MemoryCandidateID {
		return workcontext.Fact{}, errors.New("cross-record associations require coordinated projection")
	}
	after.ContextID = t.desktop
	after.Version = before.Version + 1
	after.CreatedAt = before.CreatedAt
	if after.CreatedAt == "" {
		after.CreatedAt = at.Format(time.RFC3339Nano)
	}
	if after.Status == "confirmed" {
		if before.Status != "confirmed" || after.VerifiedAt != before.VerifiedAt {
			after.VerifiedAt = at.Format(time.RFC3339Nano)
		}
	} else if after.Content == before.Content {
		after.VerifiedAt = before.VerifiedAt
	} else {
		after.VerifiedAt = ""
	}
	return after, workcontext.ValidateCutoverFact(after)
}

type CoordinationIssue struct {
	MemoryID string `json:"gmem_id"`
	Reason   string `json:"reason"`
}

func (e *CoordinationIssue) Error() string {
	return "cutover requires manual reconciliation: " + e.Reason
}

func (t Authority) ReplayJournal(ctx context.Context, tx store.Store, c workcontext.FactCutover, baseline []workcontext.Fact) ([]string, map[string]workcontext.Fact, map[string]Target, error) {
	var journal []string
	if _, err := t.ReadEpisode(ctx, tx, cutoverJournal, &journal); err != nil {
		return nil, nil, nil, err
	}
	key := t.Key()
	facts := make(map[string]workcontext.Fact, len(baseline))
	targets := make(map[string]Target, len(baseline))
	heads := make(map[string]int, len(baseline))
	history := make(map[store.DocumentKey]Target)
	for _, f := range baseline {
		facts[f.ID] = f
		if f.Current(c.FrozenAt) {
			until, _ := time.Parse(time.RFC3339Nano, f.ValidUntil)
			id := memoryID(key, f.ID)
			targets[f.ID] = Target{MemoryID: id, Body: f.Content, Version: 1, Invalid: expirySecond(until)}
			heads[id] = 1
			history[store.DocumentKey{ID: id, Version: 1}] = targets[f.ID]
		}
	}
	for _, id := range journal {
		var entry Receipt
		ok, err := t.ReadEpisode(ctx, tx, id, &entry)
		if err != nil {
			return nil, nil, nil, err
		}
		f := entry.Fact
		if !ok || f.ContextID != t.desktop || facts[f.ID].Version != entry.IfVersion || f.Version != entry.IfVersion+1 {
			return nil, nil, nil, &CoordinationIssue{Reason: "incomplete or inconsistent journal"}
		}
		facts[f.ID] = f
		if entry.Projection != 0 {
			next := t.ProjectionFromReceipt(id, entry)
			current := targets[f.ID]
			if next.MemoryID != t.projectionID(f.ID, current) &&
				!t.ValidReactivation(entry, current, next) {
				return nil, nil, nil, &CoordinationIssue{MemoryID: next.MemoryID, Reason: "invalid gmem reactivation receipt"}
			}
			if next.Version != heads[next.MemoryID]+1 {
				return nil, nil, nil, &CoordinationIssue{MemoryID: next.MemoryID, Reason: "journal gmem version is not consecutive"}
			}
			targets[f.ID] = next
			heads[next.MemoryID] = next.Version
			history[store.DocumentKey{ID: next.MemoryID, Version: next.Version}] = next
		}
	}
	memories, err := tx.ListMemories(ctx, store.MemoryQuery{IncludeInvalid: true, IncludeExpired: true})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, m := range memories {
		expected := history[store.DocumentKey{ID: m.ID, Version: m.Version}]
		if m.Scope != store.ScopeProject || m.Kind != store.KindSemantic || expected.Version == 0 ||
			m.Content != expected.Body || m.TInvalid != expected.Invalid ||
			(expected.Created != 0 && m.TCreated != expected.Created) ||
			(m.TExpired == 0) != (m.Version == heads[m.ID]) ||
			(expected.Episode != "" && m.SourceEpisode != expected.Episode) {
			return nil, nil, nil, &CoordinationIssue{MemoryID: m.ID, Reason: "gmem version or content has no matching fact receipt"}
		}
	}
	if len(memories) != len(history) {
		return nil, nil, nil, &CoordinationIssue{Reason: "gmem rows and projected facts differ in count"}
	}
	links, err := t.ReadCandidateLinks(ctx, tx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, link := range links {
		f, ok := facts[link.FactID]
		if !ok || link.FactVersion < 1 || link.FactVersion > f.Version || link.Fingerprint == "" {
			return nil, nil, nil, &CoordinationIssue{Reason: "invalid personal candidate reference"}
		}
		f.MemoryCandidateID = link.Fingerprint
		facts[f.ID] = f
	}
	return journal, facts, targets, nil
}

func (t Authority) ReadEpisode(ctx context.Context, tx store.Store, id string, value any) (bool, error) {
	episode, err := tx.GetEpisode(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if episode.Namespace != "godex:"+t.Key() || episode.Scope != store.ScopeProject || episode.ContentHash != digest([]byte(episode.Content)) {
		return false, &CoordinationIssue{Reason: "journal evidence failed scope or content verification"}
	}
	if err := json.Unmarshal([]byte(episode.Content), value); err != nil {
		return false, &CoordinationIssue{Reason: "journal evidence could not be decoded"}
	}
	return true, nil
}

// ValidReactivation checks that a new gmem lineage starts only after the
// previous memory version has expired and the effective batch is recorded.
func (t Authority) ValidReactivation(entry Receipt, current, next Target) bool {
	at, err := time.Parse(time.RFC3339Nano, entry.EffectiveAt)
	return err == nil && entry.BatchID != "" && entry.Fact.Current(at) && current.Invalid > 0 &&
		current.Invalid <= at.Unix() && next.Version == 1 &&
		next.MemoryID == t.reactivatedProjectionID(entry.Fact)
}

func (t Authority) WriteEpisode(ctx context.Context, tx store.Store, id string, value any, at time.Time) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode cutover journal: %w", err)
	}
	return tx.PutEpisode(ctx, store.Episode{
		ID: id, Namespace: "godex:" + t.Key(), Scope: store.ScopeProject, Role: "migration",
		Content: string(data), ContentHash: digest(data), At: at.Unix(),
	})
}
