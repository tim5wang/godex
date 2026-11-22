//go:build gmem_probe

package memorymigration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/scope"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
)

const mappingVersion = 3

type Manifest struct {
	WorkspaceID string          `json:"workspace_id"`
	FrozenAt    time.Time       `json:"frozen_at"`
	MemoryRoot  string          `json:"memory_root"`
	Partitions  []PartitionSpec `json:"partitions"`
}

type PartitionSpec struct {
	Kind      string `json:"kind"`
	TenantID  string `json:"tenant_id,omitempty"`
	OwnerID   string `json:"owner_id,omitempty"`
	ID        string `json:"id,omitempty"`
	FactsFile string `json:"facts_file,omitempty"`
	Excluded  bool   `json:"excluded,omitempty"`
}

// DesktopSnapshot extends the existing desktop detail with optional reviewed
// identities from the same owner, desktop and frozen revision.
type DesktopSnapshot struct {
	Context         workcontext.Context          `json:"context"`
	Facts           []workcontext.Fact           `json:"facts"`
	Entities        []workcontext.MemoryEntity   `json:"memory_entities,omitempty"`
	EntityRelations []workcontext.EntityRelation `json:"memory_entity_relations,omitempty"`
}

type migrationRecord struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	Kind        store.MemoryKind
	Body        string
	Title       string
	Aliases     []indexedAlias
	Source      json.RawMessage
	ValidUntil  time.Time
	NeedsOrigin *memory.Origin
}

type partitionReport struct {
	Key          string            `json:"key"`
	Kind         string            `json:"kind"`
	Scope        store.Scope       `json:"gmem_scope"`
	Source       string            `json:"source"`
	SourceHashes map[string]string `json:"source_hashes,omitempty"`
	States       map[string]int    `json:"states"`
	Missing      []string          `json:"missing,omitempty"`
	Conflicts    []string          `json:"conflicts,omitempty"`
	Audit        int               `json:"source_audit_entries"`
	Suppressions int               `json:"source_suppressions"`
	Excluded     bool              `json:"excluded,omitempty"`
}

type migrationPartition struct {
	Spec    PartitionSpec
	Report  partitionReport
	Records []migrationRecord
	Facts   map[string]workcontext.Fact
	Catalog *retrieval.Catalog
}

type migrationReport struct {
	Version     int               `json:"mapping_version"`
	MappingHash string            `json:"mapping_hash"`
	FrozenAt    time.Time         `json:"frozen_at"`
	Partitions  []partitionReport `json:"partitions"`
}

type Plan struct {
	Report     migrationReport
	Partitions []migrationPartition
}

func BuildPlan(ctx context.Context, root *os.Root, name string) (Plan, error) {
	if err := checkSource(root, name, false); err != nil {
		return Plan{}, err
	}
	raw, err := root.ReadFile(name)
	if err != nil {
		return Plan{}, err
	}
	var input Manifest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return Plan{}, fmt.Errorf("manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Plan{}, errors.New("manifest must contain one JSON object")
	}
	if strings.TrimSpace(input.WorkspaceID) == "" || input.FrozenAt.Unix() <= 0 || len(input.Partitions) == 0 {
		return Plan{}, errors.New("manifest requires workspace_id, frozen_at and partitions")
	}
	input.FrozenAt = input.FrozenAt.UTC()
	plan := Plan{Report: migrationReport{Version: mappingVersion, FrozenAt: input.FrozenAt}}
	keys := make(map[string]bool)
	sources := make(map[string]string)
	for _, spec := range input.Partitions {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		part, err := loadPartition(ctx, root, input, spec)
		if err != nil {
			return Plan{}, err
		}
		if keys[part.Report.Key] {
			return Plan{}, fmt.Errorf("duplicate partition %s", part.Report.Key)
		}
		keys[part.Report.Key] = true
		if previous, ok := sources[part.Report.Source]; ok {
			return Plan{}, fmt.Errorf("source %q assigned to both %s and %s", part.Report.Source, previous, part.Report.Key)
		}
		sources[part.Report.Source] = part.Report.Key
		plan.Partitions = append(plan.Partitions, part)
	}

	desktopFacts := make(map[[3]string]map[string]workcontext.Fact)
	for _, part := range plan.Partitions {
		if part.Spec.Kind == "desktop" && !part.Spec.Excluded {
			desktopFacts[[3]string{part.Spec.TenantID, part.Spec.OwnerID, part.Spec.ID}] = part.Facts
		}
	}
	slices.SortFunc(plan.Partitions, func(a, b migrationPartition) int { return strings.Compare(a.Report.Key, b.Report.Key) })
	for i := range plan.Partitions {
		part := &plan.Partitions[i]
		for j := range part.Records {
			record := &part.Records[j]
			if record.NeedsOrigin != nil && record.State == "current" {
				o := record.NeedsOrigin
				f := desktopFacts[[3]string{part.Spec.TenantID, part.Spec.OwnerID, o.ContextID}][o.FactID]
				if !f.Current(input.FrozenAt) || f.Version != o.FactVersion || f.Scope != o.Applicability {
					record.State = "unverified_origin"
				} else if until, _ := time.Parse(time.RFC3339Nano, f.ValidUntil); !until.IsZero() &&
					(record.ValidUntil.IsZero() || until.Before(record.ValidUntil)) {
					record.ValidUntil = until
				}
			}
			part.Report.States[record.State]++
		}
		slices.SortFunc(part.Records, func(a, b migrationRecord) int { return strings.Compare(a.ID, b.ID) })
		sort.Strings(part.Report.Missing)
		sort.Strings(part.Report.Conflicts)
		plan.Report.Partitions = append(plan.Report.Partitions, part.Report)
	}
	digest, err := json.Marshal(plan)
	if err != nil {
		return Plan{}, err
	}
	plan.Report.MappingHash = hash(digest)
	return plan, nil
}

