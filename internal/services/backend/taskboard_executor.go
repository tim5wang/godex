package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
)

// TaskboardExecutor runs one card in a dedicated execution session pinned to
// the card's agent template (M3, design decision Q1=B). The execution session
// is keyed by card id (channel "taskboard", key "card-<id>") so every
// execution of the same card reuses one conversation: its messages, tool
// calls, reasoning and file edits ARE the chat history — fully observable,
// no durable-subagent black box, no separate LLM connection (so no
// gateway/auth failure surface).
//
// Design: Execute() opens (or reuses) the card's execution session with the
// card's template in the locator metadata (load.go applies it via
// ApplyTemplate), guarantees the taskboard tool stays callable on top of the
// template's exact tool set, records the execution (running, host = the
// execution session itself), and submits the card workload as a message into
// that session. The agent is expected to claim the card (taskboard
// action=move → in_progress), do the work, and move it to in_review for
// human acceptance — all visible in the execution session feed.
type TaskboardExecutor struct {
	service *Service
	ledger  *taskboard.Ledger
}

// taskboardSessionChannel is the session channel used for card execution
// sessions so they group apart from web/local chats in the sessions rail.
const taskboardSessionChannel = "taskboard"

// NewTaskboardExecutor wires the executor against the backend service and
// the shared taskboard ledger.
func NewTaskboardExecutor(service *Service, ledger *taskboard.Ledger) *TaskboardExecutor {
	return &TaskboardExecutor{service: service, ledger: ledger}
}

// Execute opens (or reuses) the card's template-pinned execution session and
// submits the card workload into it. Returns the execution id and the
// execution session id (the jump-to-progress target lives in that
// conversation). Unlike the pre-M3 host dispatch, no other live session is
// required.
func (e *TaskboardExecutor) Execute(ctx context.Context, card taskboard.Card) (string, string, error) {
	plan, err := e.prepareDispatch(ctx, card)
	if err != nil {
		return "", "", err
	}
	executionID := "exec-" + card.ID + "-" + e.service.now().Format("20060102150405.000")
	execution, err := e.executeDispatchPlan(ctx, card, plan, executionID, false)
	return execution.ID, execution.SessionID, err
}

type taskboardDispatchPlan struct {
	CardID           string `json:"card_id"`
	Version          int    `json:"card_version"`
	WorkDir          string `json:"work_dir"`
	TemplateID       string `json:"template_id,omitempty"`
	TemplateRevision string `json:"template_revision,omitempty"`

	store           *workcontext.Store
	scope           workcontext.Scope
	desktopID       string
	desktopArchived bool
	template        templates.AgentTemplate
}

