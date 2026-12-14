package taskboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Protocol-gate and validation errors (code-level gates from the design doc:
// agents never reach done; held cards cannot be claimed; cards with running
// executions cannot be deleted).
var (
	ErrCardNotFound      = errors.New("taskboard: card not found")
	ErrProjectNotFound   = errors.New("taskboard: project not found")
	ErrVersionConflict   = errors.New("taskboard: version conflict")
	ErrDoneIsHumanOnly   = errors.New("taskboard: only a human can accept a card (done)")
	ErrCardHeld          = errors.New("taskboard: card is held by another owner")
	ErrRunningExecution  = errors.New("taskboard: card has a running execution")
	ErrProjectHasCards   = errors.New("taskboard: project still has cards")
	ErrBuiltInProject    = errors.New("taskboard: built-in project cannot be deleted")
	ErrInvalidTransition = errors.New("taskboard: invalid status transition")
	// ErrPathConflict is returned when dispatching/merging a card whose impact
	// surface overlaps another active card (gate 2 dispatch intercept, gate 4
	// merge precheck). The conflict report rides in the error text for the PJM.
	ErrPathConflict = errors.New("taskboard: path conflict with another card")
	// ErrCreateCardConflict is returned when an idempotent create replay reuses
	// the same (ExternalRequestID, CreatedBy) key but carries a different
	// payload. Returning the original card would silently satisfy a request the
	// caller never made, so the mismatch is surfaced instead.
	ErrCreateCardConflict = errors.New("taskboard: external request id already used with a different payload")
)

// humanActor marks a mutation from a human operator (HTTP PATCH surface). A
// human is a superuser: they may advance a held card, clearing the holder, so
// a stale/abandoned runtime session cannot permanently block manual curation.
const humanActor = "human"

// transition rules: linear flow forward plus in_review -> todo (rejection
// bounce-back) and in_progress -> todo (release of an attempt that can no longer
// make progress). done is reachable only via human acceptance (CompleteCard).
//
// in_progress -> todo is the ledger half of the stuck-card exit: when an
// execution has already failed (provider outage, disposable runtime) the card
// must be able to leave in_progress for manual curation or a fresh dispatch
// instead of being replaced by a hand-made "continuation" card. MoveCard still
// refuses it while a running execution exists, so a live worker is never
// recycled from under itself.
var allowedTransitions = map[string][]string{
	StatusBacklog:    {StatusTodo},
	StatusTodo:       {StatusInProgress},
	StatusInProgress: {StatusInReview, StatusTodo},
	StatusInReview:   {StatusTodo},
	StatusDone:       {},
}

// CardFilter narrows ListCards (empty field = no filter).
type CardFilter struct {
	ProjectID string
	Status    string
	Urgency   string
	// IncludeDeleted includes soft-deleted cards (admin views).
	IncludeDeleted bool
}

// ledgerData is the persisted host-authoritative document.
type ledgerData struct {
	Projects []Project `json:"projects"`
	Cards    []Card    `json:"cards"`
	// CreateRequests persists the idempotent-create ledger so a replayed
	// external request (same request id + created-by) returns the same card
	// even after the ledger is closed and reopened.
	CreateRequests []createRequestRecord `json:"create_requests,omitempty"`
}

// createRequestRecord is one idempotent create's identity: which external
// request it satisfies, who issued it, which card it produced, and the
// normalized payload hash used to reject a conflicting replay.
type createRequestRecord struct {
	ExternalRequestID string    `json:"external_request_id"`
	CreatedBy         string    `json:"created_by"`
	CardID            string    `json:"card_id"`
	PayloadHash       string    `json:"payload_hash"`
	CreatedAt         time.Time `json:"created_at"`
}

// Ledger is the host-authoritative task ledger. All mutations are serialized
// through one mutex and persisted atomically (tmp + rename).
type Ledger struct {
	mu    sync.Mutex
	path  string
	data  ledgerData
	now   func() time.Time
	idSeq int
}

// OpenLedger loads (or initializes) the ledger at path, creating the
// parent directory as needed. workspaceDir roots the built-in default
// project (created once when the ledger is empty; design Q3=B).
func OpenLedger(path, workspaceDir string) (*Ledger, error) {
	l := &Ledger{path: path, now: time.Now}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(data) > 0 {
			if err := json.Unmarshal(data, &l.data); err != nil {
				return nil, fmt.Errorf("taskboard: parse ledger: %w", err)
			}
		}
	case os.IsNotExist(err):
		// first run
	default:
		return nil, err
	}
	l.ensureDefaultProjectLocked(workspaceDir)
	if err := l.saveLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

// ensureDefaultProjectLocked seeds the built-in default project exactly once
// (idempotent across restarts). Callers must hold l.mu (open path only).
func (l *Ledger) ensureDefaultProjectLocked(workspaceDir string) {
	for _, p := range l.data.Projects {
		if p.BuiltIn {
			return
		}
	}
	if workspaceDir == "" {
		workspaceDir = "."
	}
	l.data.Projects = append(l.data.Projects, Project{
		ID:       "p-default",
		Name:     "Default",
		WorkDirs: []string{workspaceDir},
		BuiltIn:  true,
	})
}

// saveLocked persists the ledger atomically. Callers must hold l.mu.
func (l *Ledger) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(l.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

func (l *Ledger) nextID(prefix string) string {
	l.idSeq++
	return fmt.Sprintf("%s-%d-%d", prefix, l.now().UnixMilli(), l.idSeq)
}

func normalizeUrgency(u string) string {
	switch strings.TrimSpace(u) {
	case UrgencyUrgent, UrgencyLow:
		return strings.TrimSpace(u)
	default:
		return UrgencyNormal
	}
}

// ---- Projects ----

// ListProjects returns all projects (default project included).
func (l *Ledger) ListProjects() []Project {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Project, len(l.data.Projects))
	copy(out, l.data.Projects)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// CreateProject registers one board project. rootDir is the first work dir;
// additional work directories can be added via UpdateProject or the variadic
// workDirs argument.
func (l *Ledger) CreateProject(name, rootDir string, extraWorkDirs ...string) (Project, error) {
	name = strings.TrimSpace(name)
	rootDir = strings.TrimSpace(rootDir)
	if name == "" || rootDir == "" {
		return Project{}, fmt.Errorf("taskboard: project name and root_dir are required")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.data.Projects {
		if p.Name == name {
			return Project{}, fmt.Errorf("taskboard: project %q already exists", name)
		}
	}
	workDirs := normalizeWorkDirs(append([]string{rootDir}, extraWorkDirs...))
	if len(workDirs) == 0 {
		return Project{}, fmt.Errorf("taskboard: project requires at least one work dir")
	}
	project := Project{
		ID:       l.nextID("p"),
		Name:     name,
		WorkDirs: workDirs,
	}
	l.data.Projects = append(l.data.Projects, project)
	if err := l.saveLocked(); err != nil {
		return Project{}, err
	}
	return project, nil
}

// UpdateProject mutates a project's name/work_dirs. WorkDirs is accepted as
// the authoritative replacement list (nil keeps current). Built-in projects may
// be renamed but keep their workspace root as the first work dir.
func (l *Ledger) UpdateProject(id, name string, workDirs []string) (Project, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	idx := -1
	for i := range l.data.Projects {
		if l.data.Projects[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Project{}, ErrProjectNotFound
	}
	if name = strings.TrimSpace(name); name == "" {
		name = l.data.Projects[idx].Name
	}
	for i, p := range l.data.Projects {
		if i != idx && p.Name == name {
			return Project{}, fmt.Errorf("taskboard: project %q already exists", name)
		}
	}
	p := &l.data.Projects[idx]
	p.Name = name
	if workDirs != nil {
		normalized := normalizeWorkDirs(workDirs)
		if len(normalized) == 0 {
			return Project{}, fmt.Errorf("taskboard: project requires at least one work dir")
		}
		p.WorkDirs = normalized
	}
	if err := l.saveLocked(); err != nil {
		return Project{}, err
	}
	return *p, nil
}

// DeleteProject removes a project. Built-in projects and projects that still
// have cards (including soft-deleted ones) are refused.
func (l *Ledger) DeleteProject(id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	idx := -1
	for i := range l.data.Projects {
		if l.data.Projects[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrProjectNotFound
	}
	if l.data.Projects[idx].BuiltIn {
		return ErrBuiltInProject
	}
	for _, card := range l.data.Cards {
		if card.ProjectID == id {
			return ErrProjectHasCards
		}
	}
	l.data.Projects = append(l.data.Projects[:idx], l.data.Projects[idx+1:]...)
	return l.saveLocked()
}

// ---- Cards ----

// ActiveCards returns cards currently occupying workspace impact: those in
// in_progress or in_review (a card that still needs work or is pending human
// acceptance). Soft-deleted and done cards are excluded — they no longer hold
// any path.
func (l *Ledger) ActiveCards() []Card {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.activeCardsLocked()
}

// activeCardsLocked is ActiveCards without locking; callers must hold l.mu.
func (l *Ledger) activeCardsLocked() []Card {
	out := make([]Card, 0)
	for _, card := range l.data.Cards {
		if card.Deleted {
			continue
		}
		if card.Status == StatusInProgress || card.Status == StatusInReview {
			out = append(out, card)
		}
	}
	return out
}

// CheckCardPathConflicts computes the cross-card overlap between a card's
// impact surface (declared touched_paths ∪ reported observed_paths) and all
// other active cards (in_progress ∪ in_review). It is read-only and is the
// computation behind the merge precheck (gate 4) and the gate-3 conflict
// surfacing on report_touched. NOTE: the dispatch intercept (gate 2) deliberately
// uses dispatchBlockingCardsLocked (in_progress/running only) instead, so an
// in_review card awaiting human acceptance does not block a new dispatch.
func (l *Ledger) CheckCardPathConflicts(card Card) ConflictReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	return checkPathConflictsAgainst(card, l.activeCardsLocked())
}

// dispatchBlockingCardsLocked is the narrow set of cards that still hold a
// write risk and therefore must block a new dispatch (gate 2): only in_progress
// cards and any card with a running execution. A card in in_review has stopped
// working (its execution was closed on leaving in_progress) and only awaits
// human acceptance, so it no longer occupies workspace impact and must NOT
// block a path-overlapping dispatch. Callers must hold l.mu.
func (l *Ledger) dispatchBlockingCardsLocked() []Card {
	out := make([]Card, 0)
	for _, card := range l.data.Cards {
		if card.Deleted {
			continue
		}
		if card.Status == StatusInProgress || card.HasRunningExecution() {
			out = append(out, card)
		}
	}
	return out
}

// PrecheckDispatchConflicts returns a *PathConflictError when dispatching a
// card would overlap the impact surface of another card that is genuinely
// running (gate 2 dispatch intercept). Only in_progress cards (including cards
// with a running execution) block; an in_review card that merely awaits human
// acceptance does not. A card with no declared/reported paths (empty impact
// surface) never triggers it, so a card that did not declare its surface still
// dispatches (its runtime report, gate 3, is the fallback).
func (l *Ledger) PrecheckDispatchConflicts(card Card) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.precheckDispatchLocked(card)
}

func (l *Ledger) precheckDispatchLocked(card Card) error {
	report := checkPathConflictsAgainst(card, l.dispatchBlockingCardsLocked())
	if report.HasConflicts() {
		return &PathConflictError{Report: report}
	}
	return nil
}

// ReportObservedPaths records the paths an execution session observed touching
// at runtime (gate 3 dynamic observation). It unions with the card's declared
// TouchedPaths and bumps the card version under optimistic concurrency. From
// the observed report onward the card's impact surface reflects reality rather
// than the declaration.
func (l *Ledger) ReportObservedPaths(cardID string, ifVersion int, actor string, paths []string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(cardID, ifVersion, actor, func(card *Card) error {
		newPaths := normalizeTouchedPaths(paths)
		if len(newPaths) == 0 {
			return nil
		}
		card.ObservedPaths = normalizeTouchedPaths(append(card.ObservedPaths, newPaths...))
		return nil
	})
}

// MergePrecheck runs the gate-4 merge precheck for a card about to enter
// in_review: it compares the card's impact surface against other active cards
// and stores the resulting report on the card (merge_report). It returns the
// updated card plus the report so callers can surface conflicts. A nil report
// (no conflict) clears any stale prior report.
func (l *Ledger) MergePrecheck(cardID string, ifVersion int, actor string) (Card, ConflictReport, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var report ConflictReport
	card, err := l.mutateCard(cardID, ifVersion, actor, func(card *Card) error {
		report = checkPathConflictsAgainst(*card, l.activeCardsLocked())
		if report.HasConflicts() {
			cp := report
			card.MergeReport = &cp
		} else {
			card.MergeReport = nil
		}
		return nil
	})
	return card, report, err
}

// ListCards returns cards matching the filter (soft-deleted excluded unless
// requested), newest-created first within the same status order.
func (l *Ledger) ListCards(filter CardFilter) []Card {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Card, 0, len(l.data.Cards))
	for _, card := range l.data.Cards {
		if card.Deleted && !filter.IncludeDeleted {
			continue
		}
		if filter.ProjectID != "" && card.ProjectID != filter.ProjectID {
			continue
		}
		if filter.Status != "" && card.Status != filter.Status {
			continue
		}
		if filter.Urgency != "" && card.Urgency != filter.Urgency {
			continue
		}
		card.Executions = slices.Clone(card.Executions)
		out = append(out, card)
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := urgencyRank(out[i].Urgency), urgencyRank(out[j].Urgency)
		if pi != pj {
			return pi < pj
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func urgencyRank(u string) int {
	switch u {
	case UrgencyUrgent:
		return 0
	case UrgencyLow:
		return 2
	default:
		return 1
	}
}

// GetCard returns one card by id (including soft-deleted, for detail views).
func (l *Ledger) GetCard(id string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, card := range l.data.Cards {
		if card.ID == id {
			card.Checklist = slices.Clone(card.Checklist)
			card.Comments = slices.Clone(card.Comments)
			card.Executions = slices.Clone(card.Executions)
			card.ObservedPaths = slices.Clone(card.ObservedPaths)
			card.TouchedPaths = slices.Clone(card.TouchedPaths)
			return card, nil
		}
	}
	return Card{}, ErrCardNotFound
}

// CreateCardInput seeds a new card.
type CreateCardInput struct {
	ProjectID   string   `json:"project_id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Prompt      string   `json:"prompt"`
	Urgency     string   `json:"urgency"`
	TemplateID  string   `json:"template_id"`
	Checklist   []string `json:"checklist"`
	CreatedBy   string   `json:"created_by"`
	// StartStatus allows human creation directly into todo (agents always
	// start at backlog).
	StartStatus string `json:"start_status"`
	// TouchedPaths declares the package-level impact surface at creation time
	// (gate 1 static declaration).
	TouchedPaths []string `json:"touched_paths"`
	// WorkDir selects one of the project's work directories this card targets.
	// Empty defaults to the project's first WorkDir at execution time.
	WorkDir string `json:"work_dir"`
	// Research is the structured investigation asset (方案A: 上下文传递)
	// produced by a planner/PJM card and referenced by a coder card.
	Research *Research `json:"research"`
	// ExternalRequestID is an optional caller-supplied idempotency key. When
	// non-empty, CreateCard de-duplicates on (ExternalRequestID, CreatedBy):
	// a replay returns the card created by the first call, and a replay whose
	// payload differs from the original is rejected with ErrCreateCardConflict.
	ExternalRequestID string `json:"external_request_id"`
}

// createCardFingerprint is the canonical normalized shape of a create request,
// used both to reject a same-key/different-payload replay and as the persisted
// ExternalRequestHash record. Card identity (id/version/timestamps) and all
// mutable state (status, holder, executions, comments) are deliberately
// excluded so a replay still matches after the card has been advanced.
type createCardFingerprint struct {
	ProjectID    string    `json:"project_id"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	Prompt       string    `json:"prompt"`
	Urgency      string    `json:"urgency"`
	TemplateID   string    `json:"template_id"`
	WorkDir      string    `json:"work_dir"`
	StartStatus  string    `json:"start_status"`
	Checklist    []string  `json:"checklist"`
	TouchedPaths []string  `json:"touched_paths"`
	Research     *Research `json:"research"`
}

// hash renders the fingerprint as a stable hex digest. The struct only holds
// plain JSON types, so marshalling cannot fail; an empty string is returned in
// the unreachable error case and simply never matches a recorded hash.
func (f createCardFingerprint) hash() string {
	data, err := json.Marshal(f)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// normalizeChecklistTexts trims each acceptance-criterion line and drops
// empties, preserving order. It is the single normalization point for the
// checklist at create time and mirrors the persisted card.Checklist lines.
func normalizeChecklistTexts(texts []string) []string {
	out := make([]string, 0, len(texts))
	for _, text := range texts {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

// CreateCard adds a card to the ledger. When input.ExternalRequestID is
// non-empty the create is idempotent on (ExternalRequestID, CreatedBy): a
// replay returns the original card untouched, and a replay carrying a
// different payload for the same key fails with ErrCreateCardConflict. The
// lookup, the conflict check and the record write all happen under l.mu, so
// concurrent retries cannot double-create.
func (l *Ledger) CreateCard(input CreateCardInput) (Card, error) {
	title := strings.TrimSpace(input.Title)
	if title == "" {
		return Card{}, fmt.Errorf("taskboard: card title is required")
	}
	requestID := strings.TrimSpace(input.ExternalRequestID)
	createdBy := strings.TrimSpace(input.CreatedBy)
	l.mu.Lock()
	defer l.mu.Unlock()

	// Idempotency short-circuit: resolve the normalized payload hash once so
	// both the replay lookup and the record write agree on the fingerprint.
	var payloadHash string
	if requestID != "" {
		payloadHash = createCardPayloadHash(input, title, createdBy, l)
		if rec, ok := l.findCreateRequestLocked(requestID, createdBy); ok {
			card, err := l.findCardLocked(rec.CardID)
			if err != nil {
				return Card{}, fmt.Errorf("taskboard: idempotent create %q lost its card %q: %w", requestID, rec.CardID, err)
			}
			if rec.PayloadHash != payloadHash {
				return Card{}, fmt.Errorf("%w: request %q", ErrCreateCardConflict, requestID)
			}
			return *card, nil
		}
	}

	projectID := strings.TrimSpace(input.ProjectID)
	if projectID == "" {
		if len(l.data.Projects) == 0 {
			return Card{}, ErrProjectNotFound
		}
		// Default to the built-in project when unset.
		for _, p := range l.data.Projects {
			if p.BuiltIn {
				projectID = p.ID
				break
			}
		}
		if projectID == "" {
			projectID = l.data.Projects[0].ID
		}
	}
	found := false
	for _, p := range l.data.Projects {
		if p.ID == projectID {
			found = true
			break
		}
	}
	if !found {
		return Card{}, ErrProjectNotFound
	}
	now := l.now()
	status := StatusBacklog
	if input.StartStatus == StatusTodo {
		status = StatusTodo
	}
	card := Card{
		ID:                l.nextID("t"),
		ProjectID:         projectID,
		WorkDir:           strings.TrimSpace(input.WorkDir),
		Title:             title,
		Description:       strings.TrimSpace(input.Description),
		Prompt:            strings.TrimSpace(input.Prompt),
		Urgency:           normalizeUrgency(input.Urgency),
		TemplateID:        strings.TrimSpace(input.TemplateID),
		Status:            status,
		TouchedPaths:      normalizeTouchedPaths(input.TouchedPaths),
		ExternalRequestID: requestID,
		Research:          normalizeResearch(input.Research),
		Version:           1,
		CreatedBy:         input.CreatedBy,
		UpdatedBy:         input.CreatedBy,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	for _, text := range normalizeChecklistTexts(input.Checklist) {
		card.Checklist = append(card.Checklist, ChecklistItem{Text: text})
	}
	l.data.Cards = append(l.data.Cards, card)
	if requestID != "" {
		l.data.CreateRequests = append(l.data.CreateRequests, createRequestRecord{
			ExternalRequestID: requestID,
			CreatedBy:         createdBy,
			CardID:            card.ID,
			PayloadHash:       payloadHash,
			CreatedAt:         now,
		})
	}
	if err := l.saveLocked(); err != nil {
		return Card{}, err
	}
	return card, nil
}

// createCardPayloadHash canonicalizes a create request into the persisted
// conflict-detection fingerprint. ProjectID is resolved the same way the create
// path resolves it (explicit value or the built-in/first project default) so a
// replay that omits a now-redundant project_id still matches its original.
func createCardPayloadHash(input CreateCardInput, title, createdBy string, l *Ledger) string {
	projectID := strings.TrimSpace(input.ProjectID)
	if projectID == "" {
		for _, p := range l.data.Projects {
			if p.BuiltIn {
				projectID = p.ID
				break
			}
		}
		if projectID == "" && len(l.data.Projects) > 0 {
			projectID = l.data.Projects[0].ID
		}
	}
	startStatus := StatusBacklog
	if input.StartStatus == StatusTodo {
		startStatus = StatusTodo
	}
	return createCardFingerprint{
		ProjectID:    projectID,
		Title:        title,
		Description:  strings.TrimSpace(input.Description),
		Prompt:       strings.TrimSpace(input.Prompt),
		Urgency:      normalizeUrgency(input.Urgency),
		TemplateID:   strings.TrimSpace(input.TemplateID),
		WorkDir:      strings.TrimSpace(input.WorkDir),
		StartStatus:  startStatus,
		Checklist:    normalizeChecklistTexts(input.Checklist),
		TouchedPaths: normalizeTouchedPaths(input.TouchedPaths),
		Research:     normalizeResearch(input.Research),
	}.hash()
}

// findCreateRequestLocked locates a recorded idempotent create by its
// (request id, created-by) key. Callers must hold l.mu.
func (l *Ledger) findCreateRequestLocked(requestID, createdBy string) (createRequestRecord, bool) {
	for i := range l.data.CreateRequests {
		if l.data.CreateRequests[i].ExternalRequestID == requestID &&
			l.data.CreateRequests[i].CreatedBy == createdBy {
			return l.data.CreateRequests[i], true
		}
	}
	return createRequestRecord{}, false
}

// findCardLocked locates a card by id. Callers must hold l.mu.
func (l *Ledger) findCardLocked(id string) (*Card, error) {
	for i := range l.data.Cards {
		if l.data.Cards[i].ID == id {
			return &l.data.Cards[i], nil
		}
	}
	return nil, ErrCardNotFound
}

// mutateCard is the optimistic-concurrency mutation wrapper: it checks
// ifVersion, applies mutate, bumps version/updatedAt, and persists. Callers
// must hold l.mu.
func (l *Ledger) mutateCard(id string, ifVersion int, actor string, mutate func(*Card) error) (Card, error) {
	card, err := l.findCardLocked(id)
	if err != nil {
		return Card{}, err
	}
	if card.Version != ifVersion {
		return Card{}, fmt.Errorf("%w: card %s at v%d, caller had v%d — pass the current version from get; re-read the card then retry", ErrVersionConflict, id, card.Version, ifVersion)
	}
	if err := mutate(card); err != nil {
		return Card{}, err
	}
	card.Version++
	card.UpdatedBy = actor
	card.UpdatedAt = l.now()
	if err := l.saveLocked(); err != nil {
		return Card{}, err
	}
	return *card, nil
}

// UpdateCardInput carries the editable text fields (agents and humans share
// this; model/execution fields are not agent-writable by design — the M1
// ledger has no such fields yet, M3 adds them read-only to tools).
type UpdateCardInput struct {
	Title        *string   `json:"title"`
	Description  *string   `json:"description"`
	Prompt       *string   `json:"prompt"`
	Urgency      *string   `json:"urgency"`
	Blocked      *bool     `json:"blocked"`
	TemplateID   *string   `json:"template_id"`
	TouchedPaths *[]string `json:"touched_paths"`
	WorkDir      *string   `json:"work_dir"`
	// Checklist, when non-nil, replaces the card's acceptance criteria text in
	// full. Done/evidence state is preserved for items whose text is unchanged
	// (so editing the wording does not silently clear a DoD the executor already
	// satisfied); new/renamed items start unchecked.
	Checklist *[]string `json:"checklist"`
	// Research is the structured investigation asset (方案A: 上下文传递);
	// non-nil replaces the card's research in full.
	Research *Research `json:"research"`
}

// UpdateCard edits a card's text fields under optimistic concurrency.
func (l *Ledger) UpdateCard(id string, ifVersion int, actor string, input UpdateCardInput) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		if input.Title != nil {
			if title := strings.TrimSpace(*input.Title); title != "" {
				card.Title = title
			}
		}
		if input.Description != nil {
			card.Description = strings.TrimSpace(*input.Description)
		}
		if input.Prompt != nil {
			card.Prompt = strings.TrimSpace(*input.Prompt)
		}
		if input.Urgency != nil {
			card.Urgency = normalizeUrgency(*input.Urgency)
		}
		if input.Blocked != nil {
			card.Blocked = *input.Blocked
		}
		if input.TemplateID != nil {
			card.TemplateID = strings.TrimSpace(*input.TemplateID)
		}
		if input.TouchedPaths != nil {
			card.TouchedPaths = normalizeTouchedPaths(*input.TouchedPaths)
		}
		if input.WorkDir != nil {
			card.WorkDir = strings.TrimSpace(*input.WorkDir)
		}
		if input.Checklist != nil {
			card.Checklist = replaceChecklistText(card.Checklist, *input.Checklist)
		}
		if input.Research != nil {
			card.Research = normalizeResearch(input.Research)
		}
		return nil
	})
}

// replaceChecklistText rebuilds a card's checklist from new texts (trimmed,
// blanks dropped), preserving Done/Evidence for items whose text is unchanged
// (so editing the wording does not silently clear a DoD the executor already
// satisfied). New/renamed items start unchecked.
func replaceChecklistText(old []ChecklistItem, texts []string) []ChecklistItem {
	out := make([]ChecklistItem, 0, len(texts))
	for _, raw := range texts {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		item := ChecklistItem{Text: text}
		for _, o := range old {
			if o.Text == text {
				item.Done = o.Done
				item.Evidence = o.Evidence
				break
			}
		}
		out = append(out, item)
	}
	return out
}

// MoveCard transitions a card along the kanban. Protocol gates: done is
// human-only; linear flow only (plus in_review -> todo rejection bounce);
// a held in_progress card cannot be claimed by another owner.
func (l *Ledger) MoveCard(id string, ifVersion int, to, actor string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		to = strings.TrimSpace(to)
		if to == StatusDone {
			return ErrDoneIsHumanOnly
		}
		allowed := false
		for _, next := range allowedTransitions[card.Status] {
			if next == to {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, card.Status, to)
		}
		if card.Status == StatusInProgress && card.Holder != "" && card.Holder != actor && actor != humanActor {
			return fmt.Errorf("%w: %s held by %q", ErrCardHeld, id, card.Holder)
		}
		// Releasing in_progress must not orphan a live worker: an execution that
		// is still running owns the card. Close it first (taskboard action=cancel
		// abandons a run that no longer has an active turn), then move the card.
		if card.Status == StatusInProgress && to == StatusTodo && card.HasRunningExecution() {
			return fmt.Errorf("%w: %s still has a running execution; abandon it first (taskboard action=cancel) before moving it back to todo", ErrRunningExecution, id)
		}
		card.Status = to
		if to == StatusInProgress {
			card.Holder = actor
		} else {
			card.Holder = ""
			// Leaving in_progress closes the run: the execution must not stay
			// running forever (which would block future execute/delete of the
			// card). This is the complementary half of the stuck-card bug.
			closeRunningExecutions(card, ExecutionCompleted, "moved to "+to)
		}
		// Gate 4 merge precheck: when a card enters in_review, compare its impact
		// surface against other active cards and attach the merge-conflict report
		// so a reviewer/PJM can adjudicate before acceptance. No conflict clears
		// any stale report.
		if to == StatusInReview {
			l.attachReviewMergeReport(card)
		}
		return nil
	})
}

func (l *Ledger) attachReviewMergeReport(card *Card) {
	report := checkPathConflictsAgainst(*card, l.activeCardsLocked())
	card.MergeReport = nil
	if report.HasConflicts() {
		card.MergeReport = &report
	}
}

// SubmitEmployeeDelivery records the exact final receipt and opens human review
// in the same ledger update. The caller checked the acceptance evidence at version.
func (l *Ledger) SubmitEmployeeDelivery(cardID string, version int, executionID, turnID, deliveryID string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current, err := l.findCardLocked(cardID)
	if err != nil || current.Deleted {
		return Card{}, ErrCardNotFound
	}
	previous := *current
	card, err := l.mutateCard(cardID, version, "taskboard", func(card *Card) error {
		index := len(card.Executions) - 1
		if index < 0 || card.Blocked || card.Status != StatusInProgress || deliveryID == "" {
			return ErrInvalidTransition
		}
		ex := card.Executions[index]
		if ex.ID != executionID || ex.Status != ExecutionRunning || ex.Host == nil ||
			ex.Host.EmployeeRunID == "" || ex.Host.TurnID != turnID {
			return ErrInvalidTransition
		}
		card.Executions = slices.Clone(card.Executions)
		card.Executions[index].DeliveryID = deliveryID
		card.Status, card.Holder = StatusInReview, ""
		closeRunningExecutions(card, ExecutionCompleted, "submitted for human review")
		l.attachReviewMergeReport(card)
		return nil
	})
	if err != nil {
		*current = previous
	}
	return card, err
}

// CompleteCard is the human-only acceptance gate: in_review -> done. When the
// checklist has unchecked items, force=true acknowledges them (the UI asks
// for confirmation and shows the outstanding count).
func (l *Ledger) CompleteCard(id string, ifVersion int, actor string, force bool) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		if card.Status != StatusInReview {
			return fmt.Errorf("%w: %s -> %s (accept from in_review)", ErrInvalidTransition, card.Status, StatusDone)
		}
		done, total := card.ChecklistProgress()
		if done < total && !force {
			return fmt.Errorf("taskboard: %d/%d checklist items done; pass force to accept anyway", done, total)
		}
		card.Status = StatusDone
		card.Holder = ""
		closeRunningExecutions(card, ExecutionCompleted, "accepted")
		return nil
	})
}

// RejectCard bounces an in_review card back to todo with a reason comment.
func (l *Ledger) RejectCard(id string, ifVersion int, actor, reason string) (Card, error) {
	card, err := l.MoveCard(id, ifVersion, StatusTodo, actor)
	if err != nil {
		return card, err
	}
	if strings.TrimSpace(reason) != "" {
		card, err = l.AddComment(id, card.Version, actor, reason)
		if err != nil {
			return card, err
		}
	}
	return card, nil
}

// AddComment appends a discussion entry (agents treat comments as the latest
// requirements).
func (l *Ledger) AddComment(id string, ifVersion int, author, text string) (Card, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Card{}, fmt.Errorf("taskboard: comment text is required")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, author, func(card *Card) error {
		card.Comments = append(card.Comments, Comment{Author: author, Text: text, CreatedAt: l.now()})
		return nil
	})
}

