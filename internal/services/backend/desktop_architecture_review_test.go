package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/toolruntime"
	"github.com/tim5wang/godex/internal/workerruntime"
)

func TestDesktopArchitectureReviewSelectsReadOrParallelWorkers(t *testing.T) {
	for _, mode := range []string{"direct", "member", "parallel", "revoked", "rebound", "stale"} {
		t.Run(mode, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.MaxTokens = 2048
			useWorkers := mode != "direct" && mode != "member"
			entered := make(chan string, 4)
			release := make(chan struct{})
			defer func() {
				if release != nil {
					close(release)
				}
			}()
			providerGate := release
			callCount := 0
			action := readDesktopArchitecture
			if useWorkers {
				action = reviewDesktopArchitecture
			}
			input := map[string]any{"revision": 1, "groups": []map[string]any{
				{"node_ids": []string{"api"}, "question": "Review the API's reliability."},
				{"node_ids": []string{"queue"}, "question": "Review the queue's reliability."},
			}}
			previewRound := 4
			if mode == "parallel" {
				previewRound++
			}
			caller := taskCapabilityCaller(func(ctx context.Context, req protocol.Request) (*protocol.Response, error) {
				usage, _ := conversation.UsageContextFromContext(ctx)
				if usage.JobID != "" {
					raw := apiMessagesText(req.Messages)
					hasAPI := strings.Contains(raw, "API_EVIDENCE")
					hasQueue := strings.Contains(raw, "QUEUE_EVIDENCE")
					if !useWorkers || len(req.Tools) != 0 || req.MaxTokens != 512 || hasAPI == hasQueue ||
						strings.Contains(raw, "EXCLUDED_EVIDENCE") || strings.Contains(raw, "PARENT_HISTORY_ONLY") {
						return nil, fmt.Errorf("worker received the wrong input or capabilities")
					}
					entered <- usage.JobID
					<-providerGate // Exercise a provider that can return after cancellation.
					return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Independent worker finding.")}}, nil
				}
				callCount++
				hasReview := slices.ContainsFunc(req.Tools, func(tool protocol.ToolSchema) bool { return tool.Name == reviewDesktopArchitecture })
				withdrawn := mode == "revoked" || mode == "rebound"
				if hasReview != (useWorkers && callCount >= 3 && !(withdrawn && callCount == 4)) {
					return nil, fmt.Errorf("unexpected worker schema in parent request %d", callCount)
				}
				if mode == "direct" || mode == "parallel" {
					switch callCount {
					case previewRound:
						response := capabilityControlResponse("select-preview", "select", previewDesktopArchitecture)
						return &response, nil
					case previewRound + 1:
						return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("draft", previewDesktopArchitecture, map[string]any{
							"if_revision": 1, "draft": map[string]any{"nodes": []map[string]any{{"id": "api", "name": "API", "kind": "service"}}},
						})}}, nil
					}
				}
				switch callCount {
				case 1:
					response := capabilityControlResponse("list", "list", "")
					return &response, nil
				case 2:
					response := capabilityControlResponse("select", "select", action)
					return &response, nil
				case 3:
					args := input
					if !useWorkers {
						args = nil
					}
					return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("first", action, args)}}, nil
				case 4:
					if mode == "parallel" {
						return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("repeat", action, input)}}, nil
					}
				}
				return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Architecture review complete.")}}, nil
			})
			service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
			ctx, desktop, lead := taskCapabilityDesktop(t, service)
			scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
			store, err := service.WorkContexts()
			if err != nil {
				t.Fatal(err)
			}
			document := workcontext.Architecture{Nodes: []workcontext.ArchitectureNode{
				{ID: "api", Name: "API", Kind: "service", Note: "API_EVIDENCE"},
				{ID: "queue", Name: "Queue", Kind: "service", Note: "QUEUE_EVIDENCE"},
				{ID: "unused", Name: "Unused", Kind: "store", Note: "EXCLUDED_EVIDENCE"},
			}}
			if _, err := store.SaveArchitecture(ctx, scope, desktop.ID, document); err != nil {
				t.Fatal(err)
			}
			if mode == "member" {
				member, err := service.LinkWorkSession(ctx, scope, desktop.ID, WorkSessionInput{Topic: "Architecture member"})
				if err != nil || member.Role != "member" {
					t.Fatalf("member fixture = %+v, %v", member, err)
				}
				lead = member.SessionID
			}
			turn := submitCapabilityTestTurn(t, ctx, service, lead, "Review the architecture for the next draft. PARENT_HISTORY_ONLY.")
			if useWorkers {
				for range 2 {
					select {
					case <-entered:
					case <-time.After(3 * time.Second):
						t.Fatal("both read-only workers must reach the provider before either returns")
					}
				}
			}
			switch mode {
			case "revoked":
				if _, err := service.RevokeTurnCapability(ctx, lead, turn.TurnID, reviewDesktopArchitecture); err != nil {
					t.Fatal(err)
				}
			case "stale":
				if _, err := store.SaveArchitecture(ctx, scope, desktop.ID, document); err != nil {
					t.Fatal(err)
				}
			case "rebound":
				if err := store.UnlinkSession(ctx, scope, desktop.ID, lead); err != nil {
					t.Fatal(err)
				}
				linked, err := store.LinkSession(ctx, scope, desktop.ID, workcontext.SessionLink{SessionID: lead})
				if err != nil || linked.Role != "lead" {
					t.Fatalf("rebind lead = %+v, %v", linked, err)
				}
			}
			close(release)
			release = nil
			snapshot := waitForBackendSnapshot(t, service, lead, func(s Snapshot) bool { return !s.Running })
			discovery := capabilityToolOutput(t, snapshot, "list", false)
			if strings.Contains(discovery, reviewDesktopArchitecture) != (mode != "member") {
				t.Fatalf("unexpected discovery for %s: %s", mode, discovery)
			}
			if mode == "direct" || mode == "parallel" {
				var draft workcontext.ArchitectureResult
				if err := json.Unmarshal([]byte(capabilityToolOutput(t, snapshot, "draft", false)), &draft); err != nil || draft.BaseRevision != 1 || draft.PreviewID == "" {
					t.Fatalf("review did not lead to a draft: %+v, %v", draft, err)
				}
				if architecture, err := store.GetArchitecture(ctx, scope, desktop.ID); err != nil || architecture.Revision != 1 {
					t.Fatalf("review or draft changed the published revision: %+v, %v", architecture, err)
				}
			}
			jobs, err := service.ListSubagents(ctx, lead)
			if !useWorkers {
				if err != nil || len(jobs) != 0 {
					t.Fatalf("direct review dispatched workers: %+v, %v", jobs, err)
				}
				capabilityToolOutput(t, snapshot, "first", false)
				return
			}
			if err != nil || len(jobs) != 2 {
				t.Fatalf("workers = %+v, %v", jobs, err)
			}
			summary := turnRecordByID(snapshot.Turns, turn.TurnID).Capabilities
			output := capabilityToolOutput(t, snapshot, "first", mode != "parallel")
			if mode != "parallel" {
				if strings.Contains(output, "Independent worker finding") || summary.Receipts[0].Delivery.ID != "" {
					t.Fatalf("discarded worker result advanced delivery: %s, %+v", output, summary.Receipts)
				}
				if mode == "revoked" && (jobs[0].Status != "canceled" || jobs[1].Status != "canceled" || jobs[0].Result != "" || jobs[1].Result != "") {
					t.Fatalf("late worker overwrote cancellation: %+v", jobs)
				}
				return
			}
			var result struct{ Jobs []desktopReviewJob }
			if err := json.Unmarshal([]byte(output), &result); err != nil || len(result.Jobs) != 2 ||
				output != capabilityToolOutput(t, snapshot, "repeat", false) {
				t.Fatalf("review replay changed results: %s, %v", output, err)
			}
			if !slices.ContainsFunc(summary.Receipts, func(receipt toolruntime.TaskCapabilityReceipt) bool {
				return receipt.Status == "completed" && receipt.Delivery.Kind == "worker_job" && receipt.Delivery.ID == result.Jobs[0].JobID
			}) {
				t.Fatalf("no durable job reference in the B03 scope: %+v", summary)
			}
			restored := newTestService(cfg, &stubCaller{})
			if _, err := restored.OpenSessionRef(ctx, SessionRef{SessionID: lead, OwnerNodeID: service.workArchitectureNode()}); err != nil {
				t.Fatal(err)
			}
			record, err := restored.GetTurn(ctx, lead, turn.TurnID)
			if err != nil || record.Capabilities == nil || !slices.Equal(record.Capabilities.Receipts, summary.Receipts) {
				t.Fatalf("restored turn did not keep the worker receipts: %+v, %v", record, err)
			}
			for _, item := range result.Jobs {
				job, err := restored.GetSubagent(ctx, lead, item.JobID)
				if err != nil || job.Status != string(workerruntime.StatusCompleted) || job.MaxTurns != 1 || job.WorktreeDir != "" ||
					job.ParentTurnID != turn.TurnID || len(job.ToolNames) != 0 || job.Result != item.Findings {
					t.Fatalf("reopened job = %+v, %v", job, err)
				}
			}
			foreign := memory.WithOwner(ctx, memory.Owner{TenantID: "tenant", UserID: "foreign"})
			if _, err := restored.GetSubagent(foreign, lead, result.Jobs[0].JobID); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("worker delivery leaked to another owner: %v", err)
			}
		})
	}
}

