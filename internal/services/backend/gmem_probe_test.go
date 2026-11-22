//go:build gmem_probe

package backend

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tim5wang/gmem/extract"
	gmem "github.com/tim5wang/gmem/memory"
	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestGmemProbePartitionsAndReopen(t *testing.T) {
	service := newTestService(newTestConfig(t), &stubCaller{})
	t.Cleanup(func() {
		if err := service.CloseWorkContexts(); err != nil {
			t.Error(err)
		}
	})
	contexts, err := service.WorkContexts()
	if err != nil {
		t.Fatal(err)
	}
	alice := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "alice"})
	bob := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "bob"})
	otherTenant := memory.WithOwner(t.Context(), memory.Owner{TenantID: "other", UserID: "alice"})
	createDesktop := func(ctx context.Context, title string) string {
		t.Helper()
		owner, _ := memory.OwnerFromContext(ctx)
		d, err := contexts.Create(ctx, workcontext.Scope{TenantID: owner.TenantID, OwnerID: owner.UserID}, workcontext.ContextInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	root := t.TempDir()
	now := time.Now().Add(-time.Hour).Truncate(time.Second)
	partitions := []struct {
		ctx       context.Context
		desktopID string
		query     string
	}{
		{alice, "", "alicepersonal"},
		{bob, "", "bobpersonal"},
		{otherTenant, "", "othertenant"},
		{alice, createDesktop(alice, "Architecture"), "alicedesktop"},
		{alice, createDesktop(alice, "Operations"), "aliceotherdesk"},
		{bob, createDesktop(bob, "Architecture"), "bobdesktop"},
	}
	ids := make([]string, len(partitions))
	for i, partition := range partitions {
		probe, err := service.OpenGmemProbe(partition.ctx, root, partition.desktopID, nil)
		if err != nil {
			t.Fatal(err)
		}
		written, err := probe.Remember(partition.ctx, memory.TypeWorkFact, "上线验证 "+partition.query, now)
		closeErr := probe.Close()
		if err != nil || closeErr != nil || len(written.Writes) != 1 {
			t.Fatalf("write %s: %+v, %v, close: %v", partition.query, written, err, closeErr)
		}
		ids[i] = written.Writes[0].ID
	}
	files, err := filepath.Glob(filepath.Join(root, "*.sqlite"))
	if err != nil || len(files) != len(partitions) {
		t.Fatalf("expected one database per partition: got %d, %v", len(files), err)
	}
	var diskBytes int64
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		diskBytes += info.Size()
	}
	t.Logf("%d closed partition databases with one record each use %d bytes", len(files), diskBytes)
	for i, partition := range partitions {
		t.Run(partition.query, func(t *testing.T) {
			probe, err := service.OpenGmemProbe(partition.ctx, root, partition.desktopID, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Close()
			for j, item := range partitions {
				result, err := probe.Recall(partition.ctx, item.query, nil)
				if err != nil {
					t.Fatal(err)
				}
				if i == j {
					if len(result.Items) != 1 || result.Items[0].Memory.ID != ids[i] {
						t.Fatalf("reopened partition lost its own record: %+v", result)
					}
					continue
				}
				if len(result.Items) != 0 {
					t.Fatalf("cross-partition recall for %s: %+v", item.query, result.Items)
				}
				if _, err := probe.service.Get(partition.ctx, ids[j]); !errors.Is(err, gmem.ErrNotFound) {
					t.Fatalf("cross-partition get: %v", err)
				}
				if history, err := probe.service.History(partition.ctx, ids[j]); len(history.Entries) != 0 || !errors.Is(err, gmem.ErrNotFound) {
					t.Fatalf("cross-partition history: %+v, %v", history, err)
				}
			}
		})
	}
	for _, ctx := range []context.Context{bob, otherTenant, t.Context()} {
		if _, err := service.OpenGmemProbe(ctx, root, partitions[3].desktopID, nil); !errors.Is(err, workcontext.ErrNotFound) {
			t.Fatalf("foreign or missing desktop owner: %v", err)
		}
	}
	aliceProbe, err := service.OpenGmemProbe(alice, root, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer aliceProbe.Close()
	if _, err := aliceProbe.Recall(bob, "alicepersonal", nil); !errors.Is(err, workcontext.ErrNotFound) {
		t.Fatalf("foreign owner reused an opened probe: %v", err)
	}
}

type gmemProbeModel func(context.Context, extract.LLMRequest) (extract.LLMResponse, error)

func (fake gmemProbeModel) Complete(ctx context.Context, req extract.LLMRequest) (extract.LLMResponse, error) {
	return fake(ctx, req)
}

func TestGmemProbeVersionsProvenanceAndRecallCounts(t *testing.T) {
	ctx := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant", UserID: "alice"})
	service := newTestService(newTestConfig(t), &stubCaller{})
	calls := 0
	model := gmemProbeModel(func(_ context.Context, req extract.LLMRequest) (extract.LLMResponse, error) {
		calls++
		if len(req.JSONSchema) == 0 || req.User == "" {
			t.Errorf("extraction request did not use the host model contract: %+v", req)
		}
		return extract.LLMResponse{Text: `{"entities":[{"name":"织女服务","aliases":["Vega"],"confidence":0.99}]}`}, nil
	})
	probe, err := service.OpenGmemProbe(ctx, t.TempDir(), "", model)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(content string, at time.Time) gmem.WriteEntry {
		t.Helper()
		written, err := probe.Remember(ctx, memory.TypeWorkFact, content, at)
		if err != nil || len(written.Writes) != 1 {
			t.Fatalf("remember: %+v, %v", written, err)
		}
		return written.Writes[0]
	}
	const content = "银河网关 gatewayalpha 负责账单路由"
	first := write(content, at)
	replay := write(content, at)
	second := write(content, at.Add(time.Second))
	edited := write(content+"，每周更新", at.Add(time.Second))
	if first.Version != 1 || replay != first || second.ID != first.ID || second.Version != 2 || edited.ID == first.ID || calls != 0 {
		t.Fatalf("content IDs, timestamped versions, or structured model bypass changed: %+v %+v %+v %+v, LLM calls=%d",
			first, replay, second, edited, calls)
	}
	history, err := probe.service.History(ctx, first.ID)
	if err != nil || len(history.Entries) != 2 || history.Entries[0].TExpired == 0 {
		t.Fatalf("structured history and provenance: %+v, %v", history, err)
	}
	if err := probe.db.Store().TouchRecall(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	for _, noTouch := range []bool{true, false} {
		result, err := probe.service.Recall(ctx, gmem.RecallRequest{Query: "gatewayalpha", Scope: store.ScopeUser, NoTouching: noTouch})
		if err != nil || !slices.ContainsFunc(result.Items, func(item recall.RecallItem) bool { return item.Memory.ID == first.ID }) {
			t.Fatalf("lexical recall: %+v, %v", result, err)
		}
	}
	current, err := probe.service.Get(ctx, first.ID)
	if err != nil || current.RecallCount != 1 || current.Version != 2 || current.SourceEpisode != "" {
		t.Fatalf("recall changed state: %+v, %v", current, err)
	}
	raw, err := probe.Remember(ctx, "", "织女服务负责生成月度账单。织女服务的常用别名是 Vega。", at)
	if err != nil || raw.EpisodeID == "" || len(raw.Writes) == 0 || calls == 0 {
		t.Fatalf("raw ingestion with fake LLM: %+v, %v, calls=%d", raw, err, calls)
	}
	episode, err := probe.db.Store().GetEpisode(ctx, raw.EpisodeID)
	if err != nil || episode.Namespace != probe.namespace || episode.Role != "user" || episode.At != at.Unix() {
		t.Fatalf("episode provenance: %+v, %v", episode, err)
	}
	sameEpisode, err := probe.service.Remember(ctx, gmem.RememberRequest{
		Scope: store.ScopeUser, Content: episode.Content, At: episode.At, Role: episode.Role, Namespace: "unrelated-namespace",
	})
	if err != nil || sameEpisode.EpisodeID != raw.EpisodeID {
		t.Fatalf("pinned episode identity changed across namespaces: %+v, %v", sameEpisode, err)
	}
	for _, query := range []string{"织女服务", "Vega", "火星港口"} {
		result, err := probe.Recall(ctx, query, nil)
		if err != nil || (len(result.Items) == 0) != (query == "火星港口") {
			t.Fatalf("Chinese/alias/unknown recall %q: %+v, %v", query, result, err)
		}
	}
	extracted, err := probe.service.Get(ctx, raw.Writes[0].ID)
	if err != nil || extracted.SourceEpisode != raw.EpisodeID {
		t.Fatalf("extracted memory lost its episode: %+v, %v", extracted, err)
	}
	if _, err := probe.service.Forget(ctx, gmem.ForgetRequest{ID: first.ID, Confirmed: true, Reason: "fixture"}); err != nil {
		t.Fatal(err)
	}
	forgotten, err := probe.service.Get(ctx, first.ID)
	if err != nil || forgotten.TInvalid == 0 {
		t.Fatalf("forget did not preserve evidence with invalidation: %+v, %v", forgotten, err)
	}
	upstream, err := probe.service.Recall(ctx, gmem.RecallRequest{Query: "gatewayalpha", Scope: store.ScopeUser})
	if err != nil {
		t.Fatal(err)
	}
	upstreamIncludesRetired := slices.ContainsFunc(upstream.Items, func(item recall.RecallItem) bool { return item.Memory.ID == first.ID })
	if os.Getenv("GODEX_GMEM_EXPECT_FIXED") == "1" && upstreamIncludesRetired {
		t.Fatalf("upstream default recall returned an invalidated record: %+v", upstream)
	}
	t.Logf("upstream default recall includes invalidated record: %t", upstreamIncludesRetired)
	retired, err := probe.Recall(ctx, "gatewayalpha", nil)
	if err != nil || slices.ContainsFunc(retired.Items, func(item recall.RecallItem) bool { return item.Memory.ID == first.ID }) {
		t.Fatalf("invalidated memory still recalled: %+v, %v", retired, err)
	}
	asOf := at.Add(2 * time.Second).Unix()
	historical, err := probe.Recall(ctx, "gatewayalpha", &asOf)
	if err != nil || !slices.ContainsFunc(historical.Items, func(item recall.RecallItem) bool { return item.Memory.ID == first.ID }) {
		t.Fatalf("historical evidence unavailable: %+v, %v", historical, err)
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	health, err := probe.db.Health(ctx)
	if err != nil || health.SchemaVersion == 0 || !health.FTS5Available || !health.ForeignKeys || health.JournalMode != "wal" {
		t.Fatalf("SQLite health: %+v, %v", health, err)
	}
	t.Logf("embedded SQLite %s, gmem schema %d, journal %s, raw extraction model calls %d",
		version, health.SchemaVersion, health.JournalMode, calls)
}