// ChecklistAdd appends one or more acceptance criteria in a single write.
// A slice keeps a single optimistic-concurrency check for the whole batch, so
// callers can add several items in one call instead of round-tripping per item.
func (l *Ledger) ChecklistAdd(id string, ifVersion int, actor string, texts []string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		added := 0
		for _, text := range texts {
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			if len(card.Checklist) >= 30 {
				return fmt.Errorf("taskboard: checklist capped at 30 items")
			}
			card.Checklist = append(card.Checklist, ChecklistItem{Text: text})
			added++
		}
		if added == 0 {
			return fmt.Errorf("taskboard: checklist item text is required")
		}
		return nil
	})
}

// ChecklistCheck marks item at index done with an evidence note.
func (l *Ledger) ChecklistCheck(id string, ifVersion int, actor string, index int, evidence string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		if index < 0 || index >= len(card.Checklist) {
			return fmt.Errorf("taskboard: checklist index %d out of range (%d items)", index, len(card.Checklist))
		}
		item := &card.Checklist[index]
		item.Done = true
		item.Evidence = strings.TrimSpace(evidence)
		// Attribute the tick. Agents may check items (the lead does, by design),
		// so this records rather than refuses — the reviewer needs to know which
		// items were self-reported and therefore worth re-verifying by hand.
		item.CheckedBy = strings.TrimSpace(actor)
		item.CheckedAt = l.now().UTC().Format(time.RFC3339)
		return nil
	})
}

