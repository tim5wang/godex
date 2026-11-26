package memorymigration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tim5wang/gmem/recall"
	"github.com/tim5wang/gmem/sqlite"
	"github.com/tim5wang/gmem/store"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/scope"
	"github.com/tim5wang/godex/internal/core/workcontext"
)

func TestMigrationFrozenSnapshotAndResume(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	source := filepath.Join(base, "frozen")
	output := filepath.Join(base, "offline output")
	memRoot := filepath.Join(source, "memory")
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	input := Manifest{
		WorkspaceID: "fixture", FrozenAt: at, MemoryRoot: "memory",
		Partitions: []PartitionSpec{
			{Kind: "legacy"},
			{Kind: "personal", TenantID: "tenant-a", OwnerID: "alice"},
			{Kind: "personal", TenantID: "tenant-b", OwnerID: "alice", Excluded: true},
			{Kind: "session", TenantID: "tenant-a", OwnerID: "alice", ID: "web-chat"},
			{Kind: "desktop", TenantID: "tenant-a", OwnerID: "alice", ID: "desk", FactsFile: "desk.json"},
		},
	}
	if err := os.MkdirAll(memRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(memRoot, "MEMORY.md"), []byte("- [历史知识](old.md) - user - 旧格式\n"))
	legacyBody := []byte("# 历史知识\n\nType: user\n\n旧工作区秘密\n")
	writeFile(t, filepath.Join(memRoot, "old.md"), legacyBody)
	owner := memory.PersonalManager(memRoot, memory.Owner{TenantID: "tenant-a", UserID: "alice"})
	personal := memory.NewScopedManager(memRoot, owner.Scope())
	first := remember(t, personal, "来源一", "织女服务采用短期令牌", "source-a")
	second := remember(t, personal, "来源二", "织女服务采用短期令牌", "source-b")
	expired := at.Add(-time.Minute)
	_, err := personal.Remember(memory.SaveInput{
		Type: memory.TypeUser, Title: "过期", Summary: "过期", Content: "expiredonly", ExpiresAt: expired,
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanup := remember(t, personal, "清理", "deletedonly", "deleted")
	if _, err := personal.Forget(memory.ForgetInput{File: cleanup.File}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, personal.CandidatesPath(), []byte(`[{"content":"pendingonly"}]`))
	writeFile(t, personal.SuppressionsPath(), []byte(`[{"fingerprint":"cleanup-marker"}]`))
	sensitiveOwner := memory.PersonalManager(memRoot, memory.Owner{TenantID: "tenant-b", UserID: "alice"})
	sensitive := memory.NewScopedManager(memRoot, sensitiveOwner.Scope())
	remember(t, sensitive, "敏感", "sensitiveonly", "tenant-b")
	session := memory.NewScopedManager(memRoot, scope.Session("web-chat"))
	remember(t, session, "会话", "sessiononly", "turn-1")

	desktop := workcontext.Detail{Context: workcontext.Context{ID: "desk"}, Facts: []workcontext.Fact{
		{ContextID: "desk", ID: "confirmed", Version: 3, Status: "confirmed", Content: "desktoponly",
			Scope: `{"team":"runtime"}`, Source: "doc:design", SourceRevision: "r3",
			ValidUntil: at.Add(time.Hour).Format(time.RFC3339)},
		{ContextID: "desk", ID: "pending", Version: 1, Status: "candidate", Content: "pendingfactonly"},
		{ContextID: "desk", ID: "stale", Version: 2, Status: "confirmed", Content: "oldfactonly", ValidUntil: expired.Format(time.RFC3339)},
	}}
	writeJSON(t, filepath.Join(source, "desk.json"), desktop)
	if _, err := personal.Remember(memory.SaveInput{
		Type: memory.TypeWorkFact, Title: "来源已更新", Summary: "来源已更新", Content: "staleoriginonly",
		Origin: &memory.Origin{ContextID: "desk", FactID: "confirmed", FactVersion: 2, Applicability: desktop.Facts[0].Scope},
	}); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(source, "manifest.json")
	writeJSON(t, manifestPath, input)
	var dryRun bytes.Buffer
	if err := Run(ctx, []string{"-manifest", manifestPath}, &dryRun); err != nil {
		t.Fatal(err)
	}
	var report migrationReport
	if err := json.Unmarshal(dryRun.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	personalKey := PartitionKey(input.WorkspaceID, input.Partitions[1])
	for _, part := range report.Partitions {
		if len(part.Missing) != 0 || len(part.Conflicts) != 0 {
			t.Fatalf("unexpected inventory problems: %+v", part)
		}
		if part.Key == personalKey &&
			(part.States["current"] != 2 || part.States["expired"] != 1 || part.States["pending_candidate"] != 1 ||
				part.States["unverified_origin"] != 1 || part.Audit != 6 || part.Suppressions != 1) {
			t.Fatalf("personal inventory: %+v", part)
		}
	}
	if _, err := os.Stat(filepath.Join(memRoot, "index.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run initialized legacy index: %v", err)
	}
	if old, err := os.ReadFile(filepath.Join(memRoot, "old.md")); err != nil || !bytes.Equal(old, legacyBody) {
		t.Fatalf("legacy source changed: %q, %v", old, err)
	}
	args := []string{"-manifest", manifestPath, "-import-dir", output, "-expect-hash", report.MappingHash}
	destination := filepath.Join(output, report.MappingHash)
	if err := Run(ctx, []string{"-manifest", manifestPath, "-import-dir", output, "-expect-hash", "wrong"}, &bytes.Buffer{}); err == nil {
		t.Fatal("import accepted an unverified mapping")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hash mismatch created output: %v", err)
	}

	// Fail after the first partition is published, then resume that same Run.
	var targets []string
	for _, part := range report.Partitions {
		if !part.Excluded {
			targets = append(targets, filepath.Join(destination, part.Key+".sqlite"))
		}
	}
	if err := os.MkdirAll(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, targets[1], []byte("unrelated file"))
	if err := Run(ctx, args, &bytes.Buffer{}); err == nil {
		t.Fatal("import overwrote an unrelated file")
	}
	firstCommit := fileHash(t, targets[0])
	if err := os.Remove(targets[1]); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Run(cancelled, args, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled import: %v", err)
	}
	if _, err := os.Stat(targets[1]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled import published a partition: %v", err)
	}

	digests := make(map[string]string)
	for i := range 3 {
		var rerun bytes.Buffer
		if err := Run(ctx, args, &rerun); err != nil {
			t.Fatalf("import %d: %v", i, err)
		}
		if !bytes.Equal(rerun.Bytes(), dryRun.Bytes()) {
			t.Fatal("mapping report changed on rerun")
		}
		for _, target := range targets {
			current := fileHash(t, target)
			if i > 0 && digests[target] != current {
				t.Fatalf("rerun rewrote %s", target)
			}
			digests[target] = current
		}
	}
	if digests[targets[0]] != firstCommit {
		t.Fatal("resume rewrote first completed partition")
	}
	files, err := os.ReadDir(destination)
	if err != nil || len(files) != len(targets) {
		t.Fatalf("unexpected output, including excluded partition or temporary files: %v, %v", files, err)
	}

	personalDB := openPartition(t, destination, personalKey)
	recaller := recall.New(personalDB.Ports(), recall.Config{}, nil)
	frozenAt := at.Unix()
	result, err := recaller.Recall(ctx, recall.RecallRequest{
		Query: "织女", Scope: store.ScopeUser, AsOf: &frozenAt, Lanes: []recall.LaneName{recall.LaneLexical},
	})
	if err != nil || len(result.Items) != 2 {
		t.Fatalf("two origins with the same body: %+v, %v", result, err)
	}
	wantIDs := map[string]string{
		MemoryID(personalKey, first.ID): "source-a", MemoryID(personalKey, second.ID): "source-b",
	}
	for _, item := range result.Items {
		got := item.Memory
		episode, err := personalDB.Store().GetEpisode(ctx, got.SourceEpisode)
		wanted, ok := wantIDs[got.ID]
		if err != nil || !ok || got.Version != 1 || !strings.Contains(episode.Content, wanted) {
			t.Fatalf("imported provenance: %+v, %+v, %v", got, episode, err)
		}
		delete(wantIDs, got.ID)
	}
	if len(wantIDs) != 0 {
		t.Fatalf("missing IDs: %v", wantIDs)
	}
	assertNoRecall(t, recaller, store.ScopeUser, frozenAt, "expiredonly", "deletedonly", "pendingonly", "staleoriginonly", "desktoponly", "sessiononly", "sensitiveonly")

	desktopDB := openPartition(t, destination, PartitionKey(input.WorkspaceID, input.Partitions[4]))
	desktopRecall := recall.New(desktopDB.Ports(), recall.Config{}, nil)
	result, err = desktopRecall.Recall(ctx, recall.RecallRequest{Query: "desktoponly", Scope: store.ScopeProject, AsOf: &frozenAt})
	if err != nil || len(result.Items) != 1 {
		t.Fatalf("confirmed desktop fact: %+v, %v", result, err)
	}
	episode, err := desktopDB.Store().GetEpisode(ctx, result.Items[0].Memory.SourceEpisode)
	if err != nil || !strings.Contains(episode.Content, `"version":3`) {
		t.Fatalf("desktop source revision: %+v, %v", episode, err)
	}
	assertNoRecall(t, desktopRecall, store.ScopeProject, frozenAt, "oldfactonly", "pendingfactonly")
	assertNoRecall(t, desktopRecall, store.ScopeProject, at.Add(time.Hour).Unix(), "desktoponly")

	db, err := sql.Open("sqlite", filepath.Join(destination, personalKey+".sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var receipts, episodes int
	if err := db.QueryRow("SELECT count(CASE WHEN id = ? THEN 1 END), count(*) FROM episodes", receiptID).Scan(&receipts, &episodes); err != nil || receipts != 1 || episodes != 5 {
		t.Fatalf("import audit and evidence counts %d/%d: %v", receipts, episodes, err)
	}
	records, err := personal.List()
	if err != nil || len(records) != 4 {
		t.Fatalf("old read path changed: %v, %v", records, err)
	}
}

func TestMigrationMissingConflictsAndChangedHash(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	source := filepath.Join(base, "frozen")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(source, "manifest.json")
	input := Manifest{WorkspaceID: "fixture", FrozenAt: at, MemoryRoot: ".", Partitions: []PartitionSpec{{Kind: "legacy"}}}
	writeJSON(t, path, input)
	writeFile(t, filepath.Join(source, "MEMORY.md"), []byte("- [遗失](missing.md) - user - 不在快照\n- [界外](../outside.md) - user - 界外\n"))
	root, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	plan, err := BuildPlan(ctx, root, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	part := plan.Report.Partitions[0]
	if len(part.Missing) != 1 || len(part.Conflicts) != 1 {
		t.Fatalf("missing/conflict inventory: %+v", part)
	}
	output := filepath.Join(base, "offline")
	if err := Import(ctx, source, output, plan); err == nil {
		t.Fatal("import accepted unresolved mapping")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflicted import created output: %v", err)
	}

	writeFile(t, filepath.Join(source, "missing.md"), []byte("# 遗失\n\n已找回\n"))
	updated, err := BuildPlan(ctx, root, "manifest.json")
	if err != nil || updated.Report.MappingHash == plan.Report.MappingHash {
		t.Fatalf("changed snapshot reused mapping hash: %v", err)
	}
}

func writeJSON(t *testing.T, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, name, raw)
}

func writeFile(t *testing.T, name string, value []byte) {
	t.Helper()
	if err := os.WriteFile(name, value, 0o600); err != nil {
		t.Fatal(err)
	}
}

func remember(t *testing.T, manager *memory.Manager, title, body, source string) *memory.Entry {
	t.Helper()
	entry, err := manager.Remember(memory.SaveInput{Type: memory.TypeUser, Title: title, Summary: title, Content: body, Source: source})
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return hash(data)
}

func openPartition(t *testing.T, dir, key string) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(context.Background(), sqlite.Config{Path: filepath.Join(dir, key+".sqlite")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func assertNoRecall(t *testing.T, recaller *recall.Recaller, scope store.Scope, asOf int64, queries ...string) {
	t.Helper()
	for _, query := range queries {
		result, err := recaller.Recall(context.Background(), recall.RecallRequest{Query: query, Scope: scope, AsOf: &asOf})
		if err != nil || len(result.Items) != 0 {
			t.Fatalf("excluded query %q: %+v, %v", query, result, err)
		}
	}
}

func TestImportPartitionFailureDoesNotPublishPartialDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	part := migrationPartition{
		Report: partitionReport{Key: "fixture", Scope: store.ScopeUser},
		Records: []migrationRecord{
			{ID: "first", Kind: store.KindSemantic, State: "current", Body: "first", Source: json.RawMessage(`{}`)},
			{ID: "broken", State: "current", Body: "invalid kind", Source: json.RawMessage(`{}`)},
		},
	}
	report := migrationReport{MappingHash: "fixture", FrozenAt: at}
	if err := importPartition(ctx, dir, report, part); err == nil {
		t.Fatal("import accepted an invalid projected record")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("partial import files: %v, %v", files, err)
	}
	part.Records = part.Records[:1]
	if err := importPartition(ctx, dir, report, part); err != nil {
		t.Fatal(err)
	}
	db := openPartition(t, dir, part.Report.Key)
	got, err := db.Store().GetMemory(ctx, MemoryID(part.Report.Key, "first"))
	if err != nil || got.Version != 1 {
		t.Fatalf("retry did not produce exactly one version: %+v, %v", got, err)
	}
}