func (e *TaskboardExecutor) prepareDispatch(ctx context.Context, card taskboard.Card) (taskboardDispatchPlan, error) {
	rootDir := e.cardWorkDir(card)
	// Resolve ownership from the persisted desktop delegation, not card prose.
	store, err := e.service.WorkContexts()
	if err != nil {
		return taskboardDispatchPlan{}, err
	}
	workScope, workID, bindErr := store.DelegationBinding(ctx, card.ID)
	var archived bool
	if bindErr != nil && !errors.Is(bindErr, workcontext.ErrNotFound) {
		return taskboardDispatchPlan{}, bindErr
	}
	// Ownership travels with the delegation, so it is checked BEFORE anything reads
	// desktop state on this card's behalf.
	if workID != "" {
		owner := memory.Owner{TenantID: workScope.TenantID, UserID: workScope.OwnerID}
		if caller, ok := memory.OwnerFromContext(ctx); ok && caller != owner {
			return taskboardDispatchPlan{}, workcontext.ErrNotFound
		}
		if card.CreatedBy != workActor(workScope) {
			return taskboardDispatchPlan{}, workcontext.ErrConflict
		}
		desktop, err := store.PromptState(ctx, workScope, workID)
		if err != nil {
			return taskboardDispatchPlan{}, err
		}
		archived = desktop.Context.Status == "archived"
		ctx = memory.WithOwner(ctx, owner)
	}
	// A delegated card with no explicit WorkDir must run where its LEAD conversation
	// runs, not in the project's first work dir (which is the directory the service
	// was started in).
	//
	// Resolved HERE, at execution, and not only when the delegation was created: a
	// delegation with no ready worker waits as a card (delegate reports
	// started=false), and dispatch executes it later — possibly long after, possibly
	// on a card created before any of this existed. Fixing only the delegate moment
	// left those executions falling back to WorkDirs[0], which is the reported bug:
	// the lead was discussing one tree and the worker edited another.
	//
	// Deliberately after the ownership checks: resolving the lead directory reads
	// desktop state, and a caller that may not execute this card must not be able to
	// make the service touch it. Best-effort by design — no lead directory (or an
	// unreadable delegation) keeps the existing card/project resolution rather than
	// failing the dispatch.
	if workID != "" && strings.TrimSpace(card.WorkDir) == "" {
		if lead := e.service.LeadProjectDir(ctx, workScope, workID); lead != "" {
			rootDir = lead
		}
	}
	// Keep the dispatch conflict gate on the shared execution funnel, including
	// callers that dispatch through work_context rather than the taskboard tool.
	if err := e.ledger.PrecheckDispatchConflicts(card); err != nil {
		return taskboardDispatchPlan{}, err
	}
	templateID := strings.TrimSpace(card.TemplateID)
	var resolvedTemplate templates.AgentTemplate
	var templateRevision string
	if templateID != "" {
		template, _, err := e.service.ValidateAgentTemplate(templateID)
		if err != nil {
			return taskboardDispatchPlan{}, fmt.Errorf("taskboard: agent template %q is unavailable: %w", templateID, err)
		}
		resolvedTemplate = template
		templateRevision = templates.TemplateRevision(template)
	}

	return taskboardDispatchPlan{
		CardID: card.ID, Version: card.Version, WorkDir: rootDir, TemplateID: templateID, TemplateRevision: templateRevision,
		store: store, scope: workScope, desktopID: workID, desktopArchived: archived, template: resolvedTemplate,
	}, nil
}

