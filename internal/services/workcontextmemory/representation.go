// Package workcontextmemory owns derived memory representations separately from
// authoritative work-context facts.
package workcontextmemory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	// last_referenced_at is deliberately omitted on insert. It records that a page
	// actually reached a successful model request, so writing creation time would
	// claim usage that never happened — and would let a brand-new page win the
	// usage-earned extra slot. The column default leaves it empty until a real
	// injection is confirmed.
	_, err = s.work.DB().ExecContext(ctx, `INSERT INTO wc_memory_representations
		(id,tenant_id,owner_id,context_id,kind,title,content,source_ids_json,links_json,status,version,created_at,updated_at,
		 trigger_text,failure_mode,validated_method,counterexample)
		SELECT ?,?,?,?,?,?,?,?,?,'candidate',1,?,?,?,?,?,?
		WHERE EXISTS(SELECT 1 FROM wc_contexts WHERE tenant_id=? AND owner_id=? AND id=?)
		ON CONFLICT(tenant_id,context_id,kind,title) DO UPDATE SET
			content=excluded.content,source_ids_json=excluded.source_ids_json,links_json=excluded.links_json,
			trigger_text=excluded.trigger_text,failure_mode=excluded.failure_mode,
			validated_method=excluded.validated_method,counterexample=excluded.counterexample,
			version=wc_memory_representations.version+1,updated_at=excluded.updated_at`,
		"rep-"+uuid.NewString(), scope.TenantID, scope.OwnerID, contextID, kind, title, content,
		string(sourceJSON), string(linksJSON), now, now,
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
// Ranking reuses the shared hybrid BM25/entity kernel instead of counting
// substring hits, so page recall and fact recall share one ranking semantics.
func (s Store) Recall(ctx context.Context, scope workcontext.Scope, contextID, query string, limit int) ([]Representation, error) {
	items, err := s.List(ctx, scope, contextID, "")
	if err != nil {
		return nil, err
	}
	return selectRecallPages(items, query, PromptPageBudget{MaxPages: limit}), nil
}

// PromptPageBudget bounds how many derived knowledge pages may enter one
// prompt. Pages are navigation aids derived from facts, never a knowledge dump,
// so this is prompt hygiene rather than a trust signal. MaxTokens == 0 means no
// byte cap; prompt callers pass one, explicit lookups do not.
type PromptPageBudget struct {
	MaxPages  int
	MaxTokens int
}

const (
	// defaultKnowledgePageMaxPages keeps the historical automatic cap.
	defaultKnowledgePageMaxPages = 2
	// recentUsageWindow is how long an injected page counts as recently used
	// when earning extra slots.
	recentUsageWindow = 7 * 24 * time.Hour
)

func (b PromptPageBudget) normalized() PromptPageBudget {
	if b.MaxPages <= 0 {
		b.MaxPages = defaultKnowledgePageMaxPages
	}
	return b
}

// withRecentUsageBonus grants at most one extra page slot when the desktop has
// injected a page recently. This deliberately replaces a confirmed-state
// promotion path: pages never reach a confirmed state, so demonstrated use is
// the only honest signal that navigation is worth extra prompt space.
func (b PromptPageBudget) withRecentUsageBonus(items []Representation, now time.Time) PromptPageBudget {
	// Only the automatic budget (MaxPages <= 0) may be widened. An explicit
	// caller cap is honored exactly as given, so a deliberate small selection is
	// never silently inflated.
	if b.MaxPages > 0 {
		return b
	}
	b.MaxPages = defaultKnowledgePageMaxPages
	cutoff := now.Add(-recentUsageWindow)
	for _, item := range items {
		referenced, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.LastReferencedAt))
		if err != nil || referenced.Before(cutoff) {
			continue
		}
		b.MaxPages = defaultKnowledgePageMaxPages + 1
		return b
	}
	return b
}

