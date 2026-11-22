package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/llmcapture"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/automation"
	"github.com/tim5wang/godex/internal/domain/events"
)

const (
	baselineResponseText = "A03 stub result"
	baselineEndpointPath = "/responses"
)

type baselinePhase struct {
	name   string
	ledger string
}

type contextBaselineRow struct {
	Turn                    int                      `json:"turn"`
	Phase                   string                   `json:"phase"`
	Endpoint                string                   `json:"endpoint"`
	Model                   string                   `json:"model"`
	FirstSessionRequest     bool                     `json:"first_session_request"`
	SystemTokens            int                      `json:"system_estimated_tokens"`
	MessageTokens           int                      `json:"message_estimated_tokens"`
	SchemaTokens            int                      `json:"schema_estimated_tokens"`
	ToolCatalogTokens       int                      `json:"tool_catalog_estimated_tokens"`
	RuntimeTailTokens       int                      `json:"runtime_tail_estimated_tokens"`
	TotalTokens             int                      `json:"total_estimated_tokens"`
	ContextSources          []protocol.ContextSource `json:"context_sources"`
	InputItems              int                      `json:"input_items"`
	CommonPrefixItems       int                      `json:"common_prefix_items"`
	FirstChangedItem        *int                     `json:"first_changed_item"`
	SystemFingerprint       string                   `json:"system_fingerprint"`
	ToolsFingerprint        string                   `json:"tools_fingerprint"`
	SettingsFingerprint     string                   `json:"settings_fingerprint"`
	CacheMode               string                   `json:"cache_mode"`
	LocalTTFTMS             int64                    `json:"local_ttft_ms"`
	LocalCompletionMS       int64                    `json:"local_completion_ms"`
	Completed               bool                     `json:"completed"`
	ProviderInputTokens     *int                     `json:"provider_input_tokens"`
	ProviderCacheReadTokens *int                     `json:"provider_cache_read_tokens"`
	ProviderCacheReadRatio  *float64                 `json:"provider_cache_read_ratio"`
	ProviderTotalTokens     *int                     `json:"provider_total_tokens"`
}

func TestRuntimeContextBaseline(t *testing.T) {
	for _, scenario := range []struct {
		model     string
		cacheMode string
	}{
		{model: "gpt-5.6-terra", cacheMode: "explicit"},
		{model: "gpt-5.1", cacheMode: "server_default"},
	} {
		t.Run(scenario.model, func(t *testing.T) {
			runRuntimeContextBaseline(t, scenario.model, scenario.cacheMode)
		})
	}
}

