package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/domain/events"
	"github.com/tim5wang/godex/internal/sessionstore"
)

const legacyFixtureSessionID = "web-b7387795bca5d32f"
const legacyFixtureTurnID = "turn-legacy-1"

var legacyFixtureLocator = SessionLocator{
	Channel: "web",
	Key:     "legacy-fixture",
	Metadata: map[string]string{
		sessionProjectDirMetadataKey: "/tmp/godex-legacy-fixture",
	},
}

func TestOpenLegacySessionFixtureCompatibility(t *testing.T) {
	if got := stableSessionID(legacyFixtureLocator); got != legacyFixtureSessionID {
		t.Fatalf("legacy fixture session id = %q, want %q", got, legacyFixtureSessionID)
	}
	forEachSessionBackend(t, func(t *testing.T, cfg *config.Config) {
		service := newTestService(cfg, &stubCaller{responses: []protocol.Response{{Content: []protocol.Block{protocol.TextBlock("unused")}}}})
		assertTestSessionBackend(t, cfg, service)
		source := sessionstore.NewJSONStore(filepath.Join("testdata", "legacy_session"))
		if err := sessionstore.CopySession(t.Context(), service.store, source, legacyFixtureSessionID); err != nil {
			t.Fatalf("seed legacy fixture: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cfg.SessionsDir, legacyFixtureSessionID)); !os.IsNotExist(err) {
			t.Fatalf("SQLite fixture must not fall back to a JSON session directory, stat err=%v", err)
		}

		opened, err := service.OpenSession(t.Context(), legacyFixtureLocator)
		if err != nil {
			t.Fatalf("open legacy session: %v", err)
		}
		if opened.SessionID != legacyFixtureSessionID {
			t.Fatalf("opened session id = %q, want %q", opened.SessionID, legacyFixtureSessionID)
		}

		snapshot, err := service.Snapshot(t.Context(), opened.SessionID)
		if err != nil {
			t.Fatalf("snapshot legacy session: %v", err)
		}
		assertLegacyFixtureSnapshot(t, snapshot)

		state, err := service.readSessionState(opened.SessionID)
		if err != nil {
			t.Fatalf("read legacy session state: %v", err)
		}
		if len(state.TranscriptRefs) != 1 || state.TranscriptRefs[0] != "legacy-web-transcript.json" {
			t.Fatalf("legacy transcript refs = %+v", state.TranscriptRefs)
		}

		assertLegacyFixtureReplay(t, service, opened.SessionID)
	})
}

func assertLegacyFixtureSnapshot(t *testing.T, snapshot Snapshot) {
	t.Helper()
	if snapshot.Locator.Channel != "web" || snapshot.Locator.Key != "legacy-fixture" || snapshot.Locator.Metadata[sessionProjectDirMetadataKey] != "/tmp/godex-legacy-fixture" {
		t.Fatalf("legacy locator = %+v", snapshot.Locator)
	}
	if len(snapshot.Messages) != 4 {
		t.Fatalf("legacy messages = %+v", snapshot.Messages)
	}
	if snapshot.Messages[0].Metadata == nil || len(snapshot.Messages[1].Content) != 1 || len(snapshot.Messages[2].Content) != 1 {
		t.Fatalf("legacy messages lost metadata or tool blocks: %+v", snapshot.Messages)
	}
	if snapshot.Messages[0].Metadata == nil {
		t.Fatalf("legacy user message metadata is missing: %+v", snapshot.Messages[0])
	}
	attachment := snapshot.Messages[0].Metadata.Attachments
	if len(attachment) != 1 || attachment[0].ID != "attachment-legacy-1" || attachment[0].Name != "legacy-note.txt" || attachment[0].MIMEType != "text/plain" || attachment[0].SizeBytes != 17 {
		t.Fatalf("legacy attachment metadata = %+v", attachment)
	}
	toolUse := snapshot.Messages[1].Content[0]
	if toolUse.Type != protocol.BlockToolUse || toolUse.ID != "tool-legacy-1" || toolUse.Name != "bash" || toolUse.Input["command"] != "cat legacy-note.txt" {
		t.Fatalf("legacy tool use = %+v", toolUse)
	}
	toolResult := snapshot.Messages[2].Content[0]
	if toolResult.Type != protocol.BlockToolResult || toolResult.ToolUseID != "tool-legacy-1" || toolResult.Content != "permission denied" || !toolResult.IsError {
		t.Fatalf("legacy tool result = %+v", toolResult)
	}
	if got := protocol.MessageText(snapshot.Messages[3]); got != "I could not read the attachment." {
		t.Fatalf("legacy assistant text = %q", got)
	}
	if len(snapshot.Turns) != 1 || snapshot.Turns[0].ID != legacyFixtureTurnID || snapshot.Turns[0].Status != "completed" || snapshot.Turns[0].LastToolName != "bash" {
		t.Fatalf("legacy turns = %+v", snapshot.Turns)
	}

	assertLegacyFixtureTimeline(t, snapshot.Timeline)
	started, ok := snapshot.Timeline[1].Payload.(map[string]any)
	if !ok || started["id"] != "tool-legacy-1" || started["name"] != "bash" {
		t.Fatalf("legacy tool start payload = %#v", snapshot.Timeline[1].Payload)
	}
	finished, ok := snapshot.Timeline[2].Payload.(map[string]any)
	if !ok || finished["id"] != "tool-legacy-1" || finished["error"] != "permission denied" {
		t.Fatalf("legacy tool finish payload = %#v", snapshot.Timeline[2].Payload)
	}
}

func assertLegacyFixtureTimeline(t *testing.T, timeline []events.Event) {
	t.Helper()
	wantTypes := []events.EventType{
		events.EventUserMessageAccepted,
		events.EventToolCallStarted,
		events.EventToolCallFinished,
		events.EventTurnCompleted,
	}
	if len(timeline) != len(wantTypes) {
		t.Fatalf("legacy timeline has %d events, want %d: %+v", len(timeline), len(wantTypes), timeline)
	}
	for i, event := range timeline {
		if event.Type != wantTypes[i] || event.TurnID != legacyFixtureTurnID || event.SessionID != legacyFixtureSessionID {
			t.Fatalf("legacy timeline event %d = %+v, want %s for %s/%s", i, event, wantTypes[i], legacyFixtureSessionID, legacyFixtureTurnID)
		}
	}
}

func assertLegacyFixtureReplay(t *testing.T, service *Service, sessionID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var replayed []events.Event
	err := service.SubscribeReplay(ctx, sessionID, events.SinkFunc(func(event events.Event) {
		replayed = append(replayed, event)
		if event.Type == events.EventTurnCompleted {
			cancel()
		}
	}), EventReplayOptions{TurnID: legacyFixtureTurnID})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("legacy replay returned %v, want context cancellation", err)
	}
	assertLegacyFixtureTimeline(t, replayed)
}

func forEachSessionBackend(t *testing.T, scenario func(*testing.T, *config.Config)) {
	t.Helper()
	cfg := newTestConfig(t)
	cfg.Storage.SessionBackend = string(sessionstore.BackendSQLite)
	cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "session-store.sqlite")
	scenario(t, cfg)
}

func assertTestSessionBackend(t *testing.T, cfg *config.Config, service *Service) {
	t.Helper()
	diag := service.SessionStoreDiagnostics(t.Context())
	if !diag.Healthy || diag.Backend != string(sessionstore.BackendSQLite) || diag.SQLitePath != cfg.Storage.SQLitePath {
		t.Fatalf("expected active %s session store, got %+v", cfg.Storage.SessionBackend, diag)
	}
}

func saveRawSessionForTest(store sessionstore.Store, data sessionstore.SessionData) error {
	if raw, ok := store.(interface {
		SaveRawTestFixture(context.Context, string, []byte, []byte) error
	}); ok {
		return raw.SaveRawTestFixture(context.Background(), data.SessionID, data.Manifest, data.State)
	}
	return store.Save(context.Background(), data)
}
