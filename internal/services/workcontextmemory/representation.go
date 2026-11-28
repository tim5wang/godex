// Package workcontextmemory owns derived memory representations separately from
// authoritative work-context facts.
package workcontextmemory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/retrieval"
	"github.com/tim5wang/godex/internal/platform/textutil"
)

var ErrInvalid = errors.New("work context memory: invalid representation")

type Representation struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	Title            string   `json:"title"`
	Content          string   `json:"content"`
	Trigger          string   `json:"trigger,omitempty"`
	FailureMode      string   `json:"failure_mode,omitempty"`
	ValidatedMethod  string   `json:"validated_method,omitempty"`
	Counterexample   string   `json:"counterexample,omitempty"`
	SourceFactIDs    []string `json:"source_fact_ids"`
	Links            []string `json:"links,omitempty"`
	Status           string   `json:"status"`
	Version          int      `json:"version"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
	LastReferencedAt string   `json:"last_referenced_at,omitempty"`
}

type Input struct {
	Kind            string   `json:"kind"`
	Title           string   `json:"title"`
	Content         string   `json:"content"`
	Trigger         string   `json:"trigger,omitempty"`
	FailureMode     string   `json:"failure_mode,omitempty"`
	ValidatedMethod string   `json:"validated_method,omitempty"`
	Counterexample  string   `json:"counterexample,omitempty"`
	SourceFactIDs   []string `json:"source_fact_ids"`
	Links           []string `json:"links,omitempty"`
}

type Store struct {
	work *workcontext.Store
}

func New(work *workcontext.Store) Store { return Store{work: work} }

// DB returns the owning work-context database so Dream can persist derived
// pages in the same local transaction as its run receipt.
func (s Store) DB() *sql.DB {
	if s.work == nil {
		return nil
	}
	return s.work.DB()
}

func (s Store) Save(ctx context.Context, scope workcontext.Scope, contextID string, input Input) (Representation, error) {
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	title, content := strings.TrimSpace(input.Title), strings.TrimSpace(input.Content)
	learning := kind == "learning"
	trigger := strings.TrimSpace(input.Trigger)
	failure := strings.TrimSpace(input.FailureMode)
	method := strings.TrimSpace(input.ValidatedMethod)
	counter := strings.TrimSpace(input.Counterexample)
	if learning && (trigger == "" || method == "") ||
		!learning && (trigger != "" || failure != "" || method != "" || counter != "") ||
		len([]rune(trigger)) > 500 || len([]rune(failure)) > 800 ||
		len([]rune(method)) > 1200 || len([]rune(counter)) > 800 {
		return Representation{}, ErrInvalid
	}
	if kind != "topic" && kind != "index" && kind != "learning" || title == "" || len([]rune(title)) > 120 ||
		content == "" || len([]rune(content)) > 1600 || len(input.SourceFactIDs) == 0 ||
		len(input.SourceFactIDs) > 8 || len(input.Links) > 8 {
		return Representation{}, ErrInvalid
	}
	facts, err := s.work.Facts(ctx, scope, contextID)
	if err != nil {
		return Representation{}, err
	}
	known := map[string]bool{}
	for _, fact := range facts {
		known[fact.ID] = true
	}
	sourceIDs := []string{}
	for _, id := range input.SourceFactIDs {
		if known[strings.TrimSpace(id)] {
			sourceIDs = append(sourceIDs, strings.TrimSpace(id))
		}
	}
	if len(sourceIDs) == 0 {
		return Representation{}, ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sourceJSON, _ := json.Marshal(sourceIDs)
	linksJSON, _ := json.Marshal(input.Links)
	_, err = s.work.DB().ExecContext(ctx, `INSERT INTO wc_memory_representations
		(id,tenant_id,owner_id,context_id,kind,title,content,source_ids_json,links_json,status,version,created_at,updated_at,
		 last_referenced_at,trigger_text,failure_mode,validated_method,counterexample)
		SELECT ?,?,?,?,?,?,?,?,?,'candidate',1,?,?,?,?,?,?,?
		WHERE EXISTS(SELECT 1 FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?)
		ON CONFLICT(tenant_id,context_id,kind,title) DO UPDATE SET
			content=excluded.content,source_ids_json=excluded.source_ids_json,links_json=excluded.links_json,
			trigger_text=excluded.trigger_text,failure_mode=excluded.failure_mode,
			validated_method=excluded.validated_method,counterexample=excluded.counterexample,
			version=wc_memory_representations.version+1,updated_at=excluded.updated_at`,
		"rep-"+uuid.NewString(), scope.TenantID, scope.OwnerID, contextID, kind, title, content,
		string(sourceJSON), string(linksJSON), now, now, now,
		trigger, failure, method, counter,
		scope.TenantID, scope.OwnerID, contextID)
	if err != nil {
		return Representation{}, err
	}
	items, err := s.List(ctx, scope, contextID, title)
	if err != nil || len(items) == 0 {
		return Representation{}, err
	}
	return items[0], nil
}

func (s Store) RecordUsage(ctx context.Context, scope workcontext.Scope, contextID string, ids []string) error {
	var owned int
	if err := s.work.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?`,
		scope.TenantID, scope.OwnerID, contextID).Scan(&owned); err != nil {
		return err
	}
	if owned != 1 {
		return workcontext.ErrNotFound
	}
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour).Format(time.RFC3339Nano)
	for _, id := range ids {
		if _, err := s.work.DB().ExecContext(ctx, `UPDATE wc_memory_representations SET last_referenced_at=?
			WHERE tenant_id=? AND owner_id=? AND context_id=? AND id=? AND (last_referenced_at='' OR last_referenced_at<=?)`,
			now.Format(time.RFC3339Nano), scope.TenantID, scope.OwnerID, contextID, id, cutoff); err != nil {
			return err
		}
	}
	return nil
}

