//go:build gmem_probe

package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func TestWorkContextHTTPFactCutover(t *testing.T) {
	ctx := t.Context()
	cfg := newTestConfig(t)
	path := filepath.Join(cfg.StateDir, "work-contexts.sqlite")
	t.Setenv("GODEX_GMEM_FACT_CUTOVER", "")
	legacy, err := workcontext.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	scope := workcontext.Scope{TenantID: "tenant-a", OwnerID: "alice"}
	pilot, err := legacy.Create(ctx, scope, workcontext.ContextInput{Title: "pilot"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := legacy.Create(ctx, scope, workcontext.ContextInput{Title: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.RecallCurrent(ctx, scope, pilot.ID, "cold-standby"); err != nil {
		t.Fatal(err)
	}

	op := uuid.NewString()
	dir := filepath.Join(t.TempDir(), "trial")
	migrate := func(action string, options ...string) []byte {
		t.Helper()
		args := append([]string{"cutover", action, "-desktop-db", path, "-trial-dir", dir, "-operation", op,
			"-desktop", pilot.ID, "-tenant", scope.TenantID, "-owner", scope.OwnerID}, options...)
		var out bytes.Buffer
		if err := memorymigration.Run(ctx, args, &out); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return out.Bytes()
	}
	var prepared struct {
		Projection struct {
			MappingHash string `json:"mapping_hash"`
		} `json:"projection"`
	}
	if err := json.Unmarshal(migrate("prepare"), &prepared); err != nil || prepared.Projection.MappingHash == "" {
		t.Fatalf("prepare: %+v, %v", prepared, err)
	}
	config, err := json.Marshal(map[string]string{
		"tenant_id": scope.TenantID, "owner_id": scope.OwnerID, "desktop_id": pilot.ID, "operation_id": op, "trial_dir": dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GODEX_GMEM_FACT_CUTOVER", string(config))

	principal := func(tenant, owner string) identity.Principal {
		return identity.NewPrincipal(tenant, owner, "", identity.KindUser, identity.EntitlementCenterExecution)
	}
	alice := principal(scope.TenantID, scope.OwnerID)
	open := func() (*backend.Service, *http.ServeMux) {
		service := backend.NewService(cfg, nil, nil)
		mux := http.NewServeMux()
		registerWorkContextRoutes(mux, service, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tenant, owner := r.Header.Get("X-Test-Tenant"), r.Header.Get("X-Test-Owner")
				next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal(tenant, owner))))
			})
		})
		return service, mux
	}
	service, mux := open()
	defer func() { _ = service.CloseWorkContexts() }()
	call := func(actor identity.Principal, method, route string, input any, status int, result any) {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, route, bytes.NewReader(raw))
		req.Header.Set("X-Test-Tenant", actor.TenantID)
		req.Header.Set("X-Test-Owner", actor.UserID)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s: got %d, want %d. %s", method, route, out.Code, status, out.Body)
		}
		if result != nil {
			if err := json.Unmarshal(out.Body.Bytes(), result); err != nil {
				t.Fatal(err)
			}
		}
	}
	base := "/v1/work-contexts/" + pilot.ID
	input := workcontext.FactInput{Title: "Cold standby", Content: "cold-standby checkpoint settings", Scope: `{"env":"test"}`,
		Source: "report://pilot/review", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	call(alice, "GET", base, nil, 200, nil)
	call(alice, "POST", base+"/facts", input, 409, nil)
	migrate("commit", "-expect-hash", prepared.Projection.MappingHash)
	s, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	beforeRevision := s.MemoryRevision(ctx, scope)
	if _, err := legacy.RecallCurrent(ctx, scope, pilot.ID, "cold-standby"); err == nil {
		t.Fatal("unconfigured process served a legacy recall cache entry after cutover")
	}
	var fact workcontext.Fact
	call(alice, "POST", base+"/facts", input, 200, &fact)
	if fact.Status != "candidate" || fact.Version != 1 || fact.ID == "" {
		t.Fatalf("candidate: %+v", fact)
	}
	if candidates, err := s.ListCandidateFacts(ctx, scope, 1); err != nil || len(candidates) != 1 || candidates[0].ID != fact.ID {
		t.Fatalf("candidate attention: %+v, %v", candidates, err)
	}
	review := workcontext.FactReview{Status: "confirmed", IfVersion: fact.Version}
	call(alice, "PATCH", base+"/facts/"+fact.ID, review, 200, &fact)
	if candidates, err := s.ListCandidateFacts(ctx, scope, 1); err != nil || len(candidates) != 0 {
		t.Fatalf("confirmed fact still in candidate attention: %+v, %v", candidates, err)
	}
	if s.MemoryRevision(ctx, scope) == beforeRevision {
		t.Fatal("authority writes did not invalidate the memory revision")
	}
	call(alice, "PATCH", base+"/facts/"+fact.ID, review, 409, nil)
	for _, actor := range []identity.Principal{principal(scope.TenantID, "bob"), principal("tenant-b", scope.OwnerID)} {
		call(actor, "GET", base, nil, 404, nil)
		call(actor, "GET", base+"/recall?q=cold-standby", nil, 404, nil)
		call(actor, "PATCH", base+"/facts/"+fact.ID, review, 404, nil)
	}
	call(alice, "POST", "/v1/work-contexts/"+other.ID+"/facts", input, 200, nil)
	call(alice, "POST", base+"/organize", map[string]bool{"force": true}, 409, nil)
	call(alice, "POST", base+"/facts/"+fact.ID+"/memory-candidate", nil, 409, nil)
	var recalled []workcontext.Fact
	call(alice, "GET", base+"/recall?q=cold-standby", nil, 200, &recalled)
	if len(recalled) != 1 || recalled[0].ID != fact.ID || recalled[0].Version != fact.Version {
		t.Fatalf("recall: %+v", recalled)
	}
	if automatic, err := s.RecallCurrent(ctx, scope, pilot.ID, "cold-standby"); err != nil || len(automatic) != 1 || automatic[0].ID != fact.ID {
		t.Fatalf("automatic recall: %+v, %v", automatic, err)
	}
	var snapshot memorymigration.DesktopSnapshot
	if err := json.Unmarshal(migrate("export"), &snapshot); err != nil || !slices.Equal(snapshot.Facts, []workcontext.Fact{fact}) {
		t.Fatalf("export: %+v, %v", snapshot.Facts, err)
	}
	if err := service.CloseWorkContexts(); err != nil {
		t.Fatal(err)
	}
	service, mux = open()
	var detail workcontext.Detail
	call(alice, "GET", base, nil, 200, &detail)
	if !slices.Equal(detail.Facts, snapshot.Facts) {
		t.Fatalf("restart detail: %+v", detail.Facts)
	}
	projection := filepath.Join(dir, op, "import", prepared.Projection.MappingHash)
	if err := os.Rename(projection, projection+".hidden"); err != nil {
		t.Fatal(err)
	}
	call(alice, "GET", base, nil, 500, nil)
	call(alice, "POST", base+"/facts", input, 500, nil)
	if err := os.Rename(projection+".hidden", projection); err != nil {
		t.Fatal(err)
	}
	migrate("rollback")
	call(alice, "GET", base, nil, 200, &detail)
	if !slices.Equal(detail.Facts, snapshot.Facts) {
		t.Fatalf("rollback detail: %+v", detail.Facts)
	}
	call(alice, "PATCH", base+"/facts/"+fact.ID, workcontext.FactReview{Status: "rejected", IfVersion: fact.Version}, 200, &fact)
}
