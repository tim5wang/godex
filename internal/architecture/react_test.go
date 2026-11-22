package architecture_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestExternalReactModule(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve React package test fixture")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	dir := t.TempDir()
	for _, name := range []string{"main.go", "main_test.go"} {
		data, err := os.ReadFile(filepath.Join(root, "examples", "react-minimal", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	module, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	const external = "example.com/react-smoke"
	version := ""
	for _, line := range strings.Split(string(module), "\n") {
		if strings.HasPrefix(line, "go ") {
			version = line
			break
		}
	}
	if version == "" {
		t.Fatal("Go version is missing from the host module")
	}
	manifest := "module " + external + "\n\n" + version + "\n\nrequire " + modulePath + " v0.0.0\nreplace " +
		modulePath + " => " + strconv.Quote(filepath.ToSlash(root)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(program string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0",
			"GOFLAGS=", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return out
	}
	run("go", "test", "-mod=mod", "-count=1", ".")
	dependencies := json.NewDecoder(bytes.NewReader(run("go", "list", "-mod=readonly", "-deps", "-json", ".")))
	for dependencies.More() {
		var pkg struct {
			ImportPath string
			Standard   bool
		}
		if err := dependencies.Decode(&pkg); err != nil {
			t.Fatal(err)
		}
		switch pkg.ImportPath {
		case external, modulePath + "/react", modulePath + "/internal/contracts/protocol",
			modulePath + "/internal/core/modelcontext", modulePath + "/internal/core/turnloop":
		default:
			if !pkg.Standard {
				t.Errorf("public React example depends on %s", pkg.ImportPath)
			}
		}
	}
	binary := filepath.Join(dir, "react-smoke")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	run("go", "build", "-mod=readonly", "-trimpath", "-ldflags", "-s -w", "-o", binary, ".")
	if out := strings.TrimSpace(string(run(binary))); out != "6" {
		t.Fatalf("external React example produced %q", out)
	}
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stripped React example %s/%s: %d bytes", runtime.GOOS, runtime.GOARCH, info.Size())
}
