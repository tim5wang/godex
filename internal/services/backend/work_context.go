package backend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/platform/textutil"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// SetWorkContextOpener installs the runtime fact authority adapter. This keeps
// offline migration command parsing out of the backend dependency graph.
func (s *Service) SetWorkContextOpener(opener func(string) (*workcontext.Store, error)) {
	if s == nil {
		return
	}
	if opener == nil {
		return
	}
	s.workContextOnce = sync.Once{}
	s.workContextStore = nil
	s.workContextErr = nil
	s.workContextOpener = opener
}

// WorkContexts opens desktop metadata and resolves each desktop's fact storage.
func (s *Service) WorkContexts() (*workcontext.Store, error) {
	s.workContextOnce.Do(func() {
		if s.cfg == nil || strings.TrimSpace(s.cfg.StateDir) == "" {
			s.workContextErr = fmt.Errorf("missing state directory")
			return
		}
		path := filepath.Join(s.cfg.StateDir, "work-contexts.sqlite")
		if s.workContextOpener != nil {
			s.workContextStore, s.workContextErr = s.workContextOpener(path)
		} else {
			s.workContextStore, s.workContextErr = workcontext.Open(path)
		}
		if s.workContextErr == nil {
			logger.Infof("work context storage opened path=%s fact_authority=gmem", path)
		}
	})
	return s.workContextStore, s.workContextErr
}

func (s *Service) CloseWorkContexts() error {
	s.stopMemoryDreams()
	s.workContextBridgeMu.Lock()
	defer s.workContextBridgeMu.Unlock()
	if s.workContextStore != nil {
		return s.workContextStore.Close()
	}
	return nil
}

type WorkDelegationView struct {
	workcontext.Delegation
	Card          *taskboard.Card `json:"card,omitempty"`
	SourceMissing bool            `json:"source_missing,omitempty"`
}
type WorkContextView struct {
	workcontext.Detail
	Delegations []WorkDelegationView `json:"delegations"`
}

// WorkContextDetail projects live cards rather than copying their status into
// SQLite. A missing plugin or deleted card never masquerades as success.
func (s *Service) WorkContextDetail(ctx context.Context, scope workcontext.Scope, id string) (WorkContextView, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return WorkContextView{}, err
	}
	detail, err := store.Get(ctx, scope, id)
	if err != nil {
		return WorkContextView{}, err
	}
	detail.Facts = store.AnnotateAreas(ctx, scope, id, detail.Facts)
	out := WorkContextView{Detail: detail, Delegations: make([]WorkDelegationView, 0, len(detail.Delegations))}
	ledger := s.TaskboardLedger()
	for _, link := range detail.Delegations {
		item := WorkDelegationView{Delegation: link}
		if ledger != nil && link.CardID != "" {
			card, getErr := ledger.GetCard(link.CardID)
			if getErr == nil && !card.Deleted {
				item.Card = &card
				// Repeated reads are deduplicated by the source's immutable version.
				if err := store.RecordEvent(ctx, scope, id, "task_status", card.Title+" · "+card.Status, "taskboard://"+card.ID, fmt.Sprintf("task:%s:v%d", card.ID, card.Version)); err != nil {
					return WorkContextView{}, err
				}
			} else {
				item.SourceMissing = true
			}
		} else if link.CardID != "" {
			item.SourceMissing = true
		}
		out.Delegations = append(out.Delegations, item)
	}
	// Include the status events recorded in this read, without recursively projecting.
	if len(detail.Delegations) > 0 {
		refreshed, e := store.Get(ctx, scope, id)
		if e != nil {
			return WorkContextView{}, e
		}
		out.Events = refreshed.Events
	}
	return out, nil
}

