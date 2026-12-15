// godex-feature: desktop-vnc
// Node-local desktop status, credential release and optional X11 setup.
package httpapi

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/services/relay"
)

// desktopVNCProbeTimeout bounds the loopback probe. It talks to a local port, so
// a short timeout is enough and a slow one would only delay an answer that is
// already known to be bad.
const desktopVNCProbeTimeout = 1500 * time.Millisecond

// Environment variables holding the RFB credential.
//
// Environment rather than config on purpose: `godex.yaml` is plaintext on disk
// and is echoed by the config API, so a Screen Sharing password placed there
// would be both persisted and readable back out. The process environment is the
// narrowest place that still survives a restart under a service manager
// (`Environment=` / launchd EnvironmentVariables).
const (
	DesktopVNCPasswordEnv = "GODEX_DESKTOP_VNC_PASSWORD"
	DesktopVNCUsernameEnv = "GODEX_DESKTOP_VNC_USERNAME"
)

// desktopVNCStatus is the node's answer about its own RFB server.
type desktopVNCStatus struct {
	Target    string `json:"target"`
	Listening bool   `json:"listening"`
	// Configured reports whether a credential is available, never the credential.
	Configured bool `json:"configured"`
	// Hint is the operator-actionable next step when Listening is false, worded for
	// THIS node's OS (see relay.ScreenSharingHint).
	Hint string `json:"hint,omitempty"`
	// OS is this node's own GOOS ("darwin", "linux", "windows"). It is reported so
	// the panel can pick the matching instruction instead of assuming macOS: the
	// node is the only party that knows which machine the operator has to walk to.
	OS             string `json:"os,omitempty"`
	ForwardAllowed bool   `json:"forward_allowed"`
	Setup          string `json:"setup,omitempty"`
}

// registerDesktopVNCRoutes mounts the node-local desktop actions.
//
// All sit behind the SAME gate as the rest of /desktop (centerLocal: the
// platform operator or a node acting on its behalf). They are deliberately NOT
// on the center's public surface: the center reaches them through
// /control/nodes/{id}/proxy/desktop/vnc/..., which is where NodeAccess applies.
func registerDesktopVNCRoutes(mux *http.ServeMux, protected func(http.Handler) http.Handler, manager *config.Manager) {
	allowed := func(target string) bool {
		return manager != nil && relay.AllowForward(manager.Current().Control.ForwardAllow, target)
	}
	mux.Handle("POST "+relay.DesktopVNCStartPath, protected(startDesktopVNC(func() bool {
		return allowed(relay.DesktopVNCDefaultTarget)
	})))
	mux.Handle("GET /desktop/vnc/status", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := desktopVNCTarget(r)
		status := probeDesktopVNC(target)
		status.ForwardAllowed = allowed(status.Target)
		if !status.Listening && target == relay.DesktopVNCDefaultTarget {
			status.Setup = desktopSetupMode()
			if status.Setup != "" {
				status.Hint = ""
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, status)
	})))
	// POST, not GET: a credential release is a state-changing, auditable action,
	// and a GET would let it be triggered by an <img> tag or cached by a proxy.
	mux.Handle("POST /desktop/vnc/credentials", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := desktopVNCTarget(r)
		status := probeDesktopVNC(target)
		username := strings.TrimSpace(os.Getenv(DesktopVNCUsernameEnv))
		password := os.Getenv(DesktopVNCPasswordEnv)
		// Never cached: the response carries a secret.
		w.Header().Set("Cache-Control", "no-store")
		if password == "" {
			// Not an error: the node is simply not set up for viewer auth yet. The
			// UI turns this into "set %s on the node" instead of a password box.
			writeJSON(w, http.StatusOK, map[string]any{
				"configured": false,
				"target":     target,
				"listening":  status.Listening,
				"hint": fmt.Sprintf("set %s on the target node (environment variable, never stored on disk)",
					DesktopVNCPasswordEnv),
			})
			return
		}
		// The credential is returned only here, only to an already-authorised
		// caller, and it is never logged on this path.
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": true,
			"target":     target,
			"listening":  status.Listening,
			"username":   username,
			"password":   password,
		})
	})))
}

// desktopVNCTarget resolves the RFB endpoint, allowing an override so a
// non-default port (or an SSH-tunnelled one) can be probed.
func desktopVNCTarget(r *http.Request) string {
	if raw := strings.TrimSpace(r.URL.Query().Get("target")); raw != "" {
		return raw
	}
	return relay.DesktopVNCDefaultTarget
}

// probeDesktopVNC reports whether a TCP listener accepts connections at target.
//
// A dial is the honest probe: a VNC server is an ordinary TCP server, so "the port
// accepts a connection" is exactly "the server is running". Nothing is read from or
// written to the connection. The hint it returns is built from THIS machine's OS
// (runtime.GOOS): the probe runs on the node, so that is the machine whose VNC server
// the operator has to start.
func probeDesktopVNC(target string) desktopVNCStatus {
	address, err := normalizeProbeTarget(target)
	status := desktopVNCStatus{Target: address, OS: runtime.GOOS}
	if err != nil {
		status.Hint = err.Error()
		return status
	}
	conn, err := net.DialTimeout("tcp", address, desktopVNCProbeTimeout)
	if err != nil {
		status.Hint = relay.ScreenSharingHint(runtime.GOOS)
		status.Configured = strings.TrimSpace(os.Getenv(DesktopVNCPasswordEnv)) != ""
		return status
	}
	_ = conn.Close()
	status.Listening = true
	status.Configured = strings.TrimSpace(os.Getenv(DesktopVNCPasswordEnv)) != ""
	return status
}

// normalizeProbeTarget accepts host:port and (for a loopback shorthand) a bare
// port, always returning host:port.
func normalizeProbeTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("missing target")
	}
	if _, _, err := net.SplitHostPort(target); err == nil {
		return target, nil
	}
	if !strings.Contains(target, ":") {
		return net.JoinHostPort("127.0.0.1", target), nil
	}
	return "", fmt.Errorf("invalid target %q: want host:port", target)
}
