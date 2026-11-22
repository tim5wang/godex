package backend

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/core/toolfilter"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/platform/tooling"
)

const taskStepTenant = "biz-step"

var ErrStepTaskTemplate = errors.New("invalid Step task template")

// OpenBusinessStep preserves legacy locators and gives opted-in Steps a
// principal-bound namespace. Existing private sessions retain their identity
// when the key's template changes.
func (s *Service) OpenBusinessStep(ctx context.Context, locator SessionLocator, keyID, templateID string) (*OpenedSession, context.Context, error) {
	private := locator
	private.UserID = keyID
	private.SkipLatestSessionLookup = true
	if keyID != "" && s.useBusinessStepScope(private, templateID) {
		ctx = memory.WithOwner(ctx, memory.Owner{TenantID: taskStepTenant, UserID: keyID})
		locator = private
	}
	opened, err := s.OpenSession(ctx, locator)
	return opened, ctx, err
}

func (s *Service) useBusinessStepScope(locator SessionLocator, templateID string) bool {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if templateID != "" {
		if t, err := s.templateManager().Get(templateID); err == nil && len(t.StepTaskActions) != 0 {
			return true
		}
	}
	locator = s.withDefaultLocatorMetadata(locator)
	projectDir, err := normalizeSessionProjectDir(locator.Metadata[sessionProjectDirMetadataKey])
	if err != nil {
		return false
	}
	locator.Metadata = cloneStringMap(locator.Metadata)
	if projectDir != "" {
		locator.Metadata[sessionProjectDirMetadataKey] = projectDir
	}
	id := stableSessionID(locator)
	s.mu.Lock()
	_, loaded := s.sessions[id]
	s.mu.Unlock()
	return loaded || s.sessionPersisted(id)
}

func (s *sessionState) isTaskStepSession() bool {
	return s.memoryOwner.TenantID == taskStepTenant
}

// StepTaskOptions is supplied by the authenticated Step adapter. Narrow is
// set when the request includes a tool filter, including an empty filter.
type StepTaskOptions struct {
	TemplateID     string
	ProjectDir     string
	KeyMCP         []string
	KeySandbox     []string
	RequestMCP     []string
	RequestSandbox []string
	Narrow         bool
	Reply          bool
	Current        func() bool
}

type stepTaskPolicy struct {
	names      []string
	projectDir string
	current    func() bool
}

type stepTaskPolicyKey struct{}

