package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/platform/fsutil"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/toolruntime"
)

func TestSubagentCapabilityRevocationHTTP(t *testing.T) {
	cfg := newTestConfig(t)
	owner := memory.Owner{TenantID: "tenant", UserID: "owner"}
	ctx := memory.WithOwner(t.Context(), owner)
	locator := backend.SessionLocator{Channel: "web", Key: "review"}
	initial := backend.NewService(cfg, nil, nil)
	opened, err := initial.OpenSession(ctx, locator)
	if err != nil {
		t.Fatal(err)
	}
	const jobID = "job-review"
	const action = "read_file"
	jobDir := filepath.Join(cfg.StateDir, "subagents", jobID)
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	summary := toolruntime.TaskCapabilitySummary{
		Resource: "job://" + jobID, Authorization: "job_tool_policy", PolicyVersion: "job-workspace-read/v1",
		State: "interrupted", Allowed: []string{action}, CallLimit: 4, CallsStarted: 1,
		Receipts: []toolruntime.TaskCapabilityReceipt{{Action: action, Status: "completed"}},
	}
	if err := fsutil.WriteJSONAtomic(filepath.Join(jobDir, "summary.json"), map[string]any{
		"id": jobID, "session_id": opened.SessionID, "status": "interrupted", "task_capabilities": summary,
	}, 0644); err != nil {
		t.Fatal(err)
	}
	service := backend.NewService(cfg, nil, nil)
	if _, err := service.OpenSession(ctx, locator); err != nil {
		t.Fatal(err)
	}
	operator := owner
	mux := http.NewServeMux()
	registerWorkflowRoutes(mux, service, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := identity.NewPrincipal(operator.TenantID, operator.UserID, "", identity.KindUser, identity.EntitlementCenterExecution)
			next.ServeHTTP(w, r.WithContext(WithPrincipal(memory.WithOwner(r.Context(), operator), principal)))
		})
	})
	base := "/sessions/" + opened.SessionID + "/subagents/" + jobID
	call := func(method, path string, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Code, want, response.Body)
		}
		return response
	}
	path := base + "/capabilities/" + action + "/revoke"
	operator.UserID = "peer"
	call(http.MethodPost, path, http.StatusNotFound)
	operator = owner
	call(http.MethodPost, base+"/capabilities/outside_scope/revoke", http.StatusNotFound)
	call(http.MethodPost, path, http.StatusOK)
	rec := call(http.MethodGet, base, http.StatusOK)
	var job agent.DurableSubagentJobView
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil || job.Status != "interrupted" || job.TaskCapabilities == nil ||
		!slices.Equal(job.TaskCapabilities.RevokedActions, []string{action}) ||
		!slices.Equal(job.TaskCapabilities.Receipts, summary.Receipts) || job.TaskCapabilities.CallsStarted != 1 {
		t.Fatalf("job after revoke = %+v, %v", job, err)
	}
}