func (e *TaskboardExecutor) executeDispatchPlan(ctx context.Context, card taskboard.Card, plan taskboardDispatchPlan, executionID string, previewed bool) (taskboard.Execution, error) {
	rootDir, templateID := plan.WorkDir, plan.TemplateID
	workID, workScope := plan.desktopID, plan.scope
	if workID != "" {
		ctx = memory.WithOwner(ctx, memory.Owner{TenantID: workScope.TenantID, UserID: workScope.OwnerID})
	}

	locator := SessionLocator{
		Channel:  taskboardSessionChannel,
		Key:      "card-" + card.ID,
		Metadata: map[string]string{},
	}
	if rootDir != "" {
		locator.Metadata[sessionProjectDirMetadataKey] = rootDir
	}
	if templateID != "" {
		locator.Metadata["template"] = templateID
	}

	opened, err := e.service.OpenSession(ctx, locator)
	if err != nil {
		return taskboard.Execution{}, fmt.Errorf("taskboard: 打开执行会话失败: %w", err)
	}
	sessionID := opened.SessionID
	session, err := e.service.requireSessionFor(ctx, sessionID)
	if err != nil {
		return taskboard.Execution{}, err
	}
	var release func()
	if previewed {
		var acquired bool
		release, acquired = session.tryAcquire()
		if !acquired {
			if current, err := e.ledger.GetCard(card.ID); err == nil {
				if execution, found := findExecution(current, executionID); found {
					return execution, nil
				}
			}
			return taskboard.Execution{}, newSessionBusyError(sessionID)
		}
		defer func() {
			if release != nil {
				release()
				e.service.startQueuedTurns(session)
			}
		}()
	}
	if workID != "" {
		if _, err := plan.store.LinkSession(ctx, workScope, workID, workcontext.SessionLink{SessionID: sessionID, Topic: card.Title, Role: "worker"}); err != nil {
			return taskboard.Execution{}, fmt.Errorf("taskboard: bind execution to work desktop: %w", err)
		}
	}
	// A card keeps one stable execution session. If PJM explicitly changes the
	// template on a later dispatch, apply the new template to that reused
	// session as well as persisting it in the locator.
	if !previewed && templateID != "" && strings.TrimSpace(opened.Locator.Metadata["template"]) != templateID {
		if err := e.service.ApplyTemplateToSession(sessionID, templateID); err != nil {
			return taskboard.Execution{}, fmt.Errorf("taskboard: apply agent template %q: %w", templateID, err)
		}
	}

	hostRef := &taskboard.HostRef{
		SessionID:  sessionID,
		Channel:    taskboardSessionChannel,
		Key:        "card-" + card.ID,
		ProjectDir: rootDir,
	}
	execution := taskboard.Execution{ID: executionID, SessionID: sessionID, Status: taskboard.ExecutionRunning, Host: hostRef}
	if previewed {
		if err := e.service.ensureDispatchBaseline(ctx, session); err != nil {
			return taskboard.Execution{}, fmt.Errorf("taskboard: persist worker session before dispatch: %w", err)
		}
		// Reserve the exact turn before committing the execution and before the
		// worker can call the model. Queue items can be steered into other turns.
		hostRef.TurnID = session.nextTurnID(e.service.now())
		var replay bool
		execution, replay, err = e.ledger.StartExecutionAtVersion(card.ID, executionID, sessionID, "taskboard", hostRef, plan.Version)
		if err != nil {
			if errors.Is(err, taskboard.ErrPathConflict) {
				err = taskboard.ErrPathConflict
			}
			return taskboard.Execution{}, err
		}
		if replay {
			return execution, nil
		}
	} else if _, err := e.ledger.StartExecution(card.ID, executionID, sessionID, "taskboard", hostRef); err != nil {
		return taskboard.Execution{}, err
	}
	if session.agent != nil {
		if previewed && templateID != "" {
			// Use the payload that matched the preview even if the registry changed
			// during session open or the worker was already loaded at an older revision.
			session.applyTemplate(plan.template)
		}
		// Keep the taskboard tool available on top of the template's exact set.
		session.agent.ActivateBundles("task_board")
	}
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, sessionID, "taskboard", executionPrompt(card, rootDir), e.service.now(), map[string]string{
		taskboardCardIDMetadataKey: card.ID,
		taskboardTitleMetadataKey:  card.Title,
	})
	if previewed {
		releaseTurn := release
		release = nil // The async submit now owns the gate.
		_, err = e.service.submitAsyncWithGate(context.Background(), session, envelope, releaseTurn, hostRef.TurnID)
	} else {
		_, err = e.service.SubmitAsync(ctx, sessionID, envelope, SubmitOptions{QueueMode: QueueModeFollowUp})
	}
	if err != nil {
		_, _ = e.ledger.FinishExecution(card.ID, executionID, taskboard.ExecutionCancelled, "投递到会话失败")
		if previewed {
			e.service.startQueuedTurns(session)
		}
		return taskboard.Execution{}, fmt.Errorf("taskboard: 投递执行任务到会话 %s 失败: %w", sessionID, err)
	}
	return execution, nil
}

// Ensure recovery can tell an untouched worker session from missing session
// data. A reused worker already has a saved baseline.
func (s *Service) ensureDispatchBaseline(ctx context.Context, session *sessionState) error {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	manifest, err := s.readSessionListManifest(ctx, session.id)
	if err != nil || manifest != nil {
		return err
	}
	return s.persistSession(session, s.now())
}

func (s *Service) linkTaskboardTurnDelivery(sessionID, turnID string, envelope message.Envelope, delivery *events.TurnDelivery) {
	cardID := envelope.Metadata[taskboardCardIDMetadataKey]
	if cardID == "" || delivery == nil {
		return
	}
	if ledger := s.TaskboardLedger(); ledger != nil {
		if err := ledger.LinkExecutionDelivery(cardID, sessionID, turnID, delivery.ID); err != nil {
			logger.Warnf("link taskboard delivery for %s/%s: %v", sessionID, turnID, err)
		}
	}
}

// projectRoot resolves the project's default root dir (its first work dir) for
// backwards-compatible callers that only know the project id.
func (e *TaskboardExecutor) projectRoot(projectID string) string {
	for _, project := range e.ledger.ListProjects() {
		if project.ID == projectID {
			if len(project.WorkDirs) > 0 {
				return project.WorkDirs[0]
			}
			return ""
		}
	}
	return ""
}

