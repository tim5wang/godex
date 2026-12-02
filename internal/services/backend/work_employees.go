package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/workemployee"
)

type EmployeeRunView struct {
	workcontext.EmployeeRun
	Execution         *taskboard.Execution  `json:"execution,omitempty"`
	Delivery          *protocol.DeliveryRef `json:"delivery,omitempty"`
	Status            string                `json:"status"`
	CardStatus        string                `json:"card_status,omitempty"`
	PendingRequestID  string                `json:"pending_request_id,omitempty"`
	Managed           bool                  `json:"managed,omitempty"`
	Step              int                   `json:"step,omitempty"`
	StepLimit         int                   `json:"step_limit,omitempty"`
	Detail            string                `json:"detail,omitempty"`
	Assignment        string                `json:"assignment,omitempty"`
	QuestionTurnID    string                `json:"question_turn_id,omitempty"`
	ProposedProcedure string                `json:"proposed_procedure,omitempty"`
}

type EmployeeView struct {
	Employee workcontext.Employee `json:"employee"`
	Runs     []EmployeeRunView    `json:"runs"`
}

func (s *Service) CreateWorkEmployee(ctx context.Context, scope workcontext.Scope, desktopID string, spec workcontext.EmployeeSpec) (workcontext.Employee, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.Employee{}, err
	}
	spec, err = workemployee.NormalizeSpec(spec)
	if err != nil {
		return workcontext.Employee{}, err
	}
	ledger := s.TaskboardLedger()
	if ledger == nil || !projectExists(ledger.ListProjects(), spec.ProjectID) {
		return workcontext.Employee{}, fmt.Errorf("%w: select an existing project", workcontext.ErrInvalid)
	}
	template, _, err := s.ValidateAgentTemplate(spec.TemplateID)
	if err != nil {
		return workcontext.Employee{}, fmt.Errorf("%w: select an explicit GoDex task template with supported tools", workcontext.ErrInvalid)
	}
	if spec, err = workemployee.PinTemplate(spec, template); err != nil {
		return workcontext.Employee{}, err
	}
	return store.CreateEmployee(ctx, scope, desktopID, spec, s.now())
}

func projectExists(projects []taskboard.Project, projectID string) bool {
	for _, project := range projects {
		if project.ID == projectID {
			return true
		}
	}
	return false
}

func (s *Service) WorkEmployee(ctx context.Context, scope workcontext.Scope, desktopID string) (EmployeeView, error) {
	store, err := s.WorkContexts()
	if err != nil {
		return EmployeeView{}, err
	}
	employee, err := store.Employee(ctx, scope, desktopID)
	if err != nil {
		return EmployeeView{}, err
	}
	runs, err := store.EmployeeRuns(ctx, employee)
	if err != nil {
		return EmployeeView{}, err
	}
	view := EmployeeView{Employee: employee, Runs: make([]EmployeeRunView, 0, len(runs))}
	for _, run := range runs {
		view.Runs = append(view.Runs, s.employeeRunView(ctx, employee, run))
	}
	return view, nil
}

func (s *Service) TriggerWorkEmployee(ctx context.Context, scope workcontext.Scope, desktopID, key string) (EmployeeRunView, error) {
	return s.StartWorkEmployee(ctx, scope, desktopID, key, nil)
}

func (s *Service) StartWorkEmployee(ctx context.Context, scope workcontext.Scope, desktopID, key string, input *string) (EmployeeRunView, error) {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 128 {
		return EmployeeRunView{}, fmt.Errorf("%w: an idempotency key of at most 128 bytes is required", workcontext.ErrInvalid)
	}
	if input != nil {
		normalized := strings.TrimSpace(*input)
		if len(normalized) > 8000 {
			return EmployeeRunView{}, fmt.Errorf("%w: run input exceeds 8000 bytes", workcontext.ErrInvalid)
		}
		input = &normalized
	}
	return s.triggerWorkEmployee(ctx, workcontext.EmployeeTick{Scope: scope, ContextID: desktopID, Trigger: "manual:" + key}, input, s.now())
}