func runRuntimeContextBaseline(t *testing.T, model, cacheMode string) {
	var requestCount atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != baselineEndpointPath {
			http.Error(w, "unexpected baseline request", http.StatusNotFound)
			return
		}
		requestCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", baselineResponseText)
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", baselineResponseText)
	}))
	t.Cleanup(server.Close)

	capture := llmcapture.New(llmcapture.Options{DumpDir: t.TempDir()})
	t.Cleanup(capture.Close)
	if err := capture.SetEnabled(true); err != nil {
		t.Fatalf("enable capture: %v", err)
	}

	a := newTestAgent(t, 1_000_000)
	a.RegisterTools()
	a.cfg.Model = model
	a.client = conversation.NewOpenAIResponsesClient(server.URL, "a03-local", 5*time.Second)
	sessionID := "a03-" + strings.ReplaceAll(model, ".", "-")
	a.registerUsageHook(sessionID)
	if slices.Contains(a.toolHandler.Catalog().ActiveBundles, bundlePackages) {
		t.Fatalf("%q must start inactive", bundlePackages)
	}

	var phases []baselinePhase
	var requests []events.ModelRequestPayload
	var reply string
	sink := events.SinkFunc(func(event events.Event) {
		switch payload := event.Payload.(type) {
		case events.ModelRequestPayload:
			if event.Type == events.EventModelRequestCompleted {
				requests = append(requests, payload)
			}
		case events.TextPayload:
			if event.Type == events.EventAssistantMessageComplete {
				reply = payload.Text
			}
		}
	})
	run := func(name, ledger string) {
		t.Helper()
		phases = append(phases, baselinePhase{name: name, ledger: ledger})
		a.AddMessage("A03 synthetic exchange " + name)
		reply = ""
		err := a.RunWithOptions(context.Background(), RunOptions{
			SessionID: sessionID,
			TurnID:    fmt.Sprintf("a03-%02d", len(phases)),
			Sink:      sink,
			RuntimeContext: automation.SessionContext{
				SessionID:     sessionID,
				Source:        "a03_context_baseline",
				ProjectLedger: ledger,
				// Freshness uses wall time. The agent's date prompt uses the fixed test clock.
				ProjectLedgerUpdatedAt: time.Now(),
			},
		})
		if err != nil || reply != baselineResponseText {
			t.Fatalf("%s: reply=%q err=%v", name, reply, err)
		}
	}

	run("cold", "")
	for i := 1; i <= 20; i++ {
		run(fmt.Sprintf("append_%02d", i), "")
	}
	for i := 1; i <= 3; i++ {
		run(fmt.Sprintf("changed_tail_%d", i), fmt.Sprintf("A03 ledger progress step %d", i))
	}

	run("bundle_before", "")
	a.ActivateBundles(bundlePackages)
	run("bundle_after", "")
	if !slices.Contains(a.toolHandler.Catalog().ActiveBundles, bundlePackages) {
		t.Fatalf("%q did not activate", bundlePackages)
	}

	run("compaction_before", "")
	if summary, err := a.CompactConversationWithMode("fast"); err != nil || !strings.Contains(summary, "## Session Compaction Summary") {
		t.Fatalf("explicit fast compaction: summary=%q err=%v", summary, err)
	}
	run("compaction_after", "")

	records, err := llmcapture.ReadAllFromFile(capture.DumpPath())
	if err != nil {
		t.Fatalf("read capture: %v", err)
	}
	want := len(phases)
	if len(records) != want || len(requests) != want || requestCount.Load() != int64(want) {
		t.Fatalf("expected %d turns, got %d captures, %d completion events and %d HTTP requests", want, len(records), len(requests), requestCount.Load())
	}
	if usage := a.cacheUsageSnapshot(); usage.Calls != 0 {
		t.Fatalf("usage-free SSE fixture must leave provider cache metrics empty: %+v", usage)
	}
	for i, record := range records {
		phase := phases[i]
		timing := requests[i]
		if record.Request.Model != model || record.Response == nil || protocol.BlocksText(record.Response.Content) != baselineResponseText || record.Response.Usage != nil {
			t.Fatalf("%s: unexpected captured model or response", phase.name)
		}
		if timing.FirstTokenAt.IsZero() || timing.CompletedAt.Before(timing.FirstTokenAt) {
			t.Fatalf("%s: missing or unordered request timings: %+v", phase.name, timing)
		}
		diagnostics := record.Diagnostics
		if diagnostics == nil || len(diagnostics.InputHashes) == 0 || diagnostics.SystemHash == "" ||
			diagnostics.ToolsHash == "" || diagnostics.SettingsHash == "" || diagnostics.CacheMode != cacheMode {
			t.Fatalf("%s: expected %s request diagnostics, got %+v", phase.name, cacheMode, diagnostics)
		}
		if phase.ledger != "" && !strings.Contains(record.Request.RuntimeTail, phase.ledger) {
			t.Fatalf("%s: changed ledger absent from captured runtime tail", phase.name)
		}
		if phase.name == "bundle_after" && diagnostics.ToolsHash == records[i-1].Diagnostics.ToolsHash {
			t.Fatal("bundle activation left the tools fingerprint unchanged")
		}
		if strings.HasPrefix(phase.name, "append_") {
			previous := records[i-1].Diagnostics
			if diagnostics.SystemHash != previous.SystemHash || diagnostics.ToolsHash != previous.ToolsHash ||
				diagnostics.SettingsHash != previous.SettingsHash || diagnostics.CommonPrefixItems != len(previous.InputHashes) {
				t.Fatalf("%s: append-only turn changed the preceding request prefix", phase.name)
			}
		}
		logRuntimeContextBaseline(t, i+1, phase.name, record, timing)
	}
}