func loadPartition(ctx context.Context, root *os.Root, input Manifest, spec PartitionSpec) (migrationPartition, error) {
	report := partitionReport{
		Key: PartitionKey(input.WorkspaceID, spec), Kind: spec.Kind, States: make(map[string]int), Excluded: spec.Excluded,
	}
	part := migrationPartition{Spec: spec, Report: report}
	if spec.Kind == "desktop" {
		if !validPartitionID(spec.OwnerID) || !validPartitionID(spec.ID) || !filepath.IsLocal(spec.FactsFile) {
			return part, errors.New("desktop partition requires owner_id, id and a relative facts_file")
		}
		part.Report.Scope = store.ScopeProject
		part.Report.Source = filepath.Clean(spec.FactsFile)
		err := loadDesktop(root, &part, input.FrozenAt)
		return part, err
	}
	if spec.FactsFile != "" || !filepath.IsLocal(input.MemoryRoot) {
		return part, errors.New("legacy, personal and session partitions require a relative memory_root")
	}
	owner := memory.Owner{TenantID: spec.TenantID, UserID: spec.OwnerID}
	var manager *memory.Manager
	switch spec.Kind {
	case "legacy":
		if spec.ID != "" || spec.TenantID != "" || spec.OwnerID != "" {
			return part, errors.New("legacy workspace memory cannot be assigned to an owner or tenant")
		}
		manager = memory.NewManager(input.MemoryRoot)
		part.Report.Scope = store.ScopeGlobal
	case "personal":
		if !validPartitionID(spec.OwnerID) || spec.ID != "" {
			return part, errors.New("personal partition requires owner_id and an empty id")
		}
		manager = memory.PersonalManager(input.MemoryRoot, owner)
		part.Report.Scope = store.ScopeUser
	case "session":
		if !validPartitionID(spec.OwnerID) || !validPartitionID(spec.ID) {
			return part, errors.New("session partition requires owner_id and id")
		}
		manager = memory.NewScopedManager(input.MemoryRoot, scope.Session(spec.ID))
		part.Report.Scope = store.ScopeAgent
	default:
		return part, fmt.Errorf("unsupported partition kind %q", spec.Kind)
	}
	part.Report.Source = manager.Dir()
	if err := loadMarkdown(ctx, root, &part, input.FrozenAt); err != nil {
		return part, err
	}
	return part, nil
}

