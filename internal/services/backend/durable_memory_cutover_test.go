package backend

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func TestDurableMemoryCutoverThroughSessionRef(t *testing.T) {
	for _, store := range []string{"json", "sqlite"} {
		t.Run(store, func(t *testing.T) {
			cfg := newTestConfig(t)
			cfg.Storage.SessionBackend = store
			cfg.Storage.SQLitePath = filepath.Join(cfg.StateDir, "sessions.sqlite")
			svc := newTestService(cfg, &stubCaller{})
			owner := memory.Owner{TenantID: "tenant-a", UserID: "alice"}
			ctx := memory.WithOwner(t.Context(), owner)
			opened, err := svc.OpenSession(ctx, SessionLocator{Channel: "web", Key: "m3-durable"})
			if err != nil || opened.Ref == nil {
				t.Fatalf("open session: %+v %v", opened, err)
			}
			ref := *opened.Ref
			session, err := svc.requireSessionFor(ctx, ref.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			svc.refreshWorkContextFeedback(session)
			writer := session.agent.MemoryWriter()
			input := memory.SaveInput{Title: "Quartz session note", Summary: "Quartz session note", Content: "Quartz is only for this session", Type: memory.TypeProject}
			bound := memory.BoundSessionManager(cfg.MemoryDir, owner, ref.OwnerNodeID, ref.SessionID)
			seed, err := memory.NewScopedManager(cfg.MemoryDir, bound.Scope()).Remember(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.persistSession(session, svc.now()); err != nil {
				t.Fatal(err)
			}
			sessionFlags := []string{"-session", ref.SessionID, "-owner-node", ref.OwnerNodeID}
			if store == "json" {
				sessionFlags = append(sessionFlags, "-sessions-dir", cfg.SessionsDir)
			} else {
				sessionFlags = append(sessionFlags, "-sessions-db", cfg.Storage.SQLitePath)
			}
			op := uuid.NewString()
			personalOp := uuid.NewString()
			migrate := func(action, tenant, operation string, flags ...string) error {
				t.Helper()
				args := []string{"durable", action, "-memory-dir", cfg.MemoryDir, "-tenant", tenant, "-owner", owner.UserID, "-operation", operation}
				return memorymigration.Run(ctx, append(args, flags...), io.Discard)
			}
			if err := migrate("cutover", "tenant-b", op, sessionFlags...); err == nil {
				t.Fatal("session cutover accepted a different tenant")
			}
			wrongNode := append([]string(nil), sessionFlags...)
			wrongNode[3] += "-wrong"
			if err := migrate("cutover", owner.TenantID, op, wrongNode...); err == nil {
				t.Fatal("session cutover accepted a different owner node")
			}
			if err := migrate("cutover", owner.TenantID, op, sessionFlags...); err != nil {
				t.Fatal(err)
			}
			if err := migrate("cutover", owner.TenantID, personalOp); err != nil {
				t.Fatal(err)
			}
			personal, err := svc.RememberMemory(ctx, memory.SaveInput{Title: "Personal map", Content: "Personal map instructions",
				Summary: "Personal map instructions", Type: memory.TypeUser})
			if err != nil {
				t.Fatal(err)
			}
			input.Content = "Quartz uses a newer isolated log"
			updated, err := writer.Remember(input)
			if err != nil || updated.ID != seed.ID || updated.File != seed.File {
				t.Fatalf("preexisting writer changed the record identity: %+v %v", updated, err)
			}
			reopened := newTestService(cfg, &stubCaller{})
			outsider := memory.WithOwner(t.Context(), memory.Owner{TenantID: "tenant-b", UserID: owner.UserID})
			if _, err := reopened.OpenSessionRef(outsider, ref); err == nil {
				t.Fatal("session reopen accepted a different owner")
			}
			if _, err := reopened.OpenSessionRef(ctx, ref); err != nil {
				t.Fatal(err)
			}
			session, err = reopened.requireSessionFor(ctx, ref.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			reopened.refreshWorkContextFeedback(session, "Quartz")
			writer = session.agent.MemoryWriter()
			rows, err := writer.Search(memory.SearchOptions{Query: "quartz"})
			if err != nil || len(rows) != 1 || rows[0].ID != seed.ID || !strings.Contains(rows[0].Content, input.Content) {
				t.Fatalf("session recall after restart = %+v %v", rows, err)
			}
			if _, err := writer.Get(personal.ID); err == nil {
				t.Fatal("session writer exposed the personal store")
			}
			if records, err := reopened.ListMemory(ctx, memory.SearchOptions{Status: memory.StatusAll}); err != nil ||
				len(records) != 1 || records[0].ID != personal.ID {
				t.Fatalf("personal store mixed with session data: %+v %v", records, err)
			}
			if err := migrate("rollback", owner.TenantID, op, sessionFlags...); err != nil {
				t.Fatal(err)
			}
			if err := migrate("rollback", owner.TenantID, personalOp); err != nil {
				t.Fatal(err)
			}
			if after, err := writer.Get(seed.ID); err != nil || after.Content != rows[0].Content || after.File != seed.File {
				t.Fatalf("session rollback lost the new body: %+v %v", after, err)
			}
		})
	}
}