// ChecklistUncheck clears the done state (and evidence) of item at index.
func (l *Ledger) ChecklistUncheck(id string, ifVersion int, actor string, index int) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		if index < 0 || index >= len(card.Checklist) {
			return fmt.Errorf("taskboard: checklist index %d out of range (%d items)", index, len(card.Checklist))
		}
		item := &card.Checklist[index]
		item.Done = false
		item.Evidence = ""
		// Clearing the verdict must also clear who gave it, or the card would keep
		// claiming an attribution for a check that no longer exists.
		item.CheckedBy = ""
		item.CheckedAt = ""
		return nil
	})
}

// SoftDeleteCard hides a card. Protocol gate: a card with a running execution
// cannot be deleted.
func (l *Ledger) SoftDeleteCard(id string, ifVersion int, actor string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mutateCard(id, ifVersion, actor, func(card *Card) error {
		if card.HasRunningExecution() {
			return ErrRunningExecution
		}
		card.Deleted = true
		card.Holder = ""
		return nil
	})
}

// ---- Execution records (written by the executor, M1-d) ----

// StartExecution appends a running execution and claims the card
// (in_progress + holder) on behalf of the executor session. host (optional)
// records the hosting session for UI jump-to-progress. Executing a card is
// also claiming it: the card transitions to in_progress so the board never
// shows a "backlog/todo card with a running execution" contradiction (the
// disk-vs-memory inconsistency that made stuck runs look like zombies).
func (l *Ledger) StartExecution(cardID, executionID, sessionID, actor string, host *HostRef) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.startExecutionLocked(cardID, executionID, sessionID, actor, host, versionForExecution(l, cardID))
}