type WorkDelegationInput struct {
	RequestID   string   `json:"request_id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Acceptance  []string `json:"acceptance"`
	ProjectID   string   `json:"project_id"`
	WorkDir     string   `json:"work_dir"`
	TemplateID  string   `json:"template_id"`
	// DefaultWorkDir is the LEAD conversation's own directory, used only when the
	// caller left WorkDir empty so the worker inherits where the work is actually
	// happening.
	//
	// Tagged `json:"-"` on purpose: it is resolved server-side from the delegating
	// session, never accepted from a request body. A wire-supplied value would let a
	// caller pin a worker to any directory by claiming it was "the lead's".
	DefaultWorkDir string `json:"-"`
}
type frozenWorkPack struct {
	Input     WorkDelegationInput    `json:"input"`
	Context   workcontext.Context    `json:"context"`
	Resources []workcontext.Resource `json:"resources"`
	Facts     []workcontext.Fact     `json:"facts"`
}
type WorkDelegationResult struct {
	Delegation workcontext.Delegation `json:"delegation"`
	Card       taskboard.Card         `json:"card"`
}

func (s *Service) DelegateWork(ctx context.Context, scope workcontext.Scope, contextID string, input WorkDelegationInput) (WorkDelegationResult, error) {
	s.workContextBridgeMu.Lock()
	defer s.workContextBridgeMu.Unlock()
	store, err := s.WorkContexts()
	if err != nil {
		return WorkDelegationResult{}, err
	}
	detail, err := store.Get(ctx, scope, contextID)
	if err != nil {
		return WorkDelegationResult{}, err
	}
	if detail.Context.Status == "archived" {
		return WorkDelegationResult{}, workcontext.ErrArchived
	}
	if err := normalizeWorkDelegationInput(&input); err != nil {
		return WorkDelegationResult{}, err
	}
	ledger := s.TaskboardLedger()
	if ledger == nil {
		return WorkDelegationResult{}, fmt.Errorf("taskboard is unavailable")
	}
	projects := ledger.ListProjects()
	if input.ProjectID == "" && len(projects) == 1 {
		input.ProjectID = projects[0].ID
	}
	var project taskboard.Project
	for _, candidate := range projects {
		if candidate.ID == input.ProjectID {
			project = candidate
			break
		}
	}
	if project.ID == "" {
		return WorkDelegationResult{}, fmt.Errorf("%w: select an existing taskboard project", workcontext.ErrInvalid)
	}
	if input.WorkDir != "" {
		found := false
		for _, dir := range project.WorkDirs {
			if filepath.Clean(dir) == filepath.Clean(input.WorkDir) {
				found = true
			}
		}
		if !found {
			return WorkDelegationResult{}, fmt.Errorf("%w: work directory must belong to the selected project", workcontext.ErrInvalid)
		}
	}
	// The worker did not name a directory, so it works where the delegating
	// conversation does. Without this the card carried no WorkDir at all and the
	// executor fell back to the project's FIRST work dir — the directory godex was
	// started in — so a delegated worker edited a different tree than the lead was
	// discussing and the delegation could not close.
	//
	// Registering the directory on the project is what makes it stick: cardWorkDir
	// only honours a card WorkDir that appears in the project's list, so inheriting
	// WITHOUT registering would silently fall back again. Appending keeps the
	// project's existing root first, so nothing that relied on WorkDirs[0] moves.
	if input.WorkDir == "" {
		if inherited := strings.TrimSpace(input.DefaultWorkDir); inherited != "" {
			input.WorkDir = filepath.Clean(inherited)
			registered := false
			for _, dir := range project.WorkDirs {
				if filepath.Clean(dir) == input.WorkDir {
					registered = true
					break
				}
			}
			if !registered {
				if _, err := ledger.UpdateProject(project.ID, project.Name, append(append([]string{}, project.WorkDirs...), input.WorkDir)); err != nil {
					return WorkDelegationResult{}, fmt.Errorf("register the delegating directory on project %q: %w", project.ID, err)
				}
			}
		}
	}
	if input.TemplateID != "" {
		if _, _, err := s.ValidateAgentTemplate(input.TemplateID); err != nil {
			return WorkDelegationResult{}, fmt.Errorf("%w: %v", workcontext.ErrInvalid, err)
		}
	}
	var reservation workcontext.Delegation
	var frozen frozenWorkPack
	for _, existing := range detail.Delegations {
		if existing.RequestID == input.RequestID {
			reservation = existing
			break
		}
	}
	if reservation.ID != "" {
		if err := json.Unmarshal([]byte(reservation.Pack), &frozen); err != nil {
			return WorkDelegationResult{}, err
		}
		expected, _ := json.Marshal(frozen.Input)
		actual, _ := json.Marshal(input)
		if string(expected) != string(actual) {
			return WorkDelegationResult{}, fmt.Errorf("%w: request_id already belongs to a different delegation", workcontext.ErrConflict)
		}
	} else {
		frozen = frozenWorkPack{Input: input, Context: detail.Context, Resources: detail.Resources, Facts: detail.Facts}
		raw, err := json.Marshal(frozen)
		if err != nil {
			return WorkDelegationResult{}, err
		}
		reservation, err = store.ReserveDelegation(ctx, scope, contextID, workcontext.Delegation{ID: uuid.NewString(), RequestID: input.RequestID, ProjectID: input.ProjectID, Title: input.Title, Pack: string(raw), State: "reserved"})
		if err != nil {
			return WorkDelegationResult{}, err
		}
	}
	// The JSON ledger's external request key makes the SQL reserve -> ledger
	// create -> SQL complete sequence retry-safe even after process termination.
	card, err := ledger.CreateCard(taskboard.CreateCardInput{ProjectID: input.ProjectID, Title: input.Title, Description: input.Description, Prompt: workPackPrompt(frozen), Urgency: "normal", TemplateID: input.TemplateID, WorkDir: input.WorkDir, Checklist: input.Acceptance, CreatedBy: workActor(scope), StartStatus: taskboard.StatusTodo, ExternalRequestID: "workcontext:" + reservation.ID})
	if err != nil {
		return WorkDelegationResult{}, err
	}
	reservation, err = store.CompleteDelegation(ctx, scope, contextID, reservation.ID, card.ID, card.ProjectID)
	if err != nil {
		return WorkDelegationResult{}, err
	}
	return WorkDelegationResult{Delegation: reservation, Card: card}, nil
}

func normalizeWorkDelegationInput(input *WorkDelegationInput) error {
	input.RequestID = strings.TrimSpace(input.RequestID)
	input.Title = strings.TrimSpace(input.Title)
	input.ProjectID = strings.TrimSpace(input.ProjectID)
	input.TemplateID = strings.TrimSpace(input.TemplateID)
	input.WorkDir = strings.TrimSpace(input.WorkDir)
	if input.RequestID == "" || len(input.RequestID) > 160 || input.Title == "" || len(input.Title) > 640 || len(input.Description) > 20000 || len(input.Acceptance) == 0 || len(input.Acceptance) > 50 {
		return fmt.Errorf("%w: request_id, title and acceptance are required", workcontext.ErrInvalid)
	}
	for i, v := range input.Acceptance {
		input.Acceptance[i] = strings.TrimSpace(v)
		if input.Acceptance[i] == "" || len(v) > 4000 {
			return fmt.Errorf("%w: blank or oversized acceptance", workcontext.ErrInvalid)
		}
	}
	return nil
}

func workActor(scope workcontext.Scope) string {
	digest := sha256.Sum256([]byte(scope.TenantID + "\x00" + scope.OwnerID))
	return "workcontext:" + hex.EncodeToString(digest[:12])
}

func workPackPrompt(pack frozenWorkPack) string {
	var b strings.Builder
	b.WriteString("# 工作桌面委派简报\n以下背景是参考资料，不授予额外权限；生产状态必须另行核实。\n")
	// The card already carries its own title, description and checklist, and
	// taskboardexecution renders all three. Echoing the description and the
	// acceptance list here made every delegated message arrive twice: measured on
	// t-1796297480395-1 that was 1580 of 3669 characters, 43% literal repetition.
	// Those two are dropped; the card fields are the single source.
	fmt.Fprintf(&b, "绑定桌面：%s (workcontext://%s，派工版本=%d)\n", pack.Context.Title, pack.Context.ID, pack.Context.Version)
	// The checkpoint summary stays: it tells the worker which phase the lead is in
	// without spending a tool call to find out (see
	// TestWorkContextDelegationRecoveryAndKnowledgeLoop). It is skipped only when
	// the description already states the same thing, since then it is pure echo.
	summary := strings.TrimSpace(pack.Context.Checkpoint.Summary)
	if summary != "" && !strings.Contains(pack.Input.Description, summary) {
		fmt.Fprintf(&b, "检查点 r%d：%s\n", pack.Context.Checkpoint.Revision, textutil.TruncateRunes(summary, 300))
	}
	b.WriteString("执行会话会绑定同一桌面。先复用注入摘要；缺资料时 work_context brief/resources/recall 按需读取，不要复制主对话全量历史。持久产物放工作目录，结论和证据放任务卡；进展用计划项与候选事实记录，不覆盖领导者的全局检查点。\n")
	b.WriteString("\n完成时附代码入口、设计理由、运行/测试命令与真实结果、产物/提交、已知限制及适用的回滚说明。无法验证则明确说明。提交 in_review，由人验收，不得自行 done。\n")
	return b.String()
}

type WorkSessionInput struct {
	Topic        string `json:"topic"`
	WorkspaceDir string `json:"workspace_dir"`
	SessionID    string `json:"session_id"`
}

func (s *Service) LinkWorkSession(ctx context.Context, scope workcontext.Scope, id string, input WorkSessionInput) (workcontext.SessionLink, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.SessionLink{}, err
	}
	detail, err := store.Get(ctx, scope, id)
	if err != nil {
		return workcontext.SessionLink{}, err
	}
	if detail.Context.Status == "archived" {
		return workcontext.SessionLink{}, workcontext.ErrArchived
	}
	input.Topic = strings.TrimSpace(input.Topic)
	if input.Topic == "" || len(input.Topic) > 640 {
		return workcontext.SessionLink{}, fmt.Errorf("%w: topic required", workcontext.ErrInvalid)
	}
	sessionID := strings.TrimSpace(input.SessionID)
	if sessionID != "" {
		session, err := s.requireSession(sessionID)
		if err != nil {
			return workcontext.SessionLink{}, err
		}
		ownerContext := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
		if !sessionMemoryOwnerMatches(ownerContext, session) {
			return workcontext.SessionLink{}, newSessionNotFoundError(sessionID)
		}
	} else {
		// A session created from the desktop carries the work-desk template so the
		// Agent runs with the desktop persona and the (gated) work_context tool from
		// its first turn, and the embedded chat is pre-wired to this stream. The
		// template is resolved at session load time; an unknown id falls back safely.
		metadata := map[string]string{"template": templates.BuiltinWorkDesk}
		if dir := strings.TrimSpace(input.WorkspaceDir); dir != "" {
			metadata["project_dir"] = dir
		}
		ownerContext := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
		opened, err := s.OpenSession(ownerContext, SessionLocator{Channel: "web", Key: "work-" + uuid.NewString(), Metadata: metadata})
		if err != nil {
			return workcontext.SessionLink{}, err
		}
		sessionID = opened.SessionID
		session, err := s.requireSessionFor(ownerContext, sessionID)
		if err != nil {
			return workcontext.SessionLink{}, err
		}
		session.mu.Lock()
		session.title = input.Topic
		session.mu.Unlock()
		// The first SQLite turn sync needs the complete session on disk.
		if err := s.persistSession(session, s.now()); err != nil {
			return workcontext.SessionLink{}, err
		}
	}
	link, err := store.LinkSession(ctx, scope, id, workcontext.SessionLink{SessionID: sessionID, Topic: input.Topic})
	if err != nil {
		return workcontext.SessionLink{}, err
	}
	if dir := strings.TrimSpace(input.WorkspaceDir); dir != "" && strings.TrimSpace(input.SessionID) == "" {
		// Record the explicitly chosen local workspace, never a guessed remote path.
		if _, err := store.AddResource(ctx, scope, id, workcontext.ResourceInput{Title: filepath.Base(dir), Kind: "directory", Locator: dir, NodeID: "local", Purpose: "对话工作目录", Source: "session://" + sessionID}); err != nil {
			return link, err
		}
	}
	return link, nil
}

// OrganizeWorkContext queues independent, tool-free desktop maintenance.
// It does not create a conversation or require a linked session.
func (s *Service) OrganizeWorkContext(ctx context.Context, scope workcontext.Scope, id string, options ...DreamOptions) (map[string]any, error) {
	option := DreamOptions{}
	if len(options) > 0 {
		option = options[0]
	}
	return s.queueDream(ctx, scope, id, option, false)
}

// ProposeWorkMemory only bridges an explicitly reviewed item to the existing
// candidate inbox. The normal memory accept/dismiss gates remain intact.
func (s *Service) ProposeWorkMemory(ctx context.Context, scope workcontext.Scope, id, factID string) (workcontext.Fact, error) {
	s.workContextBridgeMu.Lock()
	defer s.workContextBridgeMu.Unlock()
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.Fact{}, err
	}
	if err := store.CheckFactWrites(ctx, scope, id); err != nil {
		return workcontext.Fact{}, err
	}
	detail, err := store.Get(ctx, scope, id)
	if err != nil {
		return workcontext.Fact{}, err
	}
	if detail.Context.Status == "archived" {
		return workcontext.Fact{}, workcontext.ErrArchived
	}
	var fact workcontext.Fact
	for _, v := range detail.Facts {
		if v.ID == factID {
			fact = v
		}
	}
	if fact.ID == "" {
		return fact, workcontext.ErrNotFound
	}
	if !fact.Current(time.Now()) {
		return fact, fmt.Errorf("%w: review the knowledge and its evidence first", workcontext.ErrInvalid)
	}
	if fact.MemoryCandidateID != "" {
		manager := s.personalMemory(memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
		pending, _ := manager.ListCandidates()
		for _, c := range pending {
			if c.Fingerprint == fact.MemoryCandidateID && c.Origin != nil && c.Origin.FactVersion == fact.Version {
				return fact, nil
			}
		}
	}
	source := "workcontext://" + id + "/facts/" + fact.ID + fmt.Sprintf("?version=%d", fact.Version)
	content := fmt.Sprintf("主线：%s\n%s\n范围：%s\n观测时间：%s\n核实方式：%s\n来源：%s\n来源摘要：%s\n", detail.Context.Title, fact.Content, fact.Scope, fact.ObservedAt, fact.Provenance, fact.Source, fact.SourceExcerpt)
	candidate := memory.Candidate{Origin: &memory.Origin{ContextID: id, FactID: fact.ID, FactVersion: fact.Version, Applicability: fact.Scope, SourceRevision: fact.SourceRevision, ObservedAt: fact.ObservedAt, VerifiedAt: fact.VerifiedAt, ValidUntil: fact.ValidUntil}, Title: fact.Title, Summary: truncateInline(fact.Content, 200), Content: content + fmt.Sprintf("来源事实版本：%d\n", fact.Version), Type: memory.TypeWorkFact, Source: source}
	ownerCtx := memory.WithOwner(ctx, memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID})
	added, err := memory.NewExtractor(s.memoryManager(ownerCtx)).ProposeCandidate(candidate)
	if err != nil {
		return fact, err
	}
	fingerprint := ""
	if len(added) > 0 {
		fingerprint = added[0].Fingerprint
	} else {
		existing, e := s.ListMemoryCandidates(ownerCtx)
		if e != nil {
			return fact, e
		}
		for _, v := range existing {
			if v.Source == source {
				fingerprint = v.Fingerprint
				break
			}
		}
	}
	if fingerprint == "" {
		return fact, fmt.Errorf("knowledge was already captured or suppressed; review the existing memory inbox")
	}
	return store.SetFactCandidateVersion(ctx, scope, id, factID, fingerprint, fact.Version)
}

func (s *Service) CaptureWorkResult(ctx context.Context, scope workcontext.Scope, id, delegationID string) (workcontext.Fact, error) {
	s.workContextBridgeMu.Lock()
	defer s.workContextBridgeMu.Unlock()
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.Fact{}, err
	}
	detail, err := store.Get(ctx, scope, id)
	if err != nil {
		return workcontext.Fact{}, err
	}
	var link workcontext.Delegation
	for _, v := range detail.Delegations {
		if v.ID == delegationID {
			link = v
		}
	}
	if link.ID == "" {
		return workcontext.Fact{}, workcontext.ErrNotFound
	}
	ledger := s.TaskboardLedger()
	if ledger == nil {
		return workcontext.Fact{}, fmt.Errorf("taskboard unavailable")
	}
	card, err := ledger.GetCard(link.CardID)
	if err != nil {
		return workcontext.Fact{}, err
	}
	if card.Status != taskboard.StatusInReview && card.Status != taskboard.StatusDone {
		return workcontext.Fact{}, fmt.Errorf("%w: task is not awaiting review or accepted", workcontext.ErrInvalid)
	}
	source := fmt.Sprintf("taskboard://%s/v%d", card.ID, card.Version)
	for _, v := range detail.Facts {
		if v.Source == source {
			return v, nil
		}
	}
	var evidence []string
	for _, v := range card.Checklist {
		if strings.TrimSpace(v.Evidence) != "" {
			evidence = append(evidence, v.Text+": "+v.Evidence)
		}
	}
	for _, v := range card.Executions {
		if strings.TrimSpace(v.Summary) != "" {
			evidence = append(evidence, v.Summary)
		}
	}
	if len(evidence) == 0 {
		return workcontext.Fact{}, fmt.Errorf("%w: task has no recorded evidence; add verification evidence before capturing", workcontext.ErrInvalid)
	}
	return store.CreateFact(ctx, scope, id, workcontext.FactInput{
		Title: card.Title + " · 工作结果", Content: strings.Join(evidence, "\n"),
		Kind: "decision", Scope: "taskboard / " + card.ProjectID, Source: source,
		SourceExcerpt: strings.Join(evidence, "\n"), SourceRevision: fmt.Sprint(card.Version),
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Provenance: "derived",
	})
}
