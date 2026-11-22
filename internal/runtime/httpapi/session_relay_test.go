package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/identity"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/services/relay"
)

func TestSessionRelayReplaysAfterReconnect(t *testing.T) {
	const nodeID, credential, owner = "session-node", "ck_session_test", "alice"
	cfg := newTestConfig(t)
	cfg.WebToken = "node-local-token"
	cfg.Control.NodeID = nodeID
	cfg.Control.Credential = credential
	t.Setenv("GODEX_CONTROL_NODE_ID", nodeID)
	t.Setenv("GODEX_CONTROL_CREDENTIAL", credential)
	manager := newTestManager(t, cfg)
	unblock := make(chan struct{})
	caller := &stubCaller{
		responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("done")}}},
		started:   make(chan struct{}, 1),
		block:     unblock,
	}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	api := NewHandler(manager, service, nil, nil, nil, nil, nil)
	streamClosed := make(chan struct{}, 4)
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/events") && r.Context().Err() != nil {
			streamClosed <- struct{}{}
		}
	})
	hub := relay.NewHub(func(id, key string) bool { return id == nodeID && key == credential })
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	principal := func(r *http.Request) identity.Principal {
		user := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch user {
		case owner, "bob":
			return identity.Principal{UserID: user, TenantID: "team", Kind: identity.KindUser}
		case "eve":
			return identity.Principal{UserID: user, TenantID: "other-team", Kind: identity.KindUser}
		default:
			return identity.Principal{}
		}
	}
	proxy := relay.NewProxyHandler(hub, func(r *http.Request) bool { return principal(r).Valid() })
	proxy.AuthorizeNode = func(r *http.Request, id string) identity.Decision {
		return (identity.Policy{}).Authorize(principal(r), identity.NodeRef{
			ID: id, TenantID: "team", OwnerUserID: owner, Visibility: identity.VisibilityTenant,
		})
	}
	mux := http.NewServeMux()
	mux.Handle("/api/relay", hub)
	mux.Handle("/api/control/nodes/", http.StripPrefix("/api", proxy))
	center := httptest.NewServer(mux)
	t.Cleanup(center.Close)
	bridge := httptest.NewServer(http.HandlerFunc(NewCenterBridge(center.URL, owner).ServeProxy))
	t.Cleanup(bridge.Close)

	startRelay := func() func() {
		t.Helper()
		client := relay.NewAgent(relay.AgentConfig{
			CenterURL: "ws" + strings.TrimPrefix(center.URL, "http") + "/api/relay",
			NodeID:    nodeID, Credential: credential, Handler: node,
		})
		if err := client.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		stop := func() { _ = client.Stop(context.Background()) }
		t.Cleanup(stop)
		waitSessionRelay(t, func() bool { return hub.IsOnline(nodeID) })
		return stop
	}
	stopRelay := startRelay()

	proxyPath := "/control/nodes/" + nodeID + "/proxy"
	centerBase := center.URL + "/api" + proxyPath
	bridgeBase := bridge.URL + proxyPath
	var opened backend.OpenedSession
	openResp := doJSONWithToken(t, http.MethodPost, centerBase+"/sessions", map[string]any{
		"locator": map[string]string{"channel": "local", "key": "relay-replay"},
	}, owner)
	readSessionRelayJSON(t, openResp, http.StatusOK, &opened)
	if opened.Ref == nil || opened.Ref.OwnerNodeID != nodeID || opened.Ref.SessionID != opened.SessionID {
		t.Fatalf("unexpected session ref %+v", opened.Ref)
	}
	var submitted backend.SubmitResult
	submitResp := doJSONWithToken(t, http.MethodPost, centerBase+"/sessions/"+opened.SessionID+"/messages", map[string]string{"text": "relay turn"}, owner)
	readSessionRelayJSON(t, submitResp, http.StatusAccepted, &submitted)
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		waitForHTTPSnapshot(t, service, opened.SessionID, func(snapshot backend.Snapshot) bool { return !snapshot.Running })
	})
	select {
	case <-caller.started:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not start")
	}

	sessionPath := "/sessions/" + opened.SessionID
	turnPath := sessionPath + "/turns/" + submitted.TurnID + "?owner_node_id="
	eventsPath := sessionPath + "/events?turn_id=" + submitted.TurnID + "&owner_node_id="
	for _, base := range []string{centerBase, bridgeBase} {
		var turn backend.TurnRecord
		readSessionRelayJSON(t, sessionRelayGet(t, base+turnPath+nodeID, owner, ""), http.StatusOK, &turn)
		if turn.ID != submitted.TurnID || turn.CompletedAt != nil {
			t.Fatalf("%s turn = %+v, want the live turn", base, turn)
		}
	}
	for _, test := range []struct {
		name, suffix, actor, cursor string
		want                        int
	}{
		{"wrong event owner", eventsPath + "wrong-node", owner, "", http.StatusNotFound},
		{"wrong turn owner", turnPath + "wrong-node", owner, "", http.StatusNotFound},
		{"blank owner", eventsPath, owner, "", http.StatusBadRequest},
		{"other session owner", eventsPath + nodeID, "bob", "", http.StatusNotFound},
		{"other tenant", turnPath + nodeID, "eve", "", http.StatusForbidden},
		{"malformed cursor via relay", eventsPath + nodeID, owner, "invalid", http.StatusBadRequest},
		{"expired cursor via relay", eventsPath + nodeID, owner, strings.Repeat("0", 64), http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			resp := sessionRelayGet(t, centerBase+test.suffix, test.actor, test.cursor)
			defer resp.Body.Close()
			if resp.StatusCode != test.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, test.want)
			}
		})
	}

	legacy := sessionRelayGet(t, centerBase+sessionPath+"/events?replay=active", owner, "")
	_, accepted := readSessionEntrySSE(t, bufio.NewReader(legacy.Body))
	if accepted.TurnID != submitted.TurnID {
		t.Fatalf("legacy replay returned turn %q", accepted.TurnID)
	}
	_ = legacy.Body.Close()
	waitSessionRelayStreamClosed(t, streamClosed)

	first := sessionRelayGet(t, centerBase+eventsPath+nodeID, owner, "")
	firstReader := bufio.NewReader(first.Body)
	cursor, accepted := readSessionEntrySSE(t, firstReader)
	if first.StatusCode != http.StatusOK || cursor == "" || accepted.Type != events.EventUserMessageAccepted || accepted.TurnID != submitted.TurnID {
		t.Fatalf("initial stream status=%d cursor=%q event=%+v", first.StatusCode, cursor, accepted)
	}
	stopRelay()
	waitSessionRelay(t, func() bool { return !hub.IsOnline(nodeID) })
	tail, err := io.ReadAll(firstReader)
	if err != nil || strings.Contains(string(tail), `{"error":`) {
		t.Fatalf("disconnected SSE tail = %q, err=%v", tail, err)
	}
	_ = first.Body.Close()
	waitSessionRelayStreamClosed(t, streamClosed)
	offline := sessionRelayGet(t, centerBase+turnPath+nodeID, owner, "")
	body, err := io.ReadAll(offline.Body)
	_ = offline.Body.Close()
	if err != nil || offline.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "node offline") {
		t.Fatalf("offline request status=%d body=%q err=%v", offline.StatusCode, body, err)
	}

	close(unblock)
	waitForHTTPSnapshot(t, service, opened.SessionID, func(snapshot backend.Snapshot) bool { return !snapshot.Running })
	startRelay()
	resumed := sessionRelayGet(t, bridgeBase+eventsPath+nodeID, owner, cursor)
	defer resumed.Body.Close()
	if resumed.StatusCode != http.StatusOK {
		t.Fatalf("resumed stream status = %d", resumed.StatusCode)
	}
	reader := bufio.NewReader(resumed.Body)
	for {
		id, event := readSessionEntrySSE(t, reader)
		if id == cursor || event.Type == events.EventUserMessageAccepted || event.TurnID != submitted.TurnID {
			t.Fatalf("unexpected resumed event id:%q event:%+v", id, event)
		}
		if event.Type == events.EventTurnCompleted {
			break
		}
	}
}

func sessionRelayGet(t *testing.T, url, token, cursor string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if strings.Contains(url, "/events?") {
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Last-Event-ID", cursor)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func readSessionRelayJSON(t *testing.T, resp *http.Response, want int, dest any) {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want %d, body=%q", resp.StatusCode, want, body)
	}
	if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
		t.Fatal(err)
	}
}

func waitSessionRelay(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("relay status did not change")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitSessionRelayStreamClosed(t *testing.T, closed <-chan struct{}) {
	t.Helper()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the node did not close its SSE subscription")
	}
}
