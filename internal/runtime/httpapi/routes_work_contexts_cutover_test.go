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
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/gmemruntime"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func TestWorkContextHTTPFactCutover(t *testing.T) {
	ctx := t.Context()
	cfg := newTestConfig(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "dream-fixture", "type": "message", "role": "assistant", "model": "test-model", "stop_reason": "end_turn",
			"content": []map[string]string{{"type": "text", "text": `{"summary":"Verified isolated Dream"}`}},
		})
	}))
	t.Cleanup(upstream.Close)
	cfg.BaseURL = upstream.URL
	path := filepath.Join(cfg.StateDir, "work-contexts.sqlite")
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
	dir := filepath.Join(cfg.StateDir, "gmem-dev", "desktops")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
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

	principal := func(tenant, owner string) identity.Principal {
		return identity.NewPrincipal(tenant, owner, "", identity.KindUser, identity.EntitlementCenterExecution)
	}
	alice := principal(scope.TenantID, scope.OwnerID)
	open := func() (*backend.Service, *http.ServeMux) {
		service := backend.NewService(cfg, nil, nil)
		service.SetWorkContextOpener(gmemruntime.OpenManagedDesktopFacts)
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
	request := func(actor identity.Principal, method, route string, raw []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, route, bytes.NewReader(raw))
		req.Header.Set("X-Test-Tenant", actor.TenantID)
		req.Header.Set("X-Test-Owner", actor.UserID)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		return out
	}
	call := func(actor identity.Principal, method, route string, input any, status int, result any) {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		out := request(actor, method, route, raw)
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
	// A note written through the API is an observation: usable at once, and not an item
	// in the owner's review queue. Confirming it remains possible and is one request.
	if fact.Status != "observed" || fact.Version != 1 || fact.ID == "" {
		t.Fatalf("observed note: %+v", fact)
	}
	if candidates, err := s.ListCandidateFacts(ctx, scope, 1); err != nil || len(candidates) != 0 {
		t.Fatalf("a written note asked for review: %+v, %v", candidates, err)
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
		call(actor, "POST", base+"/facts/"+fact.ID+"/memory-candidate", nil, 404, nil)
		call(actor, "POST", base+"/organize", map[string]bool{"force": true}, 404, nil)
	}
	call(alice, "POST", "/v1/work-contexts/"+other.ID+"/facts", input, 200, nil)
	var fresh workcontext.Context
	call(alice, "POST", "/v1/work-contexts", workcontext.ContextInput{Title: "fresh gmem"}, 200, &fresh)
	var freshFact workcontext.Fact
	call(alice, "POST", "/v1/work-contexts/"+fresh.ID+"/facts", input, 200, &freshFact)
	if visible, err := s.Fact(ctx, scope, fresh.ID, freshFact.ID); err != nil || visible.ID != freshFact.ID {
		t.Fatalf("fresh fact unavailable through managed storage: %+v, %v", visible, err)
	}
	if _, err := legacy.Facts(ctx, scope, fresh.ID); err == nil {
		t.Fatal("fresh desktop did not start with a gmem authority")
	}
	owner := memory.Owner{TenantID: scope.TenantID, UserID: scope.OwnerID}
	personal := memory.PersonalManager(cfg.MemoryDir, owner)
	personalOp := uuid.New()
	if _, err := personal.CutoverDurable(ctx, personalOp); err != nil {
		t.Fatal(err)
	}
	ownerCtx := memory.WithOwner(ctx, owner)
	verifiedVersion := fact.Version
	call(alice, "POST", base+"/facts/"+fact.ID+"/memory-candidate", nil, 200, &fact)
	if fact.MemoryCandidateID == "" || fact.Version != verifiedVersion {
		t.Fatalf("personal inbox reference changed the evidence version: %+v", fact)
	}
	firstProposal := fact.MemoryCandidateID
	call(alice, "POST", base+"/facts/"+fact.ID+"/memory-candidate", nil, 200, &fact)
	if fact.MemoryCandidateID != firstProposal || fact.Version != verifiedVersion {
		t.Fatalf("proposal replay changed its reference: %+v", fact)
	}
	accepted, err := service.AcceptMemoryCandidate(ownerCtx, memory.AcceptCandidateInput{Fingerprint: firstProposal})
	if err != nil || accepted.Origin == nil || accepted.Origin.FactID != fact.ID || accepted.Origin.FactVersion != verifiedVersion {
		t.Fatalf("promotion lost its desktop origin: %+v %v", accepted, err)
	}
	var recalled []workcontext.Fact
	call(alice, "GET", base+"/recall?q=cold-standby", nil, 200, &recalled)
	if len(recalled) != 1 || recalled[0].ID != fact.ID || recalled[0].Version != fact.Version {
		t.Fatalf("recall: %+v", recalled)
	}
	if automatic, err := s.RecallCurrent(ctx, scope, pilot.ID, "cold-standby"); err != nil || len(automatic) != 1 || automatic[0].ID != fact.ID {
		t.Fatalf("automatic recall: %+v, %v", automatic, err)
	}
	replacementInput := input
	replacementInput.SupersedesID = fact.ID
	replacementInput.Content += " revised"
	mismatched := replacementInput
	mismatched.Scope = `{"env":"other"}`
	call(alice, "POST", base+"/facts", mismatched, 400, nil)
	call(alice, "POST", "/v1/work-contexts/"+other.ID+"/facts", replacementInput, 400, nil)
	var replacement workcontext.Fact
	call(alice, "POST", base+"/facts", replacementInput, 200, &replacement)
	if beforeReview, err := s.Fact(ctx, scope, pilot.ID, fact.ID); err != nil || beforeReview != fact {
		t.Fatalf("candidate replaced its predecessor before confirmation: %+v, %v", beforeReview, err)
	}
	confirm := workcontext.FactReview{Status: "confirmed", IfVersion: replacement.Version}
	confirmBody, err := json.Marshal(confirm)
	if err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- request(alice, "PATCH", base+"/facts/"+replacement.ID, confirmBody) }()
	}
	statuses := []int{}
	var reviewed workcontext.Fact
	for range 2 {
		out := <-responses
		statuses = append(statuses, out.Code)
		if out.Code == 200 {
			if err := json.Unmarshal(out.Body.Bytes(), &reviewed); err != nil {
				t.Fatal(err)
			}
		}
	}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{200, 409}) {
		t.Fatalf("same version replacement requests: %v", statuses)
	}
	replacement = reviewed
	superseded, err := s.Fact(ctx, scope, pilot.ID, fact.ID)
	if err != nil || superseded.Status != "superseded" || superseded.Version != fact.Version+1 {
		t.Fatalf("replaced fact: %+v, %v", superseded, err)
	}
	call(alice, "GET", base+"/recall?q=cold-standby", nil, 200, &recalled)
	if len(recalled) != 1 || recalled[0].ID != replacement.ID || recalled[0].Version != replacement.Version {
		t.Fatalf("recall after replacement: %+v", recalled)
	}
	if records, err := service.ListMemory(ownerCtx, memory.SearchOptions{Query: "cold-standby", Automatic: true}); err != nil || len(records) != 0 {
		t.Fatalf("personal recall included superseded desktop evidence: %+v %v", records, err)
	}
	var snapshot memorymigration.DesktopSnapshot
	if err := json.Unmarshal(migrate("export"), &snapshot); err != nil || len(snapshot.Facts) != 2 ||
		!slices.Contains(snapshot.Facts, superseded) || !slices.Contains(snapshot.Facts, replacement) {
		t.Fatalf("export: %+v, %v", snapshot.Facts, err)
	}
	type auditChange struct {
		ChangeID    string           `json:"change_id"`
		BatchID     string           `json:"batch_id"`
		EffectiveAt string           `json:"effective_at"`
		Fact        workcontext.Fact `json:"fact"`
	}
	type auditReport struct {
		Changes        []auditChange
		Dreams         []workcontext.CutoverDreamReceipt
		CandidateLinks []workcontext.FactCandidateLink `json:"candidate_links"`
	}
	var audit auditReport
	wantLink := workcontext.FactCandidateLink{FactID: fact.ID, FactVersion: verifiedVersion, Fingerprint: firstProposal}
	if err := json.Unmarshal(migrate("audit"), &audit); err != nil || len(audit.Changes) != 5 ||
		!slices.Equal(audit.CandidateLinks, []workcontext.FactCandidateLink{wantLink}) {
		t.Fatalf("audit: %+v, %v", audit, err)
	}
	confirmed, retired := audit.Changes[3], audit.Changes[4]
	if confirmed.BatchID == "" || confirmed.BatchID != retired.BatchID ||
		confirmed.EffectiveAt == "" || confirmed.EffectiveAt != retired.EffectiveAt ||
		confirmed.ChangeID == retired.ChangeID || confirmed.Fact != replacement || retired.Fact != superseded {
		t.Fatalf("expected one audit batch for the replacement: %+v %+v", confirmed, retired)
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
	var queued struct{ Queued bool }
	call(alice, "POST", base+"/organize", map[string]bool{"force": true}, 200, &queued)
	if !queued.Queued {
		t.Fatal("cutover Dream did not queue through HTTP")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var runs []map[string]any
		call(alice, "GET", base+"/memory/runs", nil, 200, &runs)
		if len(runs) == 1 && runs[0]["status"] == "completed" {
			result := runs[0]["result"].(map[string]any)
			if result["summary"] != "Verified isolated Dream" {
				t.Fatalf("Dream result unavailable through HTTP: %+v", result)
			}
			break
		}
		if time.Now().After(deadline) || len(runs) > 0 && runs[0]["status"] == "failed" {
			t.Fatalf("cutover Dream did not complete through HTTP: %+v", runs)
		}
		time.Sleep(10 * time.Millisecond)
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
	if _, err := personal.RollbackDurable(personalOp); err != nil {
		t.Fatal(err)
	}
	if record, err := personal.Get(accepted.ID); err != nil || record.Origin == nil || *record.Origin != *accepted.Origin {
		t.Fatalf("personal rollback lost the desktop origin: %+v %v", record, err)
	}
	call(alice, "PATCH", base+"/facts/"+replacement.ID, workcontext.FactReview{Status: "rejected", IfVersion: replacement.Version}, 200, &replacement)
	var retained auditReport
	if err := json.Unmarshal(migrate("audit"), &retained); err != nil || !slices.Equal(retained.Changes, audit.Changes) ||
		!slices.Equal(retained.CandidateLinks, audit.CandidateLinks) || len(retained.Dreams) != 1 ||
		!bytes.Contains(retained.Dreams[0].Result, []byte("Verified isolated Dream")) {
		t.Fatalf("audit after rollback and legacy write: %+v, %v", retained, err)
	}
}
