// Package securityaudit owns the append-only security audit and risk projection.
package securityaudit

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/domain/security"
	"github.com/tim5wang/godex/internal/tools"
)

const FileName = "security/audit.jsonl"
const ArchitectureCategory = "architecture_operation"

type Store struct {
	Path string
	Now  func() time.Time
}

func New(stateDir string, now func() time.Time) Store {
	if now == nil {
		now = time.Now
	}
	return Store{Path: filepath.Join(stateDir, FileName), Now: now}
}

func (s Store) Read(ctx context.Context, limit int) ([]security.SecurityEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	file, err := os.Open(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()
	var result []security.SecurityEvent
	owner, scoped := memory.OwnerFromContext(ctx)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event security.SecurityEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if scoped && event.Category == ArchitectureCategory &&
			(event.Metadata["tenant_id"] != owner.TenantID || event.Metadata["owner_id"] != owner.UserID) {
			continue
		}
		result = append(result, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(result) > limit {
		result = result[len(result)-limit:]
	}
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result, nil
}

func (s Store) Append(event security.SecurityEvent) {
	if strings.TrimSpace(event.ID) == "" {
		event.ID = randomSuffix(8)
	}
	if event.At.IsZero() {
		event.At = s.Now()
	}
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.Path), 0755); err != nil {
		return
	}
	file, err := os.OpenFile(s.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	_ = writeErr
	_ = closeErr
}

func Summary(cfg *config.Config, recent []security.SecurityEvent, now time.Time) (security.CIKSummary, error) {
	if cfg == nil {
		return security.CIKSummary{}, errors.New("missing config")
	}
	policy := security.SecurityPolicy{
		InteractiveApprovalEnabled: cfg.Tools.Permissions.InteractiveApprovalEnabled,
		InteractiveApprovalMode:    cfg.Tools.Permissions.InteractiveApprovalMode,
		ApprovalSources:            append([]string{}, cfg.Tools.Permissions.InteractiveApprovalSources...),
		ApprovalTools:              append([]string{}, cfg.Tools.Permissions.InteractiveApprovalTools...),
		PendingTTLSeconds:          cfg.Tools.Permissions.PendingTTLSeconds,
		TrustedPathPrefixes:        append([]string{}, cfg.Tools.Permissions.TrustedPathPrefixes...),
		TrustedCommandPrefixes:     append([]string{}, cfg.Tools.Permissions.TrustedCommandPrefixes...),
		BlockAutomationMutations:   cfg.Tools.Permissions.BlockAutomationMutations,
		MemoryIdentityReview:       true,
		PackageInstallReview:       true,
		SubagentWorkspaceIsolation: true,
	}
	capability := appendEnabled(nil, cfg.Tools.WebSearch.Enabled, "web_search")
	capability = appendEnabled(capability, cfg.Tools.WebFetch.Enabled, "web_fetch")
	capability = appendEnabled(capability, cfg.Tools.Browser.Enabled, "browser")
	capability = appendEnabled(capability, cfg.Cron.Enabled, "cron")
	capability = appendEnabled(capability, cfg.Heartbeat.Enabled, "heartbeat")
	identity := []string{"team.lead_name=" + cfg.LeadName}
	identity = appendEnabled(identity, cfg.Feishu.Enabled, "feishu channel")
	identity = appendEnabled(identity, cfg.Weixin.Enabled, "weixin channel")
	knowledge := []string{"memory", "skills", "history_search"}
	knowledge = appendEnabled(knowledge, cfg.Tools.History.Enabled, "session archives")
	return security.CIKSummary{
		GeneratedAt: now,
		Policy:      policy,
		Capability:  Risk("capability", capability, cfg.Tools.Permissions.InteractiveApprovalEnabled),
		Identity:    Risk("identity", identity, cfg.Tools.Permissions.InteractiveApprovalEnabled),
		Knowledge:   Risk("knowledge", knowledge, cfg.Tools.History.Enabled),
		Recent:      recent,
	}, nil
}

func Risk(axis string, items []string, guarded bool) security.RiskSummary {
	score := len(items)
	level := "low"
	if score >= 6 {
		level = "high"
	} else if score >= 3 {
		level = "medium"
	}
	var advice []string
	if !guarded {
		advice = []string{"enable review gates for untrusted sources"}
	}
	return security.RiskSummary{Axis: axis, Level: level, Score: score, Items: append([]string{}, items...), Advice: advice}
}

// PermissionEvent builds an audit event without exposing tool internals to
// callers.
func PermissionEvent(action, severity, sessionID string, resolution tools.PermissionResolution) security.SecurityEvent {
	request := resolution.Request
	metadata := map[string]string{
		"request_id": strings.TrimSpace(resolution.RequestID),
		"scope":      strings.TrimSpace(string(resolution.Scope)),
		"decision":   strings.TrimSpace(string(resolution.Decision)),
		"tool":       strings.TrimSpace(request.ToolName),
		"action":     strings.TrimSpace(request.Action),
		"source":     strings.TrimSpace(request.Source),
		"risk":       tools.PermissionRiskSummary(request),
	}
	if command := strings.TrimSpace(request.Command); command != "" {
		metadata["command"] = command
	}
	if len(request.Paths) > 0 {
		metadata["paths"] = strings.Join(request.Paths, ",")
	}
	summary := strings.TrimSpace(tools.PermissionIntentSummary(tools.PendingPermission{Request: request}))
	if summary == "" {
		summary = action + " " + strings.TrimSpace(resolution.RequestID)
	}
	return security.SecurityEvent{
		At:        resolution.ResolvedAt,
		Category:  "capability",
		Action:    action,
		Severity:  severity,
		SessionID: strings.TrimSpace(sessionID),
		Source:    strings.TrimSpace(request.Source),
		Summary:   summary,
		Metadata:  metadata,
	}
}

func appendEnabled(items []string, enabled bool, value string) []string {
	if enabled {
		return append(items, value)
	}
	return items
}

func randomSuffix(length int) string {
	if length <= 0 {
		length = 4
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	random := make([]byte, length)
	if _, err := rand.Read(random); err != nil {
		return ""
	}
	for i := range random {
		random[i] = alphabet[int(random[i])%len(alphabet)]
	}
	return string(random)
}