// SubmitStepTask assembles the template, key overlay and request filter under
// the same session gate as execution. Each run carries a live key check.
func (s *Service) SubmitStepTask(ctx context.Context, sessionID string, envelope message.Envelope, opts StepTaskOptions) (*SubmitResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	session, err := s.requireSessionFor(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	owner, ok := memory.OwnerFromContext(ctx)
	if !ok || owner != session.memoryOwner || !session.isTaskStepSession() || opts.Current == nil || !opts.Current() {
		return nil, newSessionNotFoundError(sessionID)
	}
	release, ok := session.tryAcquire()
	if !ok {
		return nil, newSessionBusyError(sessionID)
	}
	policy, err := s.prepareStepTaskPolicy(session, opts)
	if err != nil {
		release()
		return nil, err
	}
	envelope.Source = message.SourceStep
	runCtx := context.WithValue(context.Background(), stepTaskPolicyKey{}, policy)
	return s.submitAsyncWithGate(runCtx, session, envelope, release, "")
}

func (s *Service) prepareStepTaskPolicy(session *sessionState, opts StepTaskOptions) (stepTaskPolicy, error) {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	if err := s.validateStepTaskWorkspaceLocked(session, opts.ProjectDir); err != nil {
		return stepTaskPolicy{}, err
	}
	template, _, err := s.templateManager().Resolve(opts.TemplateID)
	if err != nil {
		return stepTaskPolicy{}, fmt.Errorf("%w: %w", ErrStepTaskTemplate, err)
	}
	if len(template.StepTaskActions) == 0 || templates.NormalizeEngineID(template.Engine) != templates.EngineDefault {
		return stepTaskPolicy{}, fmt.Errorf("%w: template %q must enable Step task actions with the built-in kernel", ErrStepTaskTemplate, opts.TemplateID)
	}
	session.applyTemplate(template)
	session.agent.ApplyToolOverlay(opts.KeyMCP, opts.KeySandbox)
	if opts.Narrow {
		session.agent.ApplyStepListNarrow(opts.RequestMCP, opts.RequestSandbox)
	}
	return stepTaskPolicy{names: stepReadActions(session, template, opts), projectDir: opts.ProjectDir, current: opts.Current}, nil
}

func (s *Service) validateStepTaskWorkspaceLocked(session *sessionState, configured string) error {
	root, err := validateSessionProjectDir(configured)
	if err != nil {
		return err
	}
	if root == "" {
		return fmt.Errorf("%w: Step task actions require an explicit business key project_dir", ErrInvalidWorkspaceDir)
	}
	binding := session.agent.SandboxBinding()
	mode := binding.Execution.Mode
	if (mode != "" && mode != tooling.ExecutionModeLocal) || cleanProjectDir(binding.WorkspaceDir) != root {
		return fmt.Errorf("%w: Step task actions require the configured local project workspace", ErrInvalidWorkspaceDir)
	}
	physicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("%w: resolve Step project: %v", ErrInvalidWorkspaceDir, err)
	}
	for _, path := range s.stepTaskPrivatePaths() {
		if path == "" {
			continue
		}
		if stepPathsOverlap(root, path) {
			return fmt.Errorf("%w: Step project overlaps GoDex runtime storage", ErrInvalidWorkspaceDir)
		}
		physical, err := filepath.EvalSymlinks(path)
		if err == nil && stepPathsOverlap(physicalRoot, physical) {
			return fmt.Errorf("%w: Step project overlaps GoDex runtime storage", ErrInvalidWorkspaceDir)
		}
	}
	return nil
}

func (s *Service) stepTaskPrivatePaths() []string {
	cfg := s.cfg
	paths := []string{
		cfg.HomeDir, cfg.StateDir, cfg.SessionsDir, cfg.TranscriptsDir, cfg.MemoryDir,
		cfg.TeamDir, cfg.TasksDir, cfg.TodosDir, cfg.TempDir, cfg.ConfigFile, cfg.HomeConfigFile, cfg.MCPConfigPath,
		cfg.ProjectConfigFile,
	}
	if path := cfg.Storage.SQLitePath; path != "" {
		paths = append(paths, path, path+"-wal", path+"-shm")
	}
	return paths
}

func stepPathsOverlap(first, second string) bool {
	contains := func(root, path string) bool {
		rel, err := filepath.Rel(root, path)
		return err == nil && filepath.IsLocal(rel)
	}
	return contains(first, second) || contains(second, first)
}

func stepReadActions(session *sessionState, template templates.AgentTemplate, opts StepTaskOptions) []string {
	var previous []string
	if opts.Reply {
		if records := session.turnRecords(1); len(records) == 1 && records[0].Capabilities != nil && records[0].Capabilities.State != "revoked" {
			scope := records[0].Capabilities
			previous = slices.DeleteFunc(scope.Allowed, func(name string) bool {
				return slices.Contains(scope.RevokedActions, name)
			})
		}
	}
	keyLimits := []string{"*"}
	for _, rule := range opts.KeySandbox {
		if rule = strings.TrimSpace(rule); strings.HasPrefix(rule, "!") {
			keyLimits = append(keyLimits, rule)
		}
	}
	var names []string
	for _, raw := range template.StepTaskActions {
		name := strings.TrimSpace(raw)
		if templates.IsStepReadAction(name) && toolfilter.Allows(keyLimits, name) &&
			(!opts.Narrow || toolfilter.Allows(opts.RequestSandbox, name)) &&
			(!opts.Reply || slices.Contains(previous, name)) {
			names = append(names, name)
		}
	}
	return names
}
