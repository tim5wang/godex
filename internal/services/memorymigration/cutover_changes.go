package memorymigration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

const cutoverJournal = "godex-g04-journal"

type factChange struct {
	ID        uuid.UUID        `json:"request_id"`
	IfVersion int              `json:"if_version"`
	After     workcontext.Fact `json:"after"`
}

type factChangeReceipt struct {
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

type targetFact struct {
	memoryID, body, episode string
	version                 int
	created                 int64
	invalid                 int64
}

func (t cutoverTrial) runChange(ctx context.Context, path string, out io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var input factChange
	dec := json.NewDecoder(io.LimitReader(f, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF || input.ID == uuid.Nil || input.IfVersion < 0 {
		return errors.New("change requires one JSON record with a nonzero request_id and valid if_version")
	}
	var receipt factChangeReceipt
	err = t.store.UseFactCutover(ctx, t.scope, t.desktop, t.operation, func(c workcontext.FactCutover, baseline []workcontext.Fact) error {
		return t.useTarget(ctx, c, func(ports store.Ports) error {
			var err error
			receipt, err = t.change(ctx, ports, c, baseline, input)
			return err
		})
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(receipt)
}

func (t cutoverTrial) useTarget(ctx context.Context, c workcontext.FactCutover, use func(store.Ports) error) error {
	path, err := t.target(ctx, c.MappingHash)
	if err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, sqlite.Config{Path: (&url.URL{Path: path}).EscapedPath()})
	if err != nil {
		return err
	}
	return errors.Join(use(db.Ports()), db.Close())
}

func (t cutoverTrial) change(ctx context.Context, ports store.Ports, c workcontext.FactCutover, baseline []workcontext.Fact, input factChange) (factChangeReceipt, error) {
	var receipt factChangeReceipt
	data, err := json.Marshal(input)
	if err != nil {
		return receipt, err
	}
	inputHash := hash(data)
	id := "godex-g04-change:" + input.ID.String()
	err = ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
		ok, err := t.readJournalEpisode(ctx, tx, id, &receipt)
		if err != nil {
			return err
		}
		if ok {
			if receipt.InputHash != inputHash {
				return workcontext.ErrConflict
			}
			return nil
		}
		journal, facts, targets, err := t.replayJournal(ctx, tx, c, baseline)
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
		receipt, err = t.applyFactChange(ctx, ports, tx, targets, before, input, inputHash, "", at)
		if err != nil {
			return err
		}
		return t.writeJournalEpisode(ctx, tx, cutoverJournal, append(journal, id), at)
	})
	return receipt, err
}

func (t cutoverTrial) applyFactChange(ctx context.Context, ports store.Ports, tx store.Store, targets map[string]targetFact, before workcontext.Fact, input factChange, inputHash, batchID string, at time.Time) (factChangeReceipt, error) {
	id := "godex-g04-change:" + input.ID.String()
	if input.IfVersion != before.Version {
		return factChangeReceipt{}, workcontext.ErrConflict
	}
	after, err := t.nextFact(input.After, before, batchID, at)
	if err != nil {
		return factChangeReceipt{}, err
	}
	if (strings.HasPrefix(batchID, "dream:") || strings.HasPrefix(batchID, "issue:")) && after.Status == "confirmed" {
		after.VerifiedAt = before.VerifiedAt
		if err := workcontext.ValidateCutoverFact(after); err != nil {
			return factChangeReceipt{}, err
		}
	}
	receipt := factChangeReceipt{InputHash: inputHash, BatchID: batchID, EffectiveAt: at.Format(time.RFC3339Nano), IfVersion: input.IfVersion, Fact: after}
	current := targets[after.ID]
	memoryID := t.projectionID(after.ID, current)
	// Candidates and withdrawn records remain in the journal. A previously
	// indexed memory receives an invalidated version to end its recall window.
	active := after.Current(at)
	if active || current.version > 0 {
		if until, _ := time.Parse(time.RFC3339Nano, after.ValidUntil); !until.IsZero() {
			receipt.Invalid = expirySecond(until)
		}
		if !active && (receipt.Invalid == 0 || receipt.Invalid > at.Unix()) {
			receipt.Invalid = at.Unix()
		}
		memoryID, err = t.planProjection(ctx, tx, &receipt, current, memoryID, active, at.Unix())
		if err != nil {
			return factChangeReceipt{}, err
		}
		if memoryID != MemoryID(t.key(), after.ID) {
			receipt.MemoryID = memoryID
		}
	}
	if err := t.writeJournalEpisode(ctx, tx, id, receipt, at); err != nil {
		return factChangeReceipt{}, err
	}
	if receipt.Projection != 0 {
		result, err := recall.NewWriter(ports).PutMemory(ctx, store.Memory{
			ID: memoryID, Scope: store.ScopeProject, Kind: store.KindSemantic, Content: after.Content,
			TValid: at.Unix(), TCreated: max(at.Unix(), receipt.ProjectionAt), TInvalid: receipt.Invalid, SourceEpisode: id,
		})
		if err != nil {
			return factChangeReceipt{}, err
		}
		m, err := tx.GetMemory(ctx, memoryID)
		if err != nil || result.Version != receipt.Projection || m.TInvalid != receipt.Invalid {
			return factChangeReceipt{}, errors.New("gmem cannot express this lifecycle transition")
		}
	}
	return receipt, nil
}

func (t cutoverTrial) planProjection(ctx context.Context, tx store.Store, receipt *factChangeReceipt,
	current targetFact, memoryID string, active bool, at int64) (string, error) {
	receipt.Projection = current.version + 1
	if current.created != 0 {
		receipt.ProjectionAt = max(at, current.created+1)
	}
	// gmem carries an invalidation to the next version when no expiry is
	// supplied. An explicit reactivation starts a new lineage once the old
	// versions are out of the system-time window.
	if receipt.BatchID == "" || !active || current.invalid == 0 || current.invalid > at {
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

func (t cutoverTrial) projectionID(factID string, current targetFact) string {
	if current.memoryID != "" {
		return current.memoryID
	}
	return MemoryID(t.key(), factID)
}

func (t cutoverTrial) reactivatedProjectionID(f workcontext.Fact) string {
	return MemoryID(t.key()+":reactivation", fmt.Sprintf("%s:%d", f.ID, f.Version))
}

func (t cutoverTrial) projectionFromReceipt(id string, entry factChangeReceipt) targetFact {
	memoryID := entry.MemoryID
	if memoryID == "" {
		memoryID = MemoryID(t.key(), entry.Fact.ID)
	}
	return targetFact{memoryID: memoryID, body: entry.Fact.Content, episode: id,
		version: entry.Projection, created: entry.ProjectionAt, invalid: entry.Invalid}
}

func (t cutoverTrial) nextFact(after, before workcontext.Fact, batchID string, at time.Time) (workcontext.Fact, error) {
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

func (t cutoverTrial) rollback(ctx context.Context) (workcontext.FactCutover, error) {
	return t.store.RollbackFactCutover(ctx, t.scope, t.desktop, t.operation,
		func(c workcontext.FactCutover, baseline []workcontext.Fact) (workcontext.FactRollback, error) {
			var projected workcontext.FactRollback
			err := t.useTarget(ctx, c, func(ports store.Ports) error {
				return ports.Store.Tx(ctx, func(ctx context.Context, tx store.Store) error {
					journal, facts, _, err := t.replayJournal(ctx, tx, c, baseline)
					if err != nil {
						return err
					}
					for _, f := range baseline {
						if facts[f.ID].Version == f.Version {
							delete(facts, f.ID)
						}
					}
					for _, f := range facts {
						projected.Facts = append(projected.Facts, f)
					}
					slices.SortFunc(projected.Facts, func(a, b workcontext.Fact) int { return strings.Compare(a.ID, b.ID) })
					state, err := t.readCaptureState(ctx, tx)
					projected.ObservationKeys, projected.Extractions = state.Keys, state.Extractions
					if err != nil {
						return err
					}
					projected.Verifications, err = t.readVerifications(ctx, tx)
					if err != nil {
						return err
					}
					projected.Dreams, err = t.readDreamReceipts(ctx, tx)
					if err != nil {
						return err
					}
					projected.DreamChanges, err = t.pendingDreamChanges(ctx, tx, journal, c.DreamOffset)
					if err != nil {
						return err
					}
					projected.CandidateLinks, err = t.readCandidateLinks(ctx, tx)
					return err
				})
			})
			var issue *coordinationIssue
			if errors.As(err, &issue) {
				data, encodeErr := encodeCutoverJSON(issue)
				if encodeErr != nil {
					return workcontext.FactRollback{}, errors.Join(err, encodeErr)
				}
				return workcontext.FactRollback{}, errors.Join(err, publishCutoverJSON(t.directory, "coordination-"+hash(data)+".json", issue))
			}
			return projected, err
		})
}

type coordinationIssue struct {
	MemoryID string `json:"gmem_id"`
	Reason   string `json:"reason"`
}

func (e *coordinationIssue) Error() string {
	return "cutover requires manual reconciliation: " + e.Reason
}

func (t cutoverTrial) replayJournal(ctx context.Context, tx store.Store, c workcontext.FactCutover, baseline []workcontext.Fact) ([]string, map[string]workcontext.Fact, map[string]targetFact, error) {
	var journal []string
	if _, err := t.readJournalEpisode(ctx, tx, cutoverJournal, &journal); err != nil {
		return nil, nil, nil, err
	}
	key := t.key()
	facts := make(map[string]workcontext.Fact, len(baseline))
	targets := make(map[string]targetFact, len(baseline))
	heads := make(map[string]int, len(baseline))
	history := make(map[store.DocumentKey]targetFact)
	for _, f := range baseline {
		facts[f.ID] = f
		if f.Current(c.FrozenAt) {
			until, _ := time.Parse(time.RFC3339Nano, f.ValidUntil)
			id := MemoryID(key, f.ID)
			targets[f.ID] = targetFact{memoryID: id, body: f.Content, version: 1, invalid: expirySecond(until)}
			heads[id] = 1
			history[store.DocumentKey{ID: id, Version: 1}] = targets[f.ID]
		}
	}
	for _, id := range journal {
		var entry factChangeReceipt
		ok, err := t.readJournalEpisode(ctx, tx, id, &entry)
		if err != nil {
			return nil, nil, nil, err
		}
		f := entry.Fact
		if !ok || f.ContextID != t.desktop || facts[f.ID].Version != entry.IfVersion || f.Version != entry.IfVersion+1 {
			return nil, nil, nil, &coordinationIssue{Reason: "incomplete or inconsistent journal"}
		}
		facts[f.ID] = f
		if entry.Projection != 0 {
			next := t.projectionFromReceipt(id, entry)
			current := targets[f.ID]
			if next.memoryID != t.projectionID(f.ID, current) &&
				!t.validReactivation(entry, current, next) {
				return nil, nil, nil, &coordinationIssue{MemoryID: next.memoryID, Reason: "invalid gmem reactivation receipt"}
			}
			if next.version != heads[next.memoryID]+1 {
				return nil, nil, nil, &coordinationIssue{MemoryID: next.memoryID, Reason: "journal gmem version is not consecutive"}
			}
			targets[f.ID] = next
			heads[next.memoryID] = next.version
			history[store.DocumentKey{ID: next.memoryID, Version: next.version}] = next
		}
	}
	memories, err := tx.ListMemories(ctx, store.MemoryQuery{IncludeInvalid: true, IncludeExpired: true})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, m := range memories {
		expected := history[store.DocumentKey{ID: m.ID, Version: m.Version}]
		if m.Scope != store.ScopeProject || m.Kind != store.KindSemantic || expected.version == 0 ||
			m.Content != expected.body || m.TInvalid != expected.invalid ||
			(expected.created != 0 && m.TCreated != expected.created) ||
			(m.TExpired == 0) != (m.Version == heads[m.ID]) ||
			(expected.episode != "" && m.SourceEpisode != expected.episode) {
			return nil, nil, nil, &coordinationIssue{MemoryID: m.ID, Reason: "gmem version or content has no matching fact receipt"}
		}
	}
	if len(memories) != len(history) {
		return nil, nil, nil, &coordinationIssue{Reason: "gmem rows and projected facts differ in count"}
	}
	links, err := t.readCandidateLinks(ctx, tx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, link := range links {
		f, ok := facts[link.FactID]
		if !ok || link.FactVersion < 1 || link.FactVersion > f.Version || link.Fingerprint == "" {
			return nil, nil, nil, &coordinationIssue{Reason: "invalid personal candidate reference"}
		}
		f.MemoryCandidateID = link.Fingerprint
		facts[f.ID] = f
	}
	return journal, facts, targets, nil
}

func (t cutoverTrial) validReactivation(entry factChangeReceipt, current, next targetFact) bool {
	at, err := time.Parse(time.RFC3339Nano, entry.EffectiveAt)
	return err == nil && entry.BatchID != "" && entry.Fact.Current(at) && current.invalid > 0 &&
		current.invalid <= at.Unix() && next.version == 1 &&
		next.memoryID == t.reactivatedProjectionID(entry.Fact)
}

func (t cutoverTrial) readJournalEpisode(ctx context.Context, tx store.Store, id string, value any) (bool, error) {
	episode, err := tx.GetEpisode(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if episode.Namespace != "godex:"+t.key() || episode.Scope != store.ScopeProject || episode.ContentHash != hash([]byte(episode.Content)) {
		return false, &coordinationIssue{Reason: "journal evidence failed scope or content verification"}
	}
	if err := json.Unmarshal([]byte(episode.Content), value); err != nil {
		return false, &coordinationIssue{Reason: "journal evidence could not be decoded"}
	}
	return true, nil
}

func (t cutoverTrial) writeJournalEpisode(ctx context.Context, tx store.Store, id string, value any, at time.Time) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode cutover journal: %w", err)
	}
	return tx.PutEpisode(ctx, store.Episode{
		ID: id, Namespace: "godex:" + t.key(), Scope: store.ScopeProject, Role: "migration",
		Content: string(data), ContentHash: hash(data), At: at.Unix(),
	})
}

func expirySecond(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	expires := at.Unix()
	if at.Nanosecond() != 0 {
		expires++
	}
	return expires
}