// StartExecutionAtVersion commits a previewed dispatch or replays its recorded
// execution. The conflict gate and revision check run under the writer lock.
func (l *Ledger) StartExecutionAtVersion(cardID, executionID, sessionID, actor string, host *HostRef, version int) (Execution, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil || card.Deleted {
		return Execution{}, false, ErrCardNotFound
	}
	for _, execution := range card.Executions {
		if execution.ID == executionID {
			return execution, true, nil
		}
	}
	if card.Blocked || card.Status == StatusDone || card.Status == StatusInReview {
		return Execution{}, false, ErrInvalidTransition
	}
	if err := l.precheckDispatchLocked(*card); err != nil {
		return Execution{}, false, err
	}
	previous := *card
	started, err := l.startExecutionLocked(cardID, executionID, sessionID, actor, host, version)
	if err != nil {
		*card = previous
		return Execution{}, false, err
	}
	return started.Executions[len(started.Executions)-1], false, nil
}

func (l *Ledger) startExecutionLocked(cardID, executionID, sessionID, actor string, host *HostRef, version int) (Card, error) {
	return l.mutateCard(cardID, version, actor, func(card *Card) error {
		if card.HasRunningExecution() {
			return ErrRunningExecution
		}
		execution := Execution{
			ID:        executionID,
			SessionID: sessionID,
			Status:    ExecutionRunning,
			StartedAt: l.now(),
			Host:      host,
			// A freshly started execution has not produced a phase yet.
			UpdatedAt: l.now(),
		}
		if last := len(card.Executions) - 1; last >= 0 && host != nil && host.TurnID != "" {
			previous := card.Executions[last]
			if previous.Host != nil && previous.Host.TurnID != "" &&
				(previous.Status == ExecutionFailed || previous.Status == ExecutionCancelled) {
				execution.RetryOf = previous.ID
			}
		}
		card.Executions = append(card.Executions, execution)
		card.Holder = sessionID
		// Executing a card is claiming it: reflect that in the board status so
		// the ledger's disk state matches the "has a running execution" memory.
		card.Status = StatusInProgress
		return nil
	})
}