func loadMarkdown(ctx context.Context, root *os.Root, part *migrationPartition, at time.Time) error {
	if err := checkSource(root, part.Report.Source, true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			part.Report.Missing = append(part.Report.Missing, part.Report.Source)
			return nil
		}
		return err
	}
	dir, err := root.OpenRoot(part.Report.Source)
	if err != nil {
		return err
	}
	defer dir.Close()
	snapshot, err := memory.ReadMigrationSnapshot(ctx, dir)
	if err != nil {
		return fmt.Errorf("read partition %q: %w", part.Report.Source, err)
	}
	part.Report.Missing = snapshot.Missing
	part.Report.Conflicts = snapshot.Unsafe
	part.Report.SourceHashes = snapshot.Files
	part.Report.Audit = snapshot.Audit
	part.Report.Suppressions = snapshot.Suppressions
	if snapshot.Pending > 0 {
		part.Report.States["pending_candidate"] = snapshot.Pending
	}
	ids := make(map[string]bool)
	files := make(map[string]bool)
	for _, item := range snapshot.Records {
		kind := memoryKind(item.Type)
		if ids[item.ID] || files[item.File] || item.ID == "" || strings.TrimSpace(item.Content) == "" || !kind.Valid() {
			part.Report.Conflicts = append(part.Report.Conflicts, item.File)
			continue
		}
		ids[item.ID], files[item.File] = true, true
		state := "current"
		switch {
		case item.Status == memory.StatusArchived:
			state = "archived"
		case item.Status != "" && item.Status != memory.StatusActive:
			state = "unknown_status"
		case item.SupersededBy != "":
			state = "superseded"
		case !item.ExpiresAt.IsZero() && !at.Before(item.ExpiresAt):
			state = "expired"
		case item.RecallPolicy != "" && item.RecallPolicy != "auto":
			state = "manual"
		case part.Spec.Kind == "legacy":
			state = "unassigned"
		}
		source, err := json.Marshal(item.Entry)
		if err != nil {
			return err
		}
		part.Records = append(part.Records, migrationRecord{
			ID: item.ID, State: state, Kind: kind, Body: item.Content, Title: item.Title, Source: source,
			ValidUntil: item.ExpiresAt, NeedsOrigin: item.Origin,
		})
	}
	return nil
}

func loadDesktop(root *os.Root, part *migrationPartition, at time.Time) error {
	if err := checkSource(root, part.Report.Source, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			part.Report.Missing = append(part.Report.Missing, part.Report.Source)
			return nil
		}
		return err
	}
	raw, err := root.ReadFile(part.Report.Source)
	if err != nil {
		return err
	}
	part.Report.SourceHashes = map[string]string{part.Report.Source: hash(raw)}
	var detail DesktopSnapshot
	if err := json.Unmarshal(raw, &detail); err != nil {
		return fmt.Errorf("desktop export: %w", err)
	}
	if detail.Context.ID != part.Spec.ID {
		return fmt.Errorf("desktop export %q does not match manifest ID", part.Report.Source)
	}
	part.Facts = make(map[string]workcontext.Fact)
	for _, fact := range detail.Facts {
		_, duplicate := part.Facts[fact.ID]
		if fact.ContextID != part.Spec.ID || fact.ID == "" || fact.Version < 1 || strings.TrimSpace(fact.Content) == "" || duplicate {
			part.Report.Conflicts = append(part.Report.Conflicts, "fact:"+fact.ID)
			continue
		}
		part.Facts[fact.ID] = fact
		record, err := desktopRecord(fact, at)
		if err != nil {
			return err
		}
		part.Records = append(part.Records, record)
	}
	aliases := currentAliases(detail.Entities, part.Facts, at)
	for i := range part.Records {
		part.Records[i].Aliases = aliases[part.Records[i].ID]
	}
	part.Catalog = snapshotCatalog(detail, part.Facts, aliases, at)
	return nil
}

func desktopRecord(fact workcontext.Fact, at time.Time) (migrationRecord, error) {
	state := fact.Status
	if fact.Current(at) {
		state = "current"
	} else if fact.Status == "confirmed" {
		state = "expired"
	}
	fact.Recall = nil
	body := fact.Content
	fact.Content = ""
	source, err := json.Marshal(fact)
	until, _ := time.Parse(time.RFC3339Nano, fact.ValidUntil)
	return migrationRecord{
		ID: fact.ID, State: state, Kind: store.KindSemantic, Body: body, Title: fact.Title, Source: source, ValidUntil: until,
	}, err
}

// checkSource rejects symlink aliases between partitions inside the frozen root.
func checkSource(root *os.Root, path string, directory bool) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := root.Lstat(current)
		if err != nil {
			return err
		}
		if (current != path || directory) && !info.IsDir() ||
			current == path && !directory && !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected source file type: %q", current)
		}
		if current == "." {
			return nil
		}
	}
}

func validPartitionID(id string) bool { return id != "" && id == strings.TrimSpace(id) }

func PartitionKey(workspaceID string, spec PartitionSpec) string {
	parts := [5]string{workspaceID, spec.Kind, spec.TenantID, spec.OwnerID, spec.ID}
	raw, _ := json.Marshal(parts)
	return hash(raw)
}

func hash(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func memoryKind(typ memory.Type) store.MemoryKind {
	switch typ {
	case memory.TypeIdentity, memory.TypeUser, memory.TypeWorkFact:
		return store.KindSemantic
	case memory.TypeWorkflow, memory.TypeWarning, memory.TypeWorkMethod:
		return store.KindProcedural
	case memory.TypeProject:
		return store.KindEpisodic
	default:
		return ""
	}
}