// cardWorkDir resolves the work directory an execution session should be pinned
// to: the card's explicit WorkDir when set (validated to belong to the
// project), else the project's first work dir.
func (e *TaskboardExecutor) cardWorkDir(card taskboard.Card) string {
	for _, project := range e.ledger.ListProjects() {
		if project.ID != card.ProjectID {
			continue
		}
		if wd := strings.TrimSpace(card.WorkDir); wd != "" {
			for _, dir := range project.WorkDirs {
				if dir == wd {
					return wd
				}
			}
		}
		if len(project.WorkDirs) > 0 {
			return project.WorkDirs[0]
		}
		return ""
	}
	return ""
}

// executionPrompt builds the message handed into the host session: the card
// frame plus a self-contained claim-and-execute protocol. The agent is told
// to manage the card via the taskboard tool so status transitions are visible
// in the feed.
func executionPrompt(card taskboard.Card, rootDir string) string {
	var b strings.Builder
	b.WriteString("任务看板有一条任务卡需要你在当前对话中认领并执行。用 taskboard 工具：\n")
	b.WriteString("- 先 taskboard action=get 读卡片（含评论与验收清单）\n")
	b.WriteString("- 状态确认：派工时卡片已自动置为 in_progress（StartExecution 置位），无需再 move；直接执行即可\n")
	b.WriteString("- 执行：按卡片 Prompt 干活，用 taskboard action=checklist 勾选验收项（附证据）\n")
	b.WriteString("- 动态观测（闸门 3）：写文件后用 taskboard action=report_touched 上报实际改到的包路径（如 [\"internal/platform/tooling\"]），触发跨卡路径重叠告警\n")
	b.WriteString("- 完成：taskboard action=move to=in_review（提交人工验收，自动做 merge 预检）\n")
	b.WriteString("完成后在对话里输出结构化总结（做了什么/改动文件/自验结果/剩余风险）。\n\n")
	b.WriteString("# 任务 " + card.ID + "\n")
	b.WriteString("标题: " + card.Title + "\n")
	if card.Description != "" {
		b.WriteString("描述: " + card.Description + "\n")
	}
	if card.Prompt != "" {
		b.WriteString("\n执行指令:\n" + card.Prompt + "\n")
	}
	if len(card.Checklist) > 0 {
		b.WriteString("\n验收清单:\n")
		for _, item := range card.Checklist {
			b.WriteString("- [ ] " + item.Text + "\n")
		}
	}
	if len(card.Comments) > 0 {
		b.WriteString("\n评论（最新需求，先读后动）:\n")
		for _, comment := range card.Comments {
			b.WriteString("- [" + comment.Author + "] " + comment.Text + "\n")
		}
	}
	if rootDir != "" {
		b.WriteString("\n工作目录边界: " + rootDir + "\n")
	}
	if card.Research != nil && !card.Research.IsEmpty() {
		b.WriteString("\n### 已由 PJM 验证（不必重复排查）\n")
		if len(card.Research.Facts) > 0 {
			b.WriteString("已验证事实:\n")
			for _, f := range card.Research.Facts {
				b.WriteString("- " + f + "\n")
			}
		}
		if len(card.Research.Locations) > 0 {
			b.WriteString("\n关键落点（文件:行号）:\n")
			for _, loc := range card.Research.Locations {
				b.WriteString("- " + loc + "\n")
			}
		}
		if len(card.Research.ExcludedPaths) > 0 {
			b.WriteString("\n排除路径（不必排查）:\n")
			for _, p := range card.Research.ExcludedPaths {
				b.WriteString("- " + p + "\n")
			}
		}
		b.WriteString("\n### 执行时需自行验证的开放点\n")
		if len(card.Research.OpenQuestions) > 0 {
			for _, q := range card.Research.OpenQuestions {
				b.WriteString("- " + q + "\n")
			}
		} else {
			b.WriteString("（无待验证项，按已验证事实推进）\n")
		}
	}
	return b.String()
}
