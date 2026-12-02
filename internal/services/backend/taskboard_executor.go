package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/taskboardexecution"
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

	store              *workcontext.Store
	scope              workcontext.Scope
	desktopID          string
	desktopArchived    bool
	template           templates.AgentTemplate
	employee           bool
	employeeRunID      string
	employeePrompt     string
	employeePrevious   *taskboard.Execution
	employeeScopeCheck bool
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
	var workerLinkID string
	if workID != "" {
		if plan.employeePrevious != nil {
			workerLinkID = plan.employeePrevious.Host.DesktopLinkID
		} else {
			link, err := plan.store.LinkSession(ctx, workScope, workID, workcontext.SessionLink{SessionID: sessionID, Topic: card.Title, Role: "worker"})
			if err != nil {
				return taskboard.Execution{}, fmt.Errorf("taskboard: bind execution to work desktop: %w", err)
			}
			workerLinkID = link.ID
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
		hostRef.DesktopLinkID = workerLinkID
		if plan.employee {
			hostRef.TemplateRevision = plan.TemplateRevision
			hostRef.EmployeeRunID = plan.employeeRunID
			hostRef.EmployeeScopeCheck = plan.employeeScopeCheck
		}
		var replay bool
		start := func() error {
			var err error
			execution, replay, err = e.ledger.StartExecutionAtVersion(card.ID, executionID, sessionID, "taskboard", hostRef, plan.Version)
			return err
		}
		if previous := plan.employeePrevious; previous != nil {
			if workID == "" || workerLinkID == "" || previous.SessionID != sessionID {
				return taskboard.Execution{}, workcontext.ErrNotFound
			}
			err = plan.store.WithDelegatedCard(ctx, workScope, card.ID, sessionID, workerLinkID, previous.StartedAt, start)
		} else {
			err = start()
		}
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
	envelope := message.NewRuntimeEnvelope(message.SourceBackground, sessionID, "taskboard", taskboardexecution.ManagedPrompt(card, rootDir, plan.employeePrompt), e.service.now(), map[string]string{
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
