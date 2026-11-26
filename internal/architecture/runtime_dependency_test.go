package architecture_test

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOnlineBinaryExcludesOfflineMemoryMigration(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve architecture test path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	cmd := exec.Command("go", "list", "-deps", "./cmd/godex")
	cmd.Dir = root
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("list goDex dependencies: %v", err)
	}
	for _, dependency := range strings.Fields(string(output)) {
		if dependency == modulePath+"/internal/services/memorymigration" {
			t.Fatal("online GoDex binary depends on the offline memory migration package")
		}
	}
}