// versionForExecution reads the current version for an execution start (the
// executor does not do read-modify-write races with editors; M1 keeps it
// simple by reading under the lock). Callers must hold l.mu.
func versionForExecution(l *Ledger, cardID string) int {
	if card, err := l.findCardLocked(cardID); err == nil {
		return card.Version
	}
	return -1
}

// LinkExecutionDelivery records a successful delivery for the exact host turn.
// Replaying a receipt is safe, including after the card has gone to review.
func (l *Ledger) LinkExecutionDelivery(cardID, sessionID, turnID, deliveryID string) error {
	if sessionID == "" || turnID == "" || deliveryID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil || card.Deleted {
		return nil
	}
	for i, execution := range card.Executions {
		if execution.Host == nil || execution.Host.SessionID != sessionID || execution.Host.TurnID != turnID ||
			execution.SessionID != sessionID || execution.DeliveryID != "" ||
			(execution.Status != ExecutionRunning && execution.Status != ExecutionCompleted) {
			continue
		}
		previous := *card
		_, err := l.mutateCard(cardID, card.Version, "taskboard", func(card *Card) error {
			card.Executions = slices.Clone(card.Executions)
			card.Executions[i].DeliveryID = deliveryID
			return nil
		})
		if err != nil {
			*card = previous
		}
		return err
	}
	return nil
}

