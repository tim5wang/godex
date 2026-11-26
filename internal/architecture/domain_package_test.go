package architecture_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These packages are the reusable service layer behind backend adapters. They
// must not import the product backend, and their adapters must remain thin.
func TestReusableServicePackagesHaveThinAdapters(t *testing.T) {
	root := architectureRepoRoot(t)
	refactoredBackendBudget := map[string]int{
		"internal/services/backend/project_ledger_adapter.go":         90,
		"internal/services/backend/work_context_attention_adapter.go": 110,
		"internal/services/backend/longtask_views.go":                 80,
	}
	for rel, limit := range refactoredBackendBudget {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read adapter %s: %v", rel, err)
		}
		if lines := sourceLineCount(content); lines > limit {
			t.Errorf("%s has %d lines, adapter budget %d", rel, lines, limit)
		}
	}

	packages := []string{
		"internal/services/contextinspection",
		"internal/services/longtaskprojection",
		"internal/services/packagequality",
		"internal/services/projectledger",
		"internal/services/securityaudit",
		"internal/services/taskboardexecution",
		"internal/services/taskboardtelemetry",
		"internal/services/timelineprojection",
		"internal/services/workattention",
		"internal/services/workemployee",
	}
	for _, rel := range packages {
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(rel)), func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != ".go" {
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(content), `"github.com/tim5wang/godex/internal/services/backend"`) {
				t.Errorf("%s imports the product backend; keep domain packages independent", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("inspect reusable package %s: %v", rel, err)
		}
	}
}
