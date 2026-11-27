package sessionstore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrateJSONToSQLiteIsCompleteAndIdempotent(t *testing.T) {
	ctx := context.Background()
	sourceDir := t.TempDir()
	source := NewJSONStore(sourceDir)
	for _, id := range []string{"web-a", "web-b"} {
		if err := source.Save(ctx, sampleSessionData(id)); err != nil {
			t.Fatal(err)
		}
	}
	targetPath := filepath.Join(t.TempDir(), "sessions.sqlite")

	first, err := MigrateJSONToSQLite(ctx, sourceDir, targetPath)
	if err != nil {
		t.Logf("report=%+v err=%v", first, err)
		t.Fatal(err)
	}
	if first.Total != 2 || first.Copied != 2 || first.Failed != 0 {
		t.Fatalf("first migration = %+v", first)
	}
	second, err := MigrateJSONToSQLite(ctx, sourceDir, targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if second.Total != 2 || second.Copied != 0 || second.Skipped != 2 || second.Failed != 0 {
		t.Fatalf("second migration = %+v", second)
	}
	target, err := NewSQLiteStore(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	loaded, ok, err := target.Load(ctx, "web-a")
	if err != nil || !ok {
		t.Fatalf("load migrated session ok=%v err=%v", ok, err)
	}
	assertSessionDataEqual(t, loaded, sampleSessionData("web-a"))
}