func TestBoundDesktopReviewRecordsJobsBeforeHumanAcceptance(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			cfg := newTestConfig(t)
			started := make(chan struct{}, 2)
			release := make(chan struct{})
			defer func() {
				if release != nil {
					close(release)
				}
			}()
			gate := release
			var ledger *taskboard.Ledger
			var cardID string
			calls := 0
			caller := taskCapabilityCaller(func(ctx context.Context, _ protocol.Request) (*protocol.Response, error) {
				usage, _ := conversation.UsageContextFromContext(ctx)
				if usage.JobID != "" {
					started <- struct{}{}
					<-gate
					return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Bound worker evidence.")}}, nil
				}
				calls++
				switch calls {
				case 1:
					response := capabilityControlResponse("choose", "select", reviewDesktopArchitecture)
					return &response, nil
				case 2:
					return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("review", reviewDesktopArchitecture,
						map[string]any{"revision": 1, "groups": []desktopReviewGroup{{NodeIDs: []string{"api"}, Question: "Is API ownership clear?"}}})}}, nil
				case 3:
					card, err := ledger.GetCard(cardID)
					if err != nil {
						return nil, err
					}
					return &protocol.Response{Content: []protocol.Block{protocol.ToolUseBlock("review-card", "taskboard",
						map[string]any{"action": "move", "card_id": card.ID, "to": taskboard.StatusInReview, "version": card.Version})}}, nil
				}
				return &protocol.Response{Content: []protocol.Block{protocol.TextBlock("Review summary ready.")}}, nil
			})
			service := trackTestService(cfg, NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg)))
			ctx, desktop, _ := taskCapabilityDesktop(t, service)
			scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
			store, err := service.WorkContexts()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveArchitecture(ctx, scope, desktop.ID, workcontext.Architecture{
				Nodes: []workcontext.ArchitectureNode{{ID: "api", Name: "API", Kind: "service"}},
			}); err != nil {
				t.Fatal(err)
			}
			task, err := service.DelegateWork(ctx, scope, desktop.ID, WorkDelegationInput{
				RequestID: "review-evidence", Title: "Review the architecture", Acceptance: []string{"Report evidence"}, TemplateID: "minimal",
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger, cardID = service.TaskboardLedger(), task.Card.ID
			executor := NewTaskboardExecutor(service, ledger)
			plan, err := executor.prepareDesktopDispatch(ctx, task.Card)
			if err != nil {
				t.Fatal(err)
			}
			run, err := executor.executeDispatchPlan(ctx, task.Card, plan, "bound-review", true)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("bound worker never reached the provider")
			}
			var linked taskboard.Execution
			deadline := time.Now().Add(3 * time.Second)
			for len(linked.JobIDs) == 0 && time.Now().Before(deadline) {
				card, _ := ledger.GetCard(cardID)
				linked, _ = findExecution(card, run.ID)
				time.Sleep(10 * time.Millisecond)
			}
			if len(linked.JobIDs) != 1 {
				t.Fatalf("child job not linked before waiting: %+v", linked)
			}
			if canceled {
				if _, err := executor.Cancel(ctx, cardID, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			release = nil
			snapshot := waitForBackendSnapshot(t, service, run.SessionID, func(s Snapshot) bool { return !s.Running })
			card, err := ledger.GetCard(cardID)
			if err != nil {
				t.Fatal(err)
			}
			linked, _ = findExecution(card, run.ID)
			if canceled {
				if card.Status == taskboard.StatusInReview || linked.Status != taskboard.ExecutionCancelled || linked.DeliveryID != "" {
					t.Fatalf("late job advanced a canceled execution: %+v", card)
				}
				return
			}
			delivery := turnRecordByID(snapshot.Turns, run.Host.TurnID).Delivery
			if card.Status != taskboard.StatusInReview || delivery == nil || linked.DeliveryID != delivery.ID {
				t.Fatalf("review did not link delivery for acceptance: %+v, %+v", card, delivery)
			}
			reopened := newTestService(cfg, &stubCaller{})
			if _, err := reopened.OpenSessionRef(ctx, SessionRef{SessionID: run.SessionID, OwnerNodeID: service.workArchitectureNode()}); err != nil {
				t.Fatal(err)
			}
			job, err := reopened.GetSubagent(ctx, run.SessionID, linked.JobIDs[0])
			if err != nil || job.Result != "Bound worker evidence." || job.ParentTurnID != run.Host.TurnID {
				t.Fatalf("recovered job = %+v, %v", job, err)
			}
			if _, err := ledger.CompleteCard(cardID, card.Version, "human", true); err != nil {
				t.Fatal(err)
			}
		})
	}
}