// LinkExecutionJob records a child job before its result can be consumed.
func (l *Ledger) LinkExecutionJob(cardID, executionID, sessionID, turnID, jobID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil || card.Deleted {
		return ErrCardNotFound
	}
	for i, run := range card.Executions {
		if run.ID != executionID || run.SessionID != sessionID || run.Host == nil ||
			run.Host.SessionID != sessionID || run.Host.TurnID != turnID {
			continue
		}
		if run.Status != ExecutionRunning {
			return ErrInvalidTransition
		}
		if slices.Contains(run.JobIDs, jobID) {
			return nil
		}
		before := *card
		_, err := l.mutateCard(cardID, card.Version, "taskboard", func(card *Card) error {
			card.Executions = slices.Clone(card.Executions)
			card.Executions[i].JobIDs = append(slices.Clone(run.JobIDs), jobID)
			return nil
		})
		if err != nil {
			*card = before
		}
		return err
	}
	return ErrCardNotFound
}

// SetExecutionJobSession records the isolated execution session's own id
// once the durable subagent materializes it (the id is not available at
// StartExecution time). Idempotent: writing the same id again does not bump
// the card version.
func (l *Ledger) SetExecutionJobSession(cardID, executionID, jobSessionID string) (Card, error) {
	jobSessionID = strings.TrimSpace(jobSessionID)
	if jobSessionID == "" {
		return Card{}, fmt.Errorf("taskboard: job session id is required")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil {
		return Card{}, err
	}
	for i := range card.Executions {
		if card.Executions[i].ID != executionID {
			continue
		}
		if card.Executions[i].JobSessionID == jobSessionID {
			return *card, nil
		}
		card.Executions[i].JobSessionID = jobSessionID
		card.Version++
		card.UpdatedBy = "taskboard"
		card.UpdatedAt = l.now()
		if err := l.saveLocked(); err != nil {
			return Card{}, err
		}
		return *card, nil
	}
	return Card{}, ErrCardNotFound
}

// FinishExecution closes a running execution with a status and summary.
func (l *Ledger) FinishExecution(cardID, executionID, status, summary string) (Card, error) {
	return l.FinishExecutionWithObs(cardID, executionID, status, summary, ExecutionObservation{})
}

// FinishExecutionWithObs closes a running execution with a status/summary and
// unconditionally applies an observation snapshot (stage/error/last-tool) so the
// terminal record carries the "how did it fail" insight along with the end
// state. Overrides every running execution with the same id (there is at most
// one running execution per execution id).
func (l *Ledger) FinishExecutionWithObs(cardID, executionID, status, summary string, obs ExecutionObservation) (Card, error) {
	return l.finishExecution(cardID, executionID, status, summary, obs, false)
}

// CancelBoundExecution closes exactly one desktop attempt. The worker can have
// moved its card to review before returning the final delivery.
func (l *Ledger) CancelBoundExecution(cardID, executionID, reason string) (Card, error) {
	return l.finishExecution(cardID, executionID, ExecutionCancelled, reason,
		ExecutionObservation{Stage: StageInterrupted, ErrorType: ErrTypeCancelled, LastError: reason}, true)
}

// AbandonExecution closes one execution that can no longer make progress and
// releases the card, so the card does not need to be replaced by a hand-made
// continuation card. It is the ledger half of the stuck-card exit.
//
// Two callers, one entry point:
//   - a bound attempt (Host.TurnID set): the signal to a live turn is the
//     executor's, which calls this first to fence the attempt (the same order as
//     CancelBoundExecution: close the row, then signal);
//   - a cold attempt with no bound turn: nothing to signal, so this alone is the
//     complete exit — the execution is closed and the card returns to todo with
//     the holder cleared.
//
// Refused only when there is nothing to abandon: a deleted card, a torn-down
// card, or a run that already delivered its work (that card belongs in review).
func (l *Ledger) AbandonExecution(cardID, executionID, reason string) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil {
		return Card{}, err
	}
	if card.Deleted || card.Status == StatusDone {
		return Card{}, fmt.Errorf("%w: %s -> abandon", ErrInvalidTransition, card.Status)
	}
	index := -1
	for i := range card.Executions {
		if card.Executions[i].ID == executionID {
			index = i
			break
		}
	}
	if index < 0 {
		return Card{}, ErrCardNotFound
	}
	execution := card.Executions[index]
	if execution.DeliveryID != "" {
		return Card{}, fmt.Errorf("%w: execution %s already delivered its work; review the card", ErrInvalidTransition, executionID)
	}
	// Replaying an abandon is a successful no-op, so a retried tool call does not
	// strand the caller on a version conflict.
	//
	// A terminal attempt keeps its recorded outcome: a run that already failed
	// (e.g. with a provider error) is the history the board must show, so abandon
	// only releases the card. Only an attempt that is still marked running gets
	// rewritten to cancelled/abandoned.
	needsClose := execution.Status == ExecutionRunning
	if needsClose {
		previous := *card
		abandoned, err := l.mutateCard(cardID, card.Version, "taskboard", func(card *Card) error {
			card.Executions = slices.Clone(card.Executions)
			card.Executions[index].Status = ExecutionCancelled
			card.Executions[index].Summary = strings.TrimSpace(reason)
			card.Executions[index].EndedAt = l.now()
			card.Executions[index].UpdatedAt = l.now()
			applyObservation(&card.Executions[index], ExecutionObservation{
				Stage: StageInterrupted, ErrorType: ErrTypeAbandoned, LastError: strings.TrimSpace(reason),
			})
			if card.Holder == card.Executions[index].SessionID {
				card.Holder = ""
			}
			return nil
		})
		if err != nil {
			*card = previous
			return Card{}, err
		}
		card = &abandoned
	}
	if card.Status != StatusInProgress {
		return *card, nil
	}
	// The card leaves in_progress only when no other attempt is in flight, so a
	// second running execution is never cut loose by abandoning the first.
	if card.HasRunningExecution() {
		return *card, nil
	}
	return l.mutateCard(cardID, card.Version, "taskboard", func(card *Card) error {
		card.Status = StatusTodo
		card.Holder = ""
		return nil
	})
}

