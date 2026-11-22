package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/services/backend"
	"github.com/tim5wang/godex/internal/services/commands"
	"github.com/tim5wang/godex/internal/tui/mintui"
)

func TestSessionEntryHTTPAndTUIShareLifecycle(t *testing.T) {
	const webToken = "session-entry-token"
	cfg := newTestConfig(t)
	cfg.WebToken = webToken
	manager := newTestManager(t, cfg)
	caller := &stubCaller{
		responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("unexpected completion")}}},
		started:   make(chan struct{}, 1),
		block:     make(chan struct{}),
	}
	service := backend.NewService(cfg, agent.NewSharedDependenciesWithCaller(cfg, caller), commands.NewService(cfg))
	server := httptest.NewServer(NewHandler(manager, service, nil, nil, nil, nil, nil))
	t.Cleanup(server.Close)

	openResp := doJSONWithToken(t, http.MethodPost, server.URL+"/sessions", map[string]any{
		"locator": map[string]string{"channel": "local", "key": "entry-http"},
	}, webToken)
	defer openResp.Body.Close()
	if openResp.StatusCode != http.StatusOK {
		t.Fatalf("open session status = %d", openResp.StatusCode)
	}
	var opened backend.OpenedSession
	if err := json.NewDecoder(openResp.Body).Decode(&opened); err != nil {
		t.Fatalf("decode opened session: %v", err)
	}
	if opened.Ref == nil {
		t.Fatal("opened session has no reference")
	}

	adapter := mintui.NewBackendAdapter(service)
	reopened, err := adapter.OpenSessionRef(t.Context(), *opened.Ref)
	if err != nil || reopened.Ref == nil || *reopened.Ref != *opened.Ref {
		t.Fatalf("terminal reopened a different session: opened=%+v reopened=%+v err=%v", opened, reopened, err)
	}

	for _, test := range []struct {
		name   string
		cursor string
		token  string
		want   int
	}{
		{"malformed", "not-a-cursor", webToken, http.StatusBadRequest},
		{"stale", strings.Repeat("0", 64), webToken, http.StatusConflict},
		{"invalid token", "", "revoked-token", http.StatusUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			resp := sessionEntryEventsRequest(t, server.URL, opened.SessionID, "", test.cursor, test.token)
			defer resp.Body.Close()
			if resp.StatusCode != test.want {
				t.Fatalf("event stream status = %d, want %d", resp.StatusCode, test.want)
			}
		})
	}

	submitted, err := adapter.SubmitAsync(context.Background(), opened.SessionID, message.NewCLIEnvelope(opened.SessionID, "local-operator", "terminal turn", time.Now()))
	if err != nil {
		t.Fatalf("submit terminal turn: %v", err)
	}
	t.Cleanup(func() {
		_, _ = service.CancelTurn(context.Background(), opened.SessionID, submitted.TurnID)
		waitForHTTPSnapshot(t, service, opened.SessionID, func(snapshot backend.Snapshot) bool {
			return !snapshot.Running
		})
	})
	select {
	case <-caller.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for terminal turn to start")
	}

	firstStream := sessionEntryEventsRequest(t, server.URL, opened.SessionID, submitted.TurnID, "", webToken)
	defer firstStream.Body.Close()
	if firstStream.StatusCode != http.StatusOK {
		t.Fatalf("first events status = %d", firstStream.StatusCode)
	}
	anchorID, accepted := readSessionEntrySSE(t, bufio.NewReader(firstStream.Body))
	if anchorID == "" || accepted.Type != events.EventUserMessageAccepted || accepted.TurnID != submitted.TurnID {
		t.Fatalf("first SSE event = id:%q event:%+v", anchorID, accepted)
	}
	payload, ok := accepted.Payload.(map[string]any)
	if !ok || payload["source"] != string(message.SourceCLI) {
		t.Fatalf("accepted payload does not preserve TUI CLI source: %#v", accepted.Payload)
	}
	metadata, ok := payload["metadata"].(map[string]any)
	if !ok || metadata["entrypoint"] != "tui" || metadata["actor_user_id"] != "local-operator" {
		t.Fatalf("accepted metadata = %#v", payload["metadata"])
	}
	firstStream.Body.Close()

	cancelResp := doJSONWithToken(t, http.MethodPost, server.URL+"/sessions/"+opened.SessionID+"/turns/"+submitted.TurnID+"/cancel", map[string]any{}, webToken)
	if cancelResp.StatusCode != http.StatusOK {
		cancelResp.Body.Close()
		t.Fatalf("cancel turn status = %d", cancelResp.StatusCode)
	}
	cancelResp.Body.Close()

	resumed := sessionEntryEventsRequest(t, server.URL, opened.SessionID, submitted.TurnID, anchorID, webToken)
	if resumed.StatusCode != http.StatusOK {
		resumed.Body.Close()
		t.Fatalf("resumed events status = %d", resumed.StatusCode)
	}
	defer resumed.Body.Close()
	resumedReader := bufio.NewReader(resumed.Body)
	for {
		id, event := readSessionEntrySSE(t, resumedReader)
		if id == anchorID || event.Type == events.EventUserMessageAccepted {
			t.Fatalf("replayed anchor event after %q: id=%q event=%+v", anchorID, id, event)
		}
		if event.Type != events.EventTurnCompleted || event.TurnID != submitted.TurnID {
			continue
		}
		completion, ok := event.Payload.(map[string]any)
		if !ok || completion["status"] != "canceled" {
			t.Fatalf("turn completion payload = %#v, want canceled", event.Payload)
		}
		break
	}
}

func sessionEntryEventsRequest(t *testing.T, baseURL, sessionID, turnID, cursor, token string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	url := baseURL + "/sessions/" + sessionID + "/events"
	if turnID != "" {
		url += "?turn_id=" + turnID
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new events request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("events request: %v", err)
	}
	return resp
}

func readSessionEntrySSE(t *testing.T, reader *bufio.Reader) (string, events.Event) {
	t.Helper()
	var id string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE event: %v", err)
		}
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
		case strings.HasPrefix(line, "data: "):
			var event events.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				t.Fatalf("decode SSE event: %v", err)
			}
			return id, event
		}
	}
}