// selectRecallPages ranks eligible pages against the query. Two rules are kept
// deliberately separate:
//
//   - Eligibility is a single query-term hit (lifecycle filtered first, then
//     case-insensitive term containment). Pages are few, hand-derived
//     navigation aids, so one shared term is the intended trigger.
//   - Ordering reuses the shared hybrid BM25/entity kernel so page order and
//     fact order cannot disagree.
//
// The kernel's own evidence gate is calibrated for large fact corpora (it
// demands multi-term coverage) and would silently drop a valid single-term page
// hit, so it must not decide eligibility here. Pages never reach a confirmed
// state, so status can never manufacture relevance.
func selectRecallPages(items []Representation, query string, budget PromptPageBudget) []Representation {
	budget = budget.normalized()
	limit := budget.MaxPages
	terms := retrieval.Terms(query)
	if len(terms) == 0 {
		return nil
	}
	byID := make(map[string]Representation, len(items))
	eligible := make([]retrieval.Document, 0, len(items))
	for _, item := range items {
		if item.Status != "candidate" {
			continue
		}
		if !pageMatchesAnyTerm(pageRecallText(item), terms) {
			continue
		}
		byID[item.ID] = item
		eligible = append(eligible, retrieval.Document{
			ID: item.ID, Title: item.Title, Kind: item.Kind, Group: item.Kind,
			Source: "representation", Version: item.Version, Text: pageRecallText(item),
		})
	}
	if len(eligible) == 0 {
		return nil
	}
	ordered := make([]Representation, 0, limit)
	seen := make(map[string]bool, len(eligible))
	for _, match := range retrieval.Rank(query, eligible, limit) {
		item, ok := byID[match.ID]
		if !ok || seen[match.ID] {
			continue
		}
		seen[match.ID] = true
		ordered = append(ordered, item)
		if len(ordered) >= limit {
			return capPageTokens(ordered, budget.MaxTokens)
		}
	}
	// Pages the kernel declined (single-term evidence) keep their listing order
	// rather than disappearing.
	for _, doc := range eligible {
		if seen[doc.ID] {
			continue
		}
		seen[doc.ID] = true
		ordered = append(ordered, byID[doc.ID])
		if len(ordered) >= limit {
			break
		}
	}
	return capPageTokens(ordered, budget.MaxTokens)
}

// capPageTokens trims the selection to the byte budget while always keeping the
// top-ranked page, so a long single page cannot starve the prompt completely.
func capPageTokens(pages []Representation, maxTokens int) []Representation {
	if maxTokens <= 0 || len(pages) == 0 {
		return pages
	}
	out := make([]Representation, 0, len(pages))
	used := 0
	for i, page := range pages {
		cost := estimatePageTokens(page)
		if i > 0 && used+cost > maxTokens {
			break
		}
		out = append(out, page)
		used += cost
	}
	return out
}

// estimatePageTokens approximates prompt cost as rune count / 2, matching the
// estimate used for capture attribution elsewhere.
func estimatePageTokens(page Representation) int {
	return len([]rune(page.Title+page.Content+page.ValidatedMethod)) / 2
}

// pageRecallText is the lowercased haystack for a page: every field that can
// carry a topic, plus its links so navigation titles are searchable too.
func pageRecallText(item Representation) string {
	return strings.ToLower(strings.Join([]string{item.Title, item.Content, item.Trigger, item.FailureMode,
		item.ValidatedMethod, item.Counterexample, strings.Join(item.Links, "\n")}, "\n"))
}

func pageMatchesAnyTerm(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

func AppendPromptPages(ctx context.Context, base string, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) string {
	return base + SelectPromptPages(ctx, work, scope, contextID, query, limit).Text
}

// maxRenderedLinks bounds how many sibling page titles one selected page may
// contribute to the prompt.
const maxRenderedLinks = 2

// renderPages renders selected pages plus one hop of navigation. pool holds the
// full page set used to resolve link titles; sibling prose is never copied.
func renderPages(pages, pool []Representation) string {
	var b strings.Builder
	b.WriteString("\n\nDerived knowledge pages (navigation only; verify against source fact IDs):")
	selected := make(map[string]bool, len(pages))
	selectedTitles := make(map[string]bool, len(pages))
	for _, page := range pages {
		selected[page.ID] = true
		if key := pageTitleKey(page.Title); key != "" {
			selectedTitles[key] = true
		}
	}
	byTitle := make(map[string]Representation, len(pool))
	// incoming indexes backlinks by target page ID so navigation works in both
	// directions without a schema change: the pool is already in memory.
	incoming := make(map[string][]string, len(pool))
	for _, page := range pool {
		key := pageTitleKey(page.Title)
		if key == "" {
			continue
		}
		if _, exists := byTitle[key]; !exists {
			byTitle[key] = page
		}
	}
	for _, page := range pool {
		for _, link := range page.Links {
			target, ok := byTitle[pageTitleKey(link)]
			if !ok || target.ID == page.ID {
				continue
			}
			incoming[target.ID] = appendUniqueTitle(incoming[target.ID], page.Title)
		}
	}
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
		b.WriteString(renderPageLinks(page, byTitle, selected, selectedTitles, incoming))
	}
	return b.String()
}