func (l *Ledger) finishExecution(cardID, executionID, status, summary string, obs ExecutionObservation, boundCancel bool) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil {
		return Card{}, err
	}
	version := card.Version
	switch status {
	case ExecutionCompleted, ExecutionFailed, ExecutionCancelled:
	default:
		return Card{}, fmt.Errorf("taskboard: invalid execution status %q", status)
	}
	for i, execution := range card.Executions {
		if execution.ID != executionID {
			continue
		}
		if boundCancel {
			if execution.Host == nil || execution.Host.TurnID == "" || card.Deleted {
				return Card{}, ErrInvalidTransition
			}
			if execution.Status == ExecutionCancelled {
				return *card, nil
			}
			if card.Status == StatusDone || execution.DeliveryID != "" ||
				(execution.Status != ExecutionRunning && execution.Status != ExecutionCompleted) {
				return Card{}, ErrInvalidTransition
			}
		} else if execution.Status != ExecutionRunning {
			continue
		}
		previous := *card
		finished, err := l.mutateCard(cardID, version, "taskboard", func(card *Card) error {
			card.Executions = slices.Clone(card.Executions)
			card.Executions[i].Status = status
			card.Executions[i].Summary = strings.TrimSpace(summary)
			card.Executions[i].EndedAt = l.now()
			card.Executions[i].UpdatedAt = l.now()
			applyObservation(&card.Executions[i], obs)
			if card.Holder == card.Executions[i].SessionID {
				card.Holder = ""
			}
			return nil
		})
		if err != nil {
			*card = previous
		}
		return finished, err
	}
	return Card{}, fmt.Errorf("taskboard: running execution %s not found on card %s", executionID, cardID)
}

