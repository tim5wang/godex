package config

import (
	"strings"
	"testing"
	"time"
)

// Per the card decision, the grace window defaults to 60s with the notice on:
// an idle kill announces itself and gives the conversation 60s to take over.
// This stays inert for installs that never set idle_timeout, because the
// watchdog itself still defaults to off — asserted by the background package's
// TestLegacyDefaultsWarnNobodyAndKillImmediately.
func TestBackgroundIdleDefaultsAnnounceAndWait60s(t *testing.T) {
	file := defaultConfigFile()
	policy := file.Tools.BackgroundIdle

	if policy.GraceSeconds != 60 {
		t.Fatalf("default grace_seconds should be 60, got %d", policy.GraceSeconds)
	}
	if !policy.WarningEnabled {
		t.Fatal("default warning_enabled should be true so the owner can take over")
	}
	if policy.LegacyCanceledStatus {
		t.Fatal("default should report timed_out, not the legacy canceled status")
	}

	resolved := resolveConfigFile(file, "", "", "", "", "", "", "", "")
	if got := resolved.Tools.BackgroundIdle.Grace; got != 60*time.Second {
		t.Fatalf("resolved default grace should be 60s, got %s", got)
	}
}

// The section has to survive a stored -> yaml -> reload round trip, otherwise the
// grace window an operator configured disappears on restart.
func TestBackgroundIdleConfigRoundTrips(t *testing.T) {
	file := defaultConfigFile()
	updates := map[string]any{
		"tools.background_idle.grace_seconds":          90,
		"tools.background_idle.warning_enabled":        true,
		"tools.background_idle.legacy_canceled_status": true,
	}
	if err := applyStoredValues(&file, UpdateRequest{Values: updates}); err != nil {
		t.Fatalf("apply stored values: %v", err)
	}
	if got := file.Tools.BackgroundIdle.GraceSeconds; got != 90 {
		t.Fatalf("stored grace_seconds = %d, want 90", got)
	}

	rendered, err := renderConfigTemplate(file)
	if err != nil {
		t.Fatalf("render template: %v", err)
	}
	for _, want := range []string{"background_idle:", "grace_seconds: 90", "warning_enabled: true"} {
		if !strings.Contains(string(rendered), want) {
			t.Fatalf("rendered yaml missing %q:\n%s", want, string(rendered))
		}
	}

	resolved := resolveConfigFile(file, "", "", "", "", "", "", "", "")
	if got := resolved.Tools.BackgroundIdle.Grace; got != 90*time.Second {
		t.Fatalf("resolved grace = %s, want 90s", got)
	}
	if !resolved.Tools.BackgroundIdle.WarningEnabled {
		t.Fatal("resolved warning_enabled should be true")
	}
	if !resolved.Tools.BackgroundIdle.LegacyCanceledStatus {
		t.Fatal("resolved legacy_canceled_status should be true")
	}
}

// Environment overrides have to work too, since that is how a one-off run adjusts
// the window without editing yaml. Process env is layered in Manager.resolve, so
// this goes through the manager rather than resolveConfigFile.
func TestBackgroundIdleReadsEnvironmentOverrides(t *testing.T) {
	workspace := t.TempDir()
	useTestHome(t, workspace)
	t.Setenv("GODEX_BACKGROUND_IDLE_GRACE_SECONDS", "45")
	t.Setenv("GODEX_BACKGROUND_IDLE_WARNING_ENABLED", "true")

	manager := newTestManager(t, workspace)
	policy := manager.Current().Tools.BackgroundIdle
	if policy.Grace != 45*time.Second {
		t.Fatalf("grace from env = %s, want 45s", policy.Grace)
	}
	if !policy.WarningEnabled {
		t.Fatal("warning_enabled should come from the environment")
	}
}