func logRuntimeContextBaseline(t *testing.T, turn int, phase string, record *llmcapture.Record, timing events.ModelRequestPayload) {
	t.Helper()
	request, diagnostics := record.Request, record.Diagnostics
	row := contextBaselineRow{
		Turn:                turn,
		Phase:               phase,
		Endpoint:            baselineEndpointPath,
		Model:               request.Model,
		FirstSessionRequest: turn == 1,
		SystemTokens:        compress.CountTokens(request.System),
		SchemaTokens:        estimateToolSchemas(request.Tools),
		RuntimeTailTokens:   compress.CountTokens(request.RuntimeTail),
		ContextSources:      request.ContextSources,
		InputItems:          len(diagnostics.InputHashes),
		CommonPrefixItems:   diagnostics.CommonPrefixItems,
		FirstChangedItem:    diagnostics.FirstChangedItem,
		SystemFingerprint:   diagnostics.SystemHash,
		ToolsFingerprint:    diagnostics.ToolsHash,
		SettingsFingerprint: diagnostics.SettingsHash,
		CacheMode:           diagnostics.CacheMode,
		LocalTTFTMS:         timing.TTFTMS,
		LocalCompletionMS:   timing.DurationMS,
		Completed:           true,
	}
	for _, message := range request.Messages {
		captured := protocol.Message{Role: message.Role, Content: message.Content}
		row.MessageTokens += estimateMessage(captured)
		if _, availability, found := strings.Cut(protocol.MessageText(captured), "# Tool Availability\n"); found {
			section, _, _ := strings.Cut(availability, "\n\n# ")
			row.ToolCatalogTokens += compress.CountTokens("# Tool Availability\n" + section)
		}
	}
	row.TotalTokens = row.SystemTokens + row.MessageTokens + row.SchemaTokens + row.RuntimeTailTokens
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("%s: marshal baseline row: %v", phase, err)
	}
	t.Logf("A03_CONTEXT %s", data)
}

// The opt-in provider comparison uses the same current prompt code and
// changes only whether the two delivery bundles are active.
func TestLiveRuntimeContextDeliveryCache(t *testing.T) {
	id := strings.TrimSpace(os.Getenv("GODEX_M2_CACHE_PROFILE"))
	if id == "" {
		t.Skip("set GODEX_M2_CACHE_PROFILE to a configured profile")
	}
	manager, err := config.NewManager(config.Options{ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	profile, ok := manager.Current().ModelProfileByID(id)
	if !ok || profile.APIKey == "" {
		t.Fatal("profile is unavailable or has no credentials")
	}
	profile.MaxTokens = 256
	for _, preloaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("preloaded=%t", preloaded), func(t *testing.T) {
			cfg := newTestAgent(t, 1_000_000).cfg
			cfg.DefaultProfileID, cfg.Model, cfg.MaxTokens = id, profile.Model, 256
			cfg.ModelProfiles = map[string]config.ModelProfileConfig{id: profile}
			sessionID := fmt.Sprintf("m2-cache-%t-%d", preloaded, time.Now().UnixNano())
			a := NewForSession(cfg, NewSharedDependencies(cfg), sessionID)
			a.RegisterTools()
			a.ApplyTemplate(templates.AgentTemplate{ID: templates.BuiltinDefault, Memory: templates.MemoryNone})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := a.WaitBackground(ctx); err != nil {
					t.Errorf("drain fixture background work: %v", err)
				}
			})
			if preloaded {
				a.ActivateBundles(bundleTaskBoard, bundleDelivery)
			}
			var usage []events.ModelRequestPayload
			reply := ""
			sink := events.SinkFunc(func(event events.Event) {
				if event.Type == events.EventAssistantMessageComplete {
					if text, ok := event.Payload.(events.TextPayload); ok {
						reply = strings.TrimSpace(text.Text)
					}
				}
				if event.Type == events.EventModelRequestCompleted {
					if model, ok := event.Payload.(events.ModelRequestPayload); ok {
						usage = append(usage, model)
					}
				}
			})
			for i := 1; i <= 6; i++ {
				reply = ""
				a.AddMessage(fmt.Sprintf("Synthetic cache run %s. Compute %d + 17. Reply with only the number. Do not call tools.", sessionID, i))
				err := a.RunWithOptions(t.Context(), RunOptions{SessionID: sessionID, TurnID: fmt.Sprintf("turn-%d", i), Sink: sink})
				if err != nil || len(usage) != i || reply != fmt.Sprint(i+17) {
					t.Fatalf("turn %d: requests=%d, reply=%q, error=%v", i, len(usage), reply, err)
				}
				row := usage[i-1]
				t.Logf("M2_CACHE provider=%s model=%s preloaded=%t turn=%d uncached=%d read=%d write=%d output=%d",
					profile.Provider, profile.Model, preloaded, i, row.InputTokens, row.CacheReadTokens, row.CacheWriteTokens, row.OutputTokens)
			}
		})
	}
}