// renderPageLinks resolves one hop of page navigation, in both directions:
// outgoing links the page declares, then incoming links from pages that name it.
// Only sibling titles are rendered; unresolved, self-referencing and already
// selected pages are skipped, and sibling prose is never copied.
func renderPageLinks(page Representation, byTitle map[string]Representation, selected, selectedTitles map[string]bool, incoming map[string][]string) string {
	titles := make([]string, 0, maxRenderedLinks)
	seen := make(map[string]bool, len(page.Links))
	for _, link := range page.Links {
		key := pageTitleKey(link)
		if key == "" || seen[key] || selectedTitles[key] {
			continue
		}
		target, ok := byTitle[key]
		if !ok || selected[target.ID] {
			continue
		}
		seen[key] = true
		titles = append(titles, target.Title)
		if len(titles) >= maxRenderedLinks {
			break
		}
	}
	backlinks := make([]string, 0, maxRenderedLinks)
	for _, title := range incoming[page.ID] {
		key := pageTitleKey(title)
		if key == "" || seen[key] || selectedTitles[key] {
			continue
		}
		seen[key] = true
		backlinks = append(backlinks, title)
		if len(backlinks) >= maxRenderedLinks {
			break
		}
	}
	var b strings.Builder
	if len(titles) > 0 {
		b.WriteString(" -> related pages: ")
		b.WriteString(strings.Join(titles, ", "))
	}
	if len(backlinks) > 0 {
		b.WriteString(" <- referenced by: ")
		b.WriteString(strings.Join(backlinks, ", "))
	}
	return b.String()
}

func pageTitleKey(title string) string { return strings.ToLower(strings.TrimSpace(title)) }

// appendUniqueTitle keeps backlink lists bounded and duplicate-free.
func appendUniqueTitle(titles []string, title string) []string {
	for _, existing := range titles {
		if pageTitleKey(existing) == pageTitleKey(title) {
			return titles
		}
	}
	return append(titles, title)
}

func AutomaticPromptPages(ctx context.Context, base string, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) string {
	return AppendPromptPages(ctx, base, work, scope, contextID, query, limit)
}

// PromptPages is one resolved page selection. Text is the prompt fragment and
// Source is the matching capture-only attribution, so the rendered prose and
// the Context Inspector entry can never describe different pages.
type PromptPages struct {
	Text   string
	Source protocol.ContextSource
	Pages  []Representation
}

// SelectPromptPages resolves the injected knowledge pages once. A limit <= 0
// selects the automatic budget: the default page cap (plus a usage-earned extra
// slot when this desktop injected a page recently) capped by the same token
// budget the relevant recall layer uses. An explicit limit is a lookup and is
// not token-capped.
func SelectPromptPages(ctx context.Context, work *workcontext.Store, scope workcontext.Scope, contextID, query string, limit int) PromptPages {
	out := PromptPages{Source: protocol.ContextSource{Name: "desktop_knowledge_pages"}}
	items, err := New(work).List(ctx, scope, contextID, "")
	if err != nil {
		out.Source.Note = "unavailable"
		return out
	}
	budget := PromptPageBudget{MaxPages: limit}
	if limit <= 0 {
		budget = budget.withRecentUsageBonus(items, time.Now().UTC())
		budget.MaxTokens = memory.RelevantLayerTokenBudget()
	}
	pages := selectRecallPages(items, query, budget)
	if len(pages) == 0 {
		return out
	}
	out.Pages = pages
	out.Text = renderPages(pages, items)
	// Attribution records page IDs and estimated bytes only; page prose never
	// enters capture diagnostics.
	for _, page := range pages {
		out.Source.MemoryIDs = append(out.Source.MemoryIDs, page.ID)
	}
	out.Source.EstimatedTokens = len([]rune(out.Text)) / 2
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