// TickWorkEmployees is called by the existing cron dispatcher. Taskboard owns
// the admitted runs and their recovery after this method returns.
func (s *Service) TickWorkEmployees(ctx context.Context, now time.Time) error {
	store, err := s.WorkContexts()
	if err != nil {
		return err
	}
	ticks, err := store.DueEmployees(ctx, now)
	if err != nil {
		return err
	}
	var result error
	for _, tick := range ticks {
		if _, err := s.triggerWorkEmployee(ctx, tick, nil, now); err != nil {
			result = errors.Join(result, err)
		}
	}
	pending, err := store.PendingEmployeeDeliveries(ctx)
	if err != nil {
		return errors.Join(result, err)
	}
	for _, item := range pending {
		if err := s.advanceEmployeeDelivery(ctx, item); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (s *Service) SetWorkEmployeeEnabled(ctx context.Context, scope workcontext.Scope, desktopID string, enabled bool) (workcontext.Employee, error) {
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	store, err := s.WorkContexts()
	if err != nil {
		return workcontext.Employee{}, err
	}
	return store.SetEmployeeEnabled(ctx, scope, desktopID, enabled, s.now())
}

func (s *Service) triggerWorkEmployee(ctx context.Context, tick workcontext.EmployeeTick, input *string, now time.Time) (EmployeeRunView, error) {
	s.employeeMu.Lock()
	defer s.employeeMu.Unlock()
	store, err := s.WorkContexts()
	if err != nil {
		return EmployeeRunView{}, err
	}
	if tick.Due != "" && s.employeeAwaitingOutcome(ctx, store, tick) {
		return EmployeeRunView{}, nil
	}
	employee, run, err := store.ReserveEmployeeRun(ctx, tick.Scope, tick.ContextID, tick.Trigger, tick.Due, input, now)
	if err != nil {
		return EmployeeRunView{}, err
	}
	if run.CardID != "" || !employee.Enabled {
		return s.employeeRunView(ctx, employee, run), nil
	}
	if err := s.dispatchEmployeeRun(ctx, store, employee, &run); err != nil {
		return EmployeeRunView{}, err
	}
	return s.employeeRunView(ctx, employee, run), nil
}

func (s *Service) employeeAwaitingOutcome(ctx context.Context, store *workcontext.Store, tick workcontext.EmployeeTick) bool {
	employee, err := store.Employee(ctx, tick.Scope, tick.ContextID)
	if err != nil {
		return true
	}
	runs, err := store.EmployeeRuns(ctx, employee)
	if err != nil {
		return true
	}
	for _, run := range runs {
		view := s.employeeRunView(ctx, employee, run)
		if workemployee.AwaitingOutcome(view.Status) {
			return true
		}
	}
	return false
}

func (s *Service) dispatchEmployeeRun(ctx context.Context, store *workcontext.Store, employee workcontext.Employee, run *workcontext.EmployeeRun) error {
	ctx = memory.WithOwner(ctx, memory.Owner{TenantID: employee.TenantID, UserID: employee.OwnerID})
	template, _, err := s.ValidateAgentTemplate(employee.TemplateID)
	if err != nil || templates.TemplateRevision(template) != employee.TemplateRevision {
		return fmt.Errorf("%w: the employee's pinned template revision is unavailable", workcontext.ErrConflict)
	}
	task, err := s.DelegateWork(ctx, employee.Scope, employee.ContextID, WorkDelegationInput{
		RequestID: "employee:" + run.ID, Title: employee.Name, Description: employee.Task,
		Acceptance: employee.Acceptance, ProjectID: employee.ProjectID, TemplateID: employee.TemplateID,
	})
	if err != nil {
		return err
	}
	if _, found := findExecution(task.Card, employeeExecutionID(run.ID)); !found {
		latest, err := store.Employee(ctx, employee.Scope, employee.ContextID)
		if err != nil {
			return err
		}
		if !latest.Enabled {
			return fmt.Errorf("%w: employee is disabled", workcontext.ErrConflict)
		}
		executor := NewTaskboardExecutor(s, s.TaskboardLedger())
		plan, err := executor.prepareDesktopDispatch(ctx, task.Card)
		if err != nil {
			return err
		}
		if plan.TemplateRevision != employee.TemplateRevision {
			return fmt.Errorf("%w: the employee's pinned template revision changed", workcontext.ErrConflict)
		}
		plan.employee = true
		if run.Delivery != nil {
			plan.employeeRunID = run.ID
			plan.employeeScopeCheck = employee.TemplateID == "release-risk-brief"
			plan.employeePrompt = workemployee.DeliveryPrompt(employee, run.Delivery, 1, "", plan.employeeScopeCheck)
		}
		if _, err := executor.executeDispatchPlan(ctx, task.Card, plan, employeeExecutionID(run.ID), true); err != nil {
			return err
		}
	}
	run.CardID = task.Card.ID
	return store.LinkEmployeeRun(ctx, employee, run.ID, run.CardID)
}

func employeeExecutionID(runID string) string { return workemployee.ExecutionID(runID) }

func (s *Service) employeeRunView(ctx context.Context, employee workcontext.Employee, run workcontext.EmployeeRun) EmployeeRunView {
	view := EmployeeRunView{EmployeeRun: run, Status: "reserved"}
	if run.Delivery != nil {
		view.Managed, view.StepLimit = true, workemployee.DeliverySteps
	}
	ledger := s.TaskboardLedger()
	if run.CardID == "" || ledger == nil {
		return view
	}
	card, err := ledger.GetCard(run.CardID)
	if err != nil || card.Deleted || card.CreatedBy != workActor(employee.Scope) {
		view.Status = "unavailable"
		return view
	}
	view.CardStatus = card.Status
	if view.Managed {
		executor := NewTaskboardExecutor(s, ledger)
		view, _, _ = executor.employeeDeliveryProgress(ctx, employee, card, view)
		return view
	}
	execution, found := findExecution(card, employeeExecutionID(run.ID))
	if !found || execution.Host == nil {
		return view
	}
	view.Status, view.Execution = execution.Status, &execution
	if execution.DeliveryID != "" {
		view.Status = "completed"
		view.Delivery = &protocol.DeliveryRef{Kind: "turn_delivery", ResourceID: execution.SessionID, ID: execution.DeliveryID}
		return view
	}
	if execution.Status != taskboard.ExecutionRunning && execution.Status != taskboard.ExecutionCompleted {
		return view
	}
	// Read the exact persisted turn even when the session is cold.
	ownerCtx := memory.WithOwner(ctx, memory.Owner{TenantID: employee.TenantID, UserID: employee.OwnerID})
	executor := NewTaskboardExecutor(s, ledger)
	snapshot, _, err := executor.executionSnapshot(ownerCtx, card, execution.SessionID, execution, false)
	if err != nil || len(snapshot.Turns) != 1 {
		return view
	}
	turn := snapshot.Turns[0]
	view.Status, view.PendingRequestID = turn.Status, turn.PendingRequestID
	if turn.Delivery != nil && turn.Delivery.ID != "" {
		view.Delivery = &protocol.DeliveryRef{Kind: "turn_delivery", ResourceID: execution.SessionID, ID: turn.Delivery.ID}
	}
	return view
}
