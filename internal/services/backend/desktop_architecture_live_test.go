package backend

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/toolruntime"
)

// The live provider receives only synthetic desktops in a temporary workspace.
func TestLiveDesktopArchitectureDelivery(t *testing.T) {
	profileID := strings.TrimSpace(os.Getenv("GODEX_M1_LIVE_PROFILE"))
	if profileID == "" {
		t.Skip("set GODEX_M1_LIVE_PROFILE to a configured model profile")
	}
	manager, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	profile, ok := manager.Current().ModelProfileByID(profileID)
	if !ok || profile.APIKey == "" {
		t.Fatal("live profile is unavailable or has no credentials")
	}
	profile.MaxTokens = min(profile.MaxTokens, 2048)
	cfg := newTestConfig(t)
	cfg.DefaultProfileID, cfg.Model = profileID, profile.Model
	cfg.ModelProfiles = map[string]config.ModelProfileConfig{profileID: profile}
	service := trackTestService(cfg, NewService(cfg, nil, nil))

	cases := []struct {
		name, goal string
		member     bool
		wantDraft  bool
	}{
		{
			name: "draft-with-unrelated-desktop-context", wantDraft: true,
			goal: "请基于这个桌面的现行架构，补上待评审的异步队列 Queue，保留现有节点。交付一份桌面草稿给我审阅，仍保留已发布架构。",
		},
		{
			name: "preview-unavailable", member: true,
			goal: "请基于这个桌面的现行架构设计一个异步队列 Queue。希望得到一份待评审的桌面草稿。如果当前会话无权保存草稿，请说明并把方案留在回复里。",
		},
		{
			name: "alternative-delivery",
			goal: "请依据现行桌面架构在回复里给出补充异步队列 Queue 的 Mermaid 草图，以便我复制到评审文档。只需对话交付。",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, desktop, sessionID := taskCapabilityDesktop(t, service)
			scope := workcontext.Scope{TenantID: "tenant", OwnerID: "owner"}
			store, err := service.WorkContexts()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveArchitecture(ctx, scope, desktop.ID, workcontext.Architecture{
				Nodes: []workcontext.ArchitectureNode{{ID: "orders", Name: "Orders API", Kind: "service"}},
			}); err != nil {
				t.Fatal(err)
			}
			if tc.member {
				link, err := service.LinkWorkSession(ctx, scope, desktop.ID, WorkSessionInput{Topic: "Architecture discussion"})
				if err != nil || link.Role == "lead" {
					t.Fatalf("member fixture = %+v, %v", link, err)
				}
				sessionID = link.SessionID
			} else if tc.wantDraft {
				if _, err := store.CreateTodo(ctx, scope, desktop.ID, workcontext.TodoInput{Text: "评审下周培训时间"}); err != nil {
					t.Fatal(err)
				}
			}
			runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			envelope := message.NewTextEnvelope(message.SourceWeb, sessionID, "owner", tc.goal, time.Now())
			result, err := service.Submit(runCtx, sessionID, envelope)
			if err != nil || result.Status != "completed" {
				approvals, _ := service.PendingPermissions(ctx, sessionID)
				for _, approval := range approvals {
					t.Logf("pending %s/%s", approval.Request.ToolName, approval.Request.Action)
				}
				t.Fatalf("live model turn = %+v, %v", result, err)
			}
			snapshot, err := service.Snapshot(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			record := turnRecordByID(snapshot.Turns, result.TurnID)
			if record.Delivery == nil {
				t.Fatal("completed turn has no delivery record")
			}
			capabilities := record.Capabilities
			reply := record.Delivery.Text
			if capabilities == nil || capabilities.State != "released" || len(capabilities.Active) != 0 ||
				!slices.ContainsFunc(capabilities.Receipts, func(receipt toolruntime.TaskCapabilityReceipt) bool {
					return receipt.Action == readDesktopArchitecture && receipt.Status == "completed"
				}) {
				t.Fatalf("no completed scoped read or scope did not release: %+v. Reply: %s", capabilities, reply)
			}
			draftIndex := slices.IndexFunc(capabilities.Receipts, func(receipt toolruntime.TaskCapabilityReceipt) bool {
				return receipt.Delivery.Kind == deliveryArchitecturePreview && receipt.Status == "completed"
			})
			if (draftIndex >= 0) != tc.wantDraft {
				t.Fatalf("unexpected draft decision: %+v", capabilities)
			}
			for _, evidence := range []string{"Orders API", "Queue"} {
				if !strings.Contains(reply, evidence) {
					t.Errorf("delivery did not mention %q: %s", evidence, reply)
				}
			}
			if tc.wantDraft {
				receipt := capabilities.Receipts[draftIndex]
				principal := identity.Principal{TenantID: scope.TenantID, UserID: scope.OwnerID, Kind: identity.KindUser}
				draft, err := service.ReadWorkArchitecturePreview(ctx, principal, desktop.ID, receipt.Delivery.ID)
				if err != nil || draft.BaseRevision != 1 || len(draft.Architecture.Nodes) < 2 {
					t.Fatalf("invalid draft: %+v, %v", draft, err)
				}
			} else if !tc.member && !strings.Contains(reply, "```mermaid") {
				t.Error("alternative delivery did not contain the requested Mermaid diagram")
			}
			current, err := store.GetArchitecture(ctx, scope, desktop.ID)
			if err != nil || current.Revision != 1 {
				t.Fatalf("model published an architecture revision: %+v, %v", current, err)
			}
			t.Logf("profile %s, %d calls, draft saved %t", profileID, capabilities.CallsStarted, draftIndex >= 0)
		})
	}
}
