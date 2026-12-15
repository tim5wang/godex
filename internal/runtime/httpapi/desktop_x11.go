// godex-feature: desktop-vnc
package httpapi

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/services/relay"
)

// Only offer the current process's local X11 desktop. Xwayland cannot capture
// the compositor, and a service without DISPLAY must not guess another login.
func desktopSetupMode() string {
	if runtime.GOOS != "linux" || !strings.HasPrefix(os.Getenv("DISPLAY"), ":") ||
		os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return ""
	}
	if _, err := exec.LookPath("x11vnc"); err == nil {
		return "start"
	}
	if desktopInstaller() != nil {
		return "install"
	}
	return ""
}

// No command, package, display or port is accepted from the web client.
// An unprivileged desktop user approves the package transaction via PolicyKit.
func desktopInstaller() []string {
	for _, argv := range [][]string{
		{"/usr/bin/apt-get", "install", "-y", "--no-install-recommends", "x11vnc"},
		{"/usr/bin/dnf", "install", "-y", "x11vnc"},
	} {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		if os.Geteuid() == 0 {
			return argv
		}
		if _, err := exec.LookPath("/usr/bin/pkexec"); err == nil {
			return append([]string{"/usr/bin/pkexec"}, argv...)
		}
	}
	return nil
}

func startDesktopVNC(allowed func() bool) http.Handler {
	var starting sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !allowed() {
			writeError(w, http.StatusForbidden, relay.ErrDesktopForwardNotAllowed)
			return
		}
		// A cross-origin form must not be able to start sharing a desktop.
		if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, fmt.Errorf("expected JSON"))
			return
		}
		var req struct {
			Install bool `json:"install"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if !starting.TryLock() {
			writeError(w, http.StatusConflict, fmt.Errorf("desktop setup already in progress"))
			return
		}
		defer starting.Unlock()
		mode := desktopSetupMode()
		if mode == "" || probeDesktopVNC(relay.DesktopVNCDefaultTarget).Listening {
			writeError(w, http.StatusConflict, fmt.Errorf("X11 setup unavailable or VNC already running; retry the connection"))
			return
		}
		if mode == "install" {
			argv := desktopInstaller()
			if !req.Install || len(argv) == 0 {
				writeError(w, http.StatusConflict, fmt.Errorf("x11vnc installation requires confirmation"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
			defer cancel()
			if err := exec.CommandContext(ctx, argv[0], argv[1:]...).Run(); err != nil {
				writeError(w, http.StatusConflict, fmt.Errorf("x11vnc installation failed; check desktop authorization and package repositories: %w", err))
				return
			}
		}
		if !allowed() {
			writeError(w, http.StatusForbidden, relay.ErrDesktopForwardNotAllowed)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		password, err := startX11VNC(r.Context())
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": true, "target": relay.DesktopVNCDefaultTarget, "password": password,
		})
	})
}

func startX11VNC(ctx context.Context) (string, error) {
	// Classic VNC uses only eight characters. Pass them through a pipe,
	// never through argv, logs, environment variables or a config file.
	password := rand.Text()[:8]
	cmd := exec.Command("x11vnc", "-norc", "-localhost", "-no6", "-rfbport", "5900",
		"-safer", "-nosel", "-once", "-timeout", "60", "-passwdfile", "/dev/stdin")
	cmd.Stdin = strings.NewReader(password + "\n")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// A TCP readiness probe could consume the only connection. x11vnc
	// announces its bound port on stdout after opening the display.
	ready := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			if scanner.Text() == "PORT=5900" {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
		}
		_ = cmd.Wait()
	}()
	select {
	case <-ready:
		return password, nil
	case <-done:
		return "", fmt.Errorf("x11vnc exited; check DISPLAY, XAUTHORITY and port 5900")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		return "", ctx.Err()
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("x11vnc did not become ready on localhost:5900")
	}
}
