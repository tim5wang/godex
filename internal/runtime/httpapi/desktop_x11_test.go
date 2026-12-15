package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/services/relay"
)

func TestDesktopVNCPreflightAndSetupPolicy(t *testing.T) {
	t.Setenv("GODEX_CONTROL_FORWARD_ALLOW", "")
	// Even an explicitly empty environment value overrides the YAML rule.
	if err := os.Unsetenv("GODEX_CONTROL_FORWARD_ALLOW"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(DesktopVNCPasswordEnv, "never-return-in-status")
	manager, err := config.NewManager(config.Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerDesktopVNCRoutes(mux, func(h http.Handler) http.Handler { return h }, manager)
	check := func(want bool) {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest("GET", relay.DesktopVNCStatusPath+"?target=127.0.0.1:0", nil))
		var status desktopVNCStatus
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if status.ForwardAllowed != want || strings.Contains(response.Body.String(), "never-return-in-status") ||
			status.Setup != "" || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected preflight: %+v", status)
		}
	}
	check(false)
	request := httptest.NewRequest("POST", relay.DesktopVNCStartPath, strings.NewReader(`{"install":true}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("setup must honor default deny: %d", response.Code)
	}
	_, err = manager.Update(t.Context(), config.UpdateRequest{Values: map[string]any{
		"control.forward_allow": []string{"127.0.0.1:*"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	check(true)
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest("POST", relay.DesktopVNCStartPath, nil))
	if response.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form request could initiate sharing: %d", response.Code)
	}
}

func TestDesktopVNCHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("DISPLAY", ":1")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "x11")
	path := filepath.Join(dir, "x11vnc")
	// Mirror the helper's ready signal, and fail closed if the secret
	// appears in argv or if the process would listen beyond loopback.
	script := `#!/bin/sh
read -r secret
[ "${#secret}" -eq 8 ] || exit 1
case " $* " in
  *"$secret"*) exit 1 ;;
  *" -localhost "*" -once -timeout 60 -passwdfile /dev/stdin "*) ;;
  *) exit 1 ;;
esac
echo PORT=5900
/bin/sleep 0.2
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" && desktopSetupMode() != "start" {
		t.Fatal("expected local X11 helper")
	}
	password, err := startX11VNC(t.Context())
	if err != nil || len(password) != 8 {
		t.Fatalf("helper not ready: %v", err)
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if desktopSetupMode() != "" {
		t.Fatal("must not share Xwayland as a desktop")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if password, err := startX11VNC(ctx); err == nil || password != "" {
		t.Fatal("canceled startup must not return a credential")
	}
}
