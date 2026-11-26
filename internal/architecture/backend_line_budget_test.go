package architecture_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	backendSourceLineBudget   = 21980
	workcontextSourceBudget   = 11100
	migrationSourceLineBudget = 2550
)

var backendFileLineBudget = map[string]int{
	"internal/services/backend/session.go":                1275,
	"internal/services/backend/load.go":                   1180,
	"internal/services/backend/turn.go":                   1170,
	"internal/services/backend/work_context_attention.go": 1110,
	"internal/services/backend/helpers.go":                1075,
	"internal/services/backend/flow_session_runtime.go":   965,
	"internal/core/workcontext/store.go":                  900,
	"internal/core/workcontext/memory.go":                 840,
	"internal/core/workcontext/memory_entities.go":        800,
	"internal/core/workcontext/facts.go":                  715,
}

func TestBackendProductionLineBudget(t *testing.T) {
	repoRoot := architectureRepoRoot(t)
	var violations []string
	for _, item := range []struct {
		dir   string
		limit int
	}{
		{"internal/services/backend", backendSourceLineBudget},
		{"internal/core/workcontext", workcontextSourceBudget},
		{"internal/services/memorymigration", migrationSourceLineBudget},
	} {
		var total int
		files := 0
		err := filepath.WalkDir(filepath.Join(repoRoot, item.dir), func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines := sourceLineCount(content)
			total += lines
			files++
			rel, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			if limit, ok := backendFileLineBudget[filepath.ToSlash(rel)]; ok && lines > limit {
				violations = append(violations, fmt.Sprintf("%s: %d lines (limit %d)", filepath.ToSlash(rel), lines, limit))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", item.dir, err)
		}
		if files == 0 {
			violations = append(violations, item.dir+": production source not found")
			continue
		}
		if total > item.limit {
			violations = append(violations, fmt.Sprintf("%s: %d lines (budget %d)", item.dir, total, item.limit))
		}
	}
	for rel := range backendFileLineBudget {
		content, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			violations = append(violations, rel+": remove missing file exception")
			continue
		}
		if lines := sourceLineCount(content); lines <= 700 {
			violations = append(violations, fmt.Sprintf("%s: remove resolved file exception (%d lines)", rel, lines))
		}
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("production source line budget violations:\n%s", strings.Join(violations, "\n"))
	}
}