// RecordFactInjection acknowledges fact IDs that reached a successful model
// request. This adapter keeps product telemetry out of the core fact store API.
func (s Store) RecordFactInjection(ctx context.Context, scope workcontext.Scope, contextID string, ids []string) error {
	return s.work.MarkFactsReferenced(ctx, scope, contextID, ids)
}

func (s Store) RecordMemoryInjection(ctx context.Context, scope workcontext.Scope, contextID string, items []memory.RelevantMemory) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return s.RecordFactInjection(ctx, scope, contextID, ids)
}

// Recall returns active representation pages whose own text matches the
// query. Pages retain source fact IDs so callers can verify their evidence.
func (s Store) Recall(ctx context.Context, scope workcontext.Scope, contextID, query string, limit int) ([]Representation, error) {
	if limit <= 0 {
		limit = 3
	}
	items, err := s.List(ctx, scope, contextID, "")
	if err != nil {
		return nil, err
	}
	terms := retrieval.Terms(query)
	if len(terms) == 0 {
		return nil, nil
	}
	type match struct {
		score int
		item  Representation
	}
	var candidates []match
	for _, item := range items {
		if item.Status != "candidate" {
			continue
		}
		text := strings.ToLower(strings.Join([]string{item.Title, item.Content, item.Trigger, item.FailureMode,
			item.ValidatedMethod, item.Counterexample}, "\n"))
		score := 0
		for _, term := range terms {
			if strings.Contains(text, term) {
				score++
			}
		}
		if score != 0 {
			candidates = append(candidates, match{score: score, item: item})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	out := make([]Representation, 0, min(limit, len(candidates)))
	for i := 0; i < min(limit, len(candidates)); i++ {
		out = append(out, candidates[i].item)
	}
	return out, nil
}

func AppendPromptPages(ctx context.Context, base string, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) string {
	pages, err := New(work).Recall(ctx, scope, contextID, query, limit)
	if err != nil || len(pages) == 0 {
		return base
	}
	return base + renderPages(pages)
}

func renderPages(pages []Representation) string {
	var b strings.Builder
	b.WriteString("\n\nDerived knowledge pages (navigation only; verify against source fact IDs):")
	for _, page := range pages {
		b.WriteString("\n- ")
		b.WriteString(page.Title)
		b.WriteString(": ")
		b.WriteString(textutil.TruncateRunes(page.Content, 220))
		if page.ValidatedMethod != "" {
			b.WriteString(" Method: ")
			b.WriteString(textutil.TruncateRunes(page.ValidatedMethod, 180))
		}
		b.WriteString(" [facts: ")
		b.WriteString(strings.Join(page.SourceFactIDs, ", "))
		b.WriteString("]")
	}
	return b.String()
}

func AutomaticPromptPages(ctx context.Context, base string, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) string {
	return AppendPromptPages(ctx, base, work, scope, contextID, query, limit)
}

// PromptSource records only page IDs and estimated prompt bytes. It never
// copies page prose into capture diagnostics.
func PromptSource(ctx context.Context, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) protocol.ContextSource {
	out := protocol.ContextSource{Name: "desktop_knowledge_pages"}
	pages, err := New(work).Recall(ctx, scope, contextID, query, limit)
	if err != nil {
		out.Note = "unavailable"
		return out
	}
	for _, page := range pages {
		out.MemoryIDs = append(out.MemoryIDs, page.ID)
		out.EstimatedTokens += len([]rune(page.Content)) / 2
	}
	return out
}

func (s Store) List(ctx context.Context, scope workcontext.Scope, contextID, query string) ([]Representation, error) {
	var owned int
	if err := s.work.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?`,
		scope.TenantID, scope.OwnerID, contextID).Scan(&owned); err != nil {
		return nil, err
	}
	if owned != 1 {
		return nil, workcontext.ErrNotFound
	}
	rows, err := s.work.DB().QueryContext(ctx, `SELECT r.id,r.kind,r.title,r.content,r.trigger_text,r.failure_mode,
		r.validated_method,r.counterexample,r.source_ids_json,r.links_json,r.status,r.version,r.created_at,r.updated_at,r.last_referenced_at
		FROM wc_memory_representations r JOIN wc_contexts c ON c.tenant_id=r.tenant_id AND c.id=r.context_id AND c.owner_id=r.owner_id
		WHERE r.tenant_id=? AND r.owner_id=? AND r.context_id=? AND (?=''
			OR r.title LIKE '%'||?||'%' OR r.content LIKE '%'||?||'%'
			OR r.trigger_text LIKE '%'||?||'%' OR r.validated_method LIKE '%'||?||'%')
		ORDER BY r.updated_at DESC,r.id`, scope.TenantID, scope.OwnerID, contextID, query, query, query, query, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Representation{}
	for rows.Next() {
		var item Representation
		var source, links string
		if err := rows.Scan(&item.ID, &item.Kind, &item.Title, &item.Content, &item.Trigger, &item.FailureMode,
			&item.ValidatedMethod, &item.Counterexample, &source, &links,
			&item.Status, &item.Version, &item.CreatedAt, &item.UpdatedAt, &item.LastReferencedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(source), &item.SourceFactIDs)
		_ = json.Unmarshal([]byte(links), &item.Links)
		out = append(out, item)
	}
	return out, rows.Err()
}
