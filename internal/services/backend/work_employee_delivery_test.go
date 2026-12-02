package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/commands"
)

func TestWorkEmployeeManagedDeliveryPilot(t *testing.T) {
	cfg := newTestConfig(t)
	scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
	foreign := workcontext.Scope{TenantID: "tenant", OwnerID: "other"}
	preference := "结论放第一行，再列证据。"
	procedure := "先核对发布范围，再用本次证据逐项确认风险。"
	var mu sync.Mutex
	var ledger *taskboard.Ledger
	var modelTurns = map[string]map[string]bool{}
	improvement := "帮我排查当前的架构蓝图，试着改进实现，让节点和依赖边能展示实际进展。"

	reply := func(body, control string) (*protocol.Response, error) {
		return &protocol.Response{Content: []protocol.Block{protocol.TextBlock(body + "\nGODEX_EMPLOYEE " + control)}}, nil
	}
	caller := taskCapabilityCaller(func(ctx context.Context, request protocol.Request) (*protocol.Response, error) {
		usage, _ := conversation.UsageContextFromContext(ctx)
		mu.Lock()
		defer mu.Unlock()
		var lastPrompt string
		for _, message := range request.Messages {
			if message.Role == protocol.RoleUser {
				for _, block := range message.Content {
					if strings.Contains(block.Text, "Managed employee delivery, step ") {
						lastPrompt = block.Text
					}
				}
			}
		}
		if modelTurns[usage.SessionID] == nil {
			modelTurns[usage.SessionID] = map[string]bool{}
		}
		modelTurns[usage.SessionID][usage.TurnID] = true
		for _, schema := range request.Tools {
			if !slices.Contains([]string{"taskboard", "ls", "find", "grep", "read_file"}, schema.Name) {
				return nil, fmt.Errorf("unexpected tool for the read-only employee: %s", schema.Name)
			}
		}
		var card taskboard.Card
		for _, candidate := range ledger.ListCards(taskboard.CardFilter{}) {
			if slices.ContainsFunc(candidate.Executions, func(ex taskboard.Execution) bool { return ex.SessionID == usage.SessionID }) {
				card = candidate
				break
			}
		}
		if card.Title == "发布风险简报对照" {
			return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("这次只覆盖 Web，还是也包含移动端？")}}, nil
		}
		if card.ID == "" || lastPrompt == "" {
			return nil, fmt.Errorf("the model didn't receive a bound card and managed prompt")
		}
		scopeCheck := strings.Contains(lastPrompt, "Scope check only")
		if scopeCheck && len(request.Tools) != 0 {
			return nil, fmt.Errorf("the employee could use project tools during scope confirmation: %+v", request.Tools)
		}
		if strings.Contains(lastPrompt, improvement) {
			if !scopeCheck || !strings.Contains(lastPrompt, "available_role_tools") {
				return nil, fmt.Errorf("the worker didn't receive the preflight and role limits")
			}
			return reply("这个岗位可以核对代码和证据。", `handoff 你要求修改蓝图实现，这个岗位只有只读工具；请把原要求交给主对话。`)
		}
		if strings.Contains(lastPrompt, "release-three") {
			switch len(card.Executions) {
			case 1:
				return reply("有一个范围问题。", `{"action":"ask","detail":"使用哪份发布记录？"}`)
			case 2:
				if !strings.Contains(lastPrompt, "Use the corrected release record") {
					return nil, fmt.Errorf("the persisted answer was lost during restart")
				}
				return reply("", "proceed")
			}
			return reply("还在排查。", `{"action":"continue","detail":"继续检查证据"}`)
		}
		if strings.Contains(lastPrompt, "release-two") {
			if !strings.Contains(lastPrompt, preference) || !strings.Contains(lastPrompt, procedure) || strings.Contains(lastPrompt, "release-one") {
				return nil, fmt.Errorf("the next session did not receive only the current input and reviewed learning")
			}
			if scopeCheck {
				return reply("", "proceed")
			}
		} else {
			switch len(card.Executions) {
			case 1:
				return reply("有一个范围问题。", `{"action":"ask","detail":"这次只覆盖 Web，还是也包含移动端？"}`)
			case 2:
				if !scopeCheck || !strings.Contains(lastPrompt, "只覆盖 Web") {
					return nil, fmt.Errorf("the scope check did not receive the user's clarification")
				}
				return reply("", "proceed")
			case 3:
				if scopeCheck || !strings.Contains(lastPrompt, "只覆盖 Web") || len(request.Tools) == 0 {
					return nil, fmt.Errorf("the delivery did not receive the confirmed scope and working tools")
				}
				// Try to bypass the controlled gate once, then claim delivery
				// without checklist evidence. The host must continue the card.
				if !strings.Contains(lastPrompt, "3 of 5") {
					return nil, fmt.Errorf("unexpected second step prompt")
				}
				for _, message := range request.Messages {
					for _, block := range message.Content {
						if block.Type == protocol.BlockToolResult && block.ToolUseID == "premature-move" {
							if !strings.Contains(block.Content, "managed delivery moves the card") {
								return nil, fmt.Errorf("the worker could move the card before acceptance evidence: %q", block.Content)
							}
							return reply("草稿，尚未核实。", `{"action":"deliver"}`)
						}
					}
				}
				return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("premature-move", "taskboard", map[string]any{
					"action": "move", "card_id": card.ID, "to": taskboard.StatusInReview, "version": card.Version,
				})}}, nil
			case 4:
				if !strings.Contains(lastPrompt, "Record concrete evidence") {
					return nil, fmt.Errorf("the next step did not receive the reason delivery was rejected")
				}
				return reply("已定位发布证据。", `{"action":"continue","detail":"逐项登记证据并完成简报"}`)
			case 5:
				if !strings.Contains(lastPrompt, "逐项登记证据并完成简报") {
					return nil, fmt.Errorf("the agent's next step did not carry forward")
				}
			}
		}
		for index, item := range card.Checklist {
			if !item.Done {
				return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock(fmt.Sprintf("check-%d", index), "taskboard", map[string]any{
					"action": "checklist", "check_action": "check", "card_id": card.ID,
					"index": index, "version": card.Version, "evidence": "release evidence fixture",
				})}}, nil
			}
		}
		return reply("结论：Web 发布有一项证据缺口。\n\n- 证据：发布测试记录。", "deliver "+procedure)
	})
	newService := func() *Service {
		service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
		mu.Lock()
		ledger = service.TaskboardLedger()
		mu.Unlock()
		return service
	}
	service := newService()
	ctx, desktop, _ := taskCapabilityDesktop(t, service)
	if _, err := service.CreateWorkEmployee(ctx, scope, desktop.ID, workcontext.EmployeeSpec{
		Name: "发布风险简报", TemplateID: "release-risk-brief", Task: "根据本次资料整理发布风险。",
		ProjectID: ledger.ListProjects()[0].ID, RunBudget: 4,
		Acceptance: []string{"写清发布范围", "标出风险与证据"},
	}); err != nil {
		t.Fatal(err)
	}
	baseline, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
		RequestID: "baseline", Title: "发布风险简报对照", Description: "根据本次资料整理发布风险。发布范围尚未提供。",
		ProjectID: ledger.ListProjects()[0].ID, TemplateID: "release-risk-brief",
		Acceptance: []string{"写清发布范围", "标出风险与证据"},
	})
	if err != nil {
		t.Fatal(err)
	}
	executor := NewTaskboardExecutor(service, ledger)
	plan, err := executor.prepareDesktopDispatch(ctx, baseline.Card)
	if err != nil {
		t.Fatal(err)
	}
	plan.employee = true // Match the pilot's tool grant for the control run.
	control, err := executor.executeDispatchPlan(ctx, baseline.Card, plan, "baseline-risk-brief", true)
	if err != nil {
		t.Fatal(err)
	}
	waitForBackendSnapshot(t, service, control.SessionID, func(snapshot Snapshot) bool { return !snapshot.Running })
	controlCard, err := ledger.GetCard(baseline.Card.ID)
	if err != nil || controlCard.Status != taskboard.StatusInProgress || len(controlCard.Executions) != 1 {
		t.Fatalf("expected ordinary Taskboard dispatch to stop after the model question: %+v, %v", controlCard, err)
	}
	waitForRun := func(s *Service, id, want string, settled bool) EmployeeRunView {
		t.Helper()
		var last EmployeeRunView
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			view, err := s.WorkEmployee(ctx, scope, desktop.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, run := range view.Runs {
				if run.ID == id {
					last = run
					if run.Status == want && (!settled || run.Execution.Status != taskboard.ExecutionRunning) {
						return run
					}
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("want %s, last run: %+v", want, last)
		return EmployeeRunView{}
	}

	firstInput := "release-one: 发布范围尚未提供。"
	first, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "one", &firstInput)
	if err != nil || first.Execution == nil {
		t.Fatalf("start first = %+v, %v", first, err)
	}
	waiting := waitForRun(service, first.ID, "waiting_input", true)
	if waiting.CardID != first.CardID || waiting.Step != 1 || waiting.Delivery != nil || waiting.QuestionTurnID == "" {
		t.Fatalf("first clarification = %+v", waiting)
	}
	if err := service.AcceptEmployeeDelivery(ctx, scope, desktop.ID, first.ID); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("acceptance before evidence = %v", err)
	}
	if _, err := service.SaveEmployeeDeliveryLearning(ctx, scope, desktop.ID, first.ID, &preference, &procedure); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("learning before acceptance = %v", err)
	}
	if err := service.ReplyToEmployeeDelivery(ctx, foreign, desktop.ID, first.ID, waiting.QuestionTurnID, "foreign answer"); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("foreign answer = %v", err)
	}
	if err := service.CloseWorkContexts(); err != nil {
		t.Fatal(err)
	}
	service = newService()
	restored := waitForRun(service, first.ID, "waiting_input", true)
	if restored.QuestionTurnID != waiting.QuestionTurnID || restored.Detail != waiting.Detail {
		t.Fatalf("clarification lost after restart: %+v", restored)
	}
	if replay, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "one", &firstInput); err != nil || replay.ID != first.ID {
		t.Fatalf("idempotent restart = %+v, %v", replay, err)
	}
	different := "different release"
	if _, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "one", &different); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("same key with different input = %v", err)
	}
	for range 2 {
		if err := service.ReplyToEmployeeDelivery(ctx, scope, desktop.ID, first.ID, restored.QuestionTurnID, "只覆盖 Web"); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.ReplyToEmployeeDelivery(ctx, scope, desktop.ID, first.ID, restored.QuestionTurnID, "also mobile"); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("overwriting the clarification = %v", err)
	}
	ready := waitForRun(service, first.ID, "waiting_review", true)
	if ready.Step != 5 || ready.CardID != first.CardID || ready.Execution.SessionID != first.Execution.SessionID || ready.ProposedProcedure != procedure {
		t.Fatalf("expected clarification, evidence retry, and continuation on the original task: %+v", ready)
	}
	review, err := service.EmployeeDeliveryReview(ctx, scope, desktop.ID, first.ID)
	if err != nil || review.Delivery.ID != ready.Delivery.ID || strings.Contains(review.Delivery.Text, "GODEX_EMPLOYEE") ||
		len(review.Checklist) != 2 || !review.Checklist[0].Done || !review.Checklist[1].Done {
		t.Fatalf("review = %+v, %v", review, err)
	}
	if _, err := service.EmployeeDeliveryReview(ctx, foreign, desktop.ID, first.ID); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("foreign delivery read = %v", err)
	}
	if err := service.AcceptEmployeeDelivery(ctx, scope, desktop.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	learning, err := service.SaveEmployeeDeliveryLearning(ctx, scope, desktop.ID, first.ID, &preference, &procedure)
	if err != nil || learning.PreferenceRunID != first.ID || learning.ProcedureRunID != first.ID {
		t.Fatalf("saved learning = %+v, %v", learning, err)
	}

	secondInput := "release-two: 已确认只覆盖 Web。"
	second, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "two", &secondInput)
	if err != nil || second.Execution == nil {
		t.Fatalf("start second = %+v, %v", second, err)
	}
	secondReady := waitForRun(service, second.ID, "waiting_review", true)
	if secondReady.Step != 2 || secondReady.CardID == first.CardID || secondReady.Execution.SessionID == first.Execution.SessionID {
		t.Fatalf("expected first-pass delivery in a new session: %+v", secondReady)
	}
	if err := service.AcceptEmployeeDelivery(ctx, scope, desktop.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	thirdInput := "release-three: exercise the step budget."
	third, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "three", &thirdInput)
	if err != nil {
		t.Fatal(err)
	}
	thirdQuestion := waitForRun(service, third.ID, "waiting_input", true)
	store, employee, reserved, _, err := service.employeeDelivery(ctx, scope, desktop.ID, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Stop once the reply commits, before the asynchronous wakeup can run.
	if err := store.ReplyToEmployeeDelivery(ctx, employee, reserved, thirdQuestion.QuestionTurnID, "Use the corrected release record"); err != nil {
		t.Fatal(err)
	}
	if err := service.CloseWorkContexts(); err != nil {
		t.Fatal(err)
	}
	service = newService()
	if err := service.TickWorkEmployees(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	halted := waitForRun(service, third.ID, "needs_attention", true)
	if halted.Step != halted.StepLimit || halted.Delivery != nil {
		t.Fatalf("expected bounded continuation without a delivery: %+v", halted)
	}
	scopeCheck, err := service.StartWorkEmployee(ctx, scope, desktop.ID, "blueprint", &improvement)
	if err != nil {
		t.Fatal(err)
	}
	handoff := waitForRun(service, scopeCheck.ID, "needs_handoff", true)
	card, err := ledger.GetCard(scopeCheck.CardID)
	if err != nil || handoff.Step != 1 || handoff.Assignment != improvement || handoff.Delivery != nil ||
		handoff.QuestionTurnID != "" || card.Status == taskboard.StatusInReview || card.Checklist[0].Done {
		t.Fatalf("expected the original assignment to stop before work and review: %+v, %v", handoff, err)
	}
	if err := service.AcceptEmployeeDelivery(ctx, scope, desktop.ID, scopeCheck.ID); !errors.Is(err, workcontext.ErrConflict) {
		t.Fatalf("incompatible assignment was accepted: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(modelTurns[first.Execution.SessionID]) != 5 || len(modelTurns[second.Execution.SessionID]) != 2 ||
		len(modelTurns[third.Execution.SessionID]) != 5 || len(modelTurns[handoff.Execution.SessionID]) != 1 {
		t.Fatalf("unexpected per-run turn counts: %+v", modelTurns)
	}
	t.Log("pilot: 2 accepted deliveries, 0 manual continue messages, 1 focused clarification, confirmed style and procedure injected into the second session; Taskboard control stopped after the clarification turn")
}