// UpdateExecutionObservation writes a live observation snapshot (stage / error
// type / last error / last tool) onto a running execution without finalizing it.
// This is the observability write-back the executor's observe/reconcile path
// calls so the board reflects where the run is stuck or what it last did. It is
// a no-op if the execution is no longer running (the terminal record keeps the
// observation captured at finish time).
func (l *Ledger) UpdateExecutionObservation(cardID, executionID string, obs ExecutionObservation) (Card, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	card, err := l.findCardLocked(cardID)
	if err != nil {
		return Card{}, err
	}
	version := card.Version
	return l.mutateCard(cardID, version, "taskboard", func(card *Card) error {
		for i := range card.Executions {
			if card.Executions[i].ID != executionID || card.Executions[i].Status != ExecutionRunning {
				continue
			}
			applyObservation(&card.Executions[i], obs)
			card.Executions[i].UpdatedAt = l.now()
			return nil
		}
		return fmt.Errorf("taskboard: running execution %s not found on card %s", executionID, cardID)
	})
}

// applyObservation writes only the non-empty fields of a snapshot onto an
// execution record, so a partial observation never clobbers a prior value with
// an empty string (e.g. a later "idle" stage must not wipe a last error).
func applyObservation(ex *Execution, obs ExecutionObservation) {
	if ex == nil {
		return
	}
	if strings.TrimSpace(obs.Stage) != "" {
		ex.Stage = strings.TrimSpace(obs.Stage)
	}
	if strings.TrimSpace(obs.ErrorType) != "" {
		ex.ErrorType = strings.TrimSpace(obs.ErrorType)
	}
	if strings.TrimSpace(obs.LastError) != "" {
		ex.LastError = strings.TrimSpace(obs.LastError)
	} else if obs.ErrorType != "" {
		// error bucket without a message keeps the existing last error.
	}
	if strings.TrimSpace(obs.LastTool) != "" {
		ex.LastTool = strings.TrimSpace(obs.LastTool)
	}
}

// closeRunningExecutions marks every still-running execution on the card as
// finished with the given status/summary and clears the holder when it matches
// an execution session. Called when a card leaves in_progress (manual move or
// acceptance), so a run can never linger in the running state forever — which
// would otherwise leave the card permanently un-executable and undeletable.
func closeRunningExecutions(card *Card, status, summary string) {
	if card == nil {
		return
	}
	now := time.Now()
	for i := range card.Executions {
		if card.Executions[i].Status != ExecutionRunning {
			continue
		}
		card.Executions[i].Status = status
		card.Executions[i].Summary = strings.TrimSpace(summary)
		card.Executions[i].EndedAt = now
		if card.Holder == card.Executions[i].SessionID {
			card.Holder = ""
		}
	}
}
