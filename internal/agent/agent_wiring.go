package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/background"
	"github.com/tim5wang/godex/internal/core/compress"
	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/instructions"
	"github.com/tim5wang/godex/internal/core/llm"
	"github.com/tim5wang/godex/internal/core/mcp"
	"github.com/tim5wang/godex/internal/core/media"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/core/notes"
	pkgregistry "github.com/tim5wang/godex/internal/core/packages"
	"github.com/tim5wang/godex/internal/core/skill"
	"github.com/tim5wang/godex/internal/core/teammate"
	"github.com/tim5wang/godex/internal/core/templates"
	"github.com/tim5wang/godex/internal/domain/message"
	"github.com/tim5wang/godex/internal/domain/task"
	"github.com/tim5wang/godex/internal/platform/localstore"
	"github.com/tim5wang/godex/internal/pluginrt"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/services/historysearch"
	"github.com/tim5wang/godex/internal/tools"
	"github.com/tim5wang/godex/internal/tools/teamtools"
)

// backgroundManagerFromConfig builds the shared background task manager and
// applies the configured idle policy to it.
//
// The policy is installed on the manager rather than at each call site so the
// grace window and the pending-termination notice apply to every task the tool
// starts, while the idle window itself stays per-task: only an explicit
// idle_timeout arms the watchdog, so an unconfigured install keeps killing
// nothing it did not kill before.
func backgroundManagerFromConfig(cfg *config.Config) *background.Manager {
	mgr := background.NewManagerWithStore(filepath.Join(cfg.StateDir, "background"))
	if cfg == nil {
		return mgr
	}
	policy := cfg.Tools.BackgroundIdle
	grace := policy.Grace
	if grace < 0 {
		grace = 0
	}
	mgr.SetIdlePolicy(background.IdlePolicy{
		Grace:                grace,
		WarningEnabled:       policy.WarningEnabled && grace > 0,
		LegacyCanceledStatus: policy.LegacyCanceledStatus,
	})
	return mgr
}

func buildDependencies(cfg *config.Config) dependencies {
	taskMgr := localstore.NewTaskManager(cfg.TasksDir)
	msgBus := loadMessageBus(cfg.TeamDir)
	client := callerForConfigProfile(cfg, cfg.DefaultModelProfile())
	skillLoader := newSkillLoader(cfg, client)
	memoryMgr := memory.NewManager(cfg.MemoryDir)
	memoryExt, memoryStrategy := buildMemoryStack(cfg, client, memoryMgr)
	compressor := compress.NewCompressor(cfg.TranscriptsDir)
	compressor.SetKeepRecent(cfg.Compaction.KeepRecentMessages)
	// DSH-style verbatim retention tail budget (contextWindow × retainRatio);
	// keep_recent_messages remains the fallback when retain tokens are unset.
	compressor.SetRetainTokens(compactionRetainTokensFromConfig(cfg))
	ruleSummarizer := compress.NewRuleBasedSessionSummarizer(compressor)
	sessionSummarizer := compress.SessionSummarizer(ruleSummarizer)
	if strings.TrimSpace(cfg.APIKey) != "" {
		llmSummarizer := compress.NewLLMSessionSummarizer(client, cfg.Model, min(cfg.MaxTokens, 2048), compressor, ruleSummarizer)
		applyCompactionPruneConfig(llmSummarizer, cfg)
		sessionSummarizer = llmSummarizer
	}
	webFetch := tools.NewWebFetchService(cfg.Tools.WebFetch, cfg.TempDir)
	webSearch := tools.NewWebSearchService(cfg.Tools.WebSearch)
	browser := tools.NewBrowserService(cfg.Tools.Browser, cfg.TempDir, cfg.Storage)
	browser.SetStateDir(cfg.StateDir)
	webSearch.SetPreviewFetcher(webFetch)
	webSearch.SetBrowserSearcher(tools.NewBrowserSearchProvider(browser, cfg.Tools.WebSearch.Browser))

	// DeepSeek Search/Fetch integration: reuse the account API key already
	// resolved for the DeepSeek LLM provider, so no extra credential is needed.
	// Search is opt-in through provider_order; the Fetch fallback follows the
	// same opt-in because it is billed per request.
	if ds := deepseekToolsClientForConfig(cfg); ds != nil {
		webSearch.SetDeepSeekTools(ds)
		if providerOrderIncludes(cfg.Tools.WebSearch.ProviderOrder, "deepseek") {
			webFetch.SetDeepSeekTools(ds)
		}
	}

	// Lightpanda integration: initialize binary and inject into search/fetch.
	if cfg.Tools.Lightpanda.Enabled {
		lpBin := tools.NewLightpandaBinary()
		if _, err := lpBin.EnsureBinary(context.Background(), cfg.Tools.Lightpanda.BinaryPath, cfg.TempDir, cfg.Tools.Lightpanda.AutoDownload); err == nil {
			lpSearcher := tools.NewLightpandaSearchProvider(
				lpBin,
				cfg.Tools.Lightpanda.SearchEngine,
				cfg.Tools.Lightpanda.SearchTemplate,
				cfg.Tools.Lightpanda.WaitNetworkMS,
				cfg.Tools.Lightpanda.ObeyRobots,
				cfg.Tools.Lightpanda.LogLevel,
			)
			webSearch.SetLightpandaSearcher(lpSearcher)
			webFetch.SetLightpandaFetcher(lpBin)
		}
	}

	return dependencies{
		taskMgr:        taskMgr,
		msgBus:         msgBus,
		client:         client,
		skillLoader:    skillLoader,
		instrLoader:    instructions.NewLoader(),
		memoryMgr:      memoryMgr,
		memoryExt:      memoryExt,
		memoryStrategy: memoryStrategy,
		notesMgr:       notes.NewManager(notesDirForConfig(cfg)),
		mcpMgr:         mcp.NewManager(cfg.MCPConfigPath, cfg.WorkspaceDir, cfg.TempDir),
		// pluginMgr must exist on the shared dependency set so process-level
		// surfaces (PluginManager getters, plugin route mounting in httpapi,
		// taskboard activation in main) see the same kernel; per-session
		// agents reuse this instance via newAgentWithDependencies.
		pluginMgr:     pluginrt.NewManager(pkgregistry.IsPlatformCapability),
		compressor:    compressor,
		summarizer:    sessionSummarizer,
		bgMgr:         backgroundManagerFromConfig(cfg),
		webSearch:     webSearch,
		webFetch:      webFetch,
		browser:       browser,
		permissions:   tools.NewPermissionManagerForPolicy(permissionPolicyFromConfig(cfg)),
		history:       historysearch.NewService(cfg),
		media:         media.NewProcessor(cfg.Media, cfg.WorkspaceDir, cfg.SessionsDir, cfg.TempDir),
		teamMgr:       newTeamManager(cfg, taskMgr, msgBus, client),
		subagentJobs:  newSubagentJobStoreWithLease(subagentJobsDir(cfg), cfg.StateDir),
		workflows:     newWorkflowStore(filepath.Join(cfg.StateDir, "workflows")),
		flows:         newFlowStore(filepath.Join(cfg.StateDir, "flows")),
		humanTasks:    newHumanTaskStore(filepath.Join(cfg.StateDir, "human-tasks")),
		templateMgr:   templates.NewManager(cfg.StateDir, cfg.SkillsDir),
		todoMgr:       localstore.NewTodoManager(cfg.TodosDir),
		sandbox:       sandboxFromConfig(cfg),
		taskboard:     openTaskboardLedger(cfg),
		taskboardExec: nil,
	}
}

// openTaskboardLedger opens the host-authoritative taskboard ledger (seeded
// with the built-in default project). It returns nil when the ledger is
// unavailable so per-session tool registration degrades gracefully; the
// process still activates the taskboard plugin (HTTP surface) from main with
// its own handle.
func openTaskboardLedger(cfg *config.Config) *taskboard.Ledger {
	if cfg == nil {
		return nil
	}
	ledger, err := taskboard.OpenLedger(filepath.Join(cfg.StateDir, "taskboard", "ledger.json"), cfg.WorkspaceDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: taskboard ledger unavailable: %v\n", err)
		return nil
	}
	return ledger
}

func apiRequestTimeout(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.APITimeoutSeconds <= 0 {
		return 600 * time.Second
	}
	return time.Duration(cfg.APITimeoutSeconds) * time.Second
}

// buildMemoryStack wires the extractor + strategy on top of a memory manager.
// It is shared by the default workspace-wide wiring and the per-session scoped
// wiring (roadmap 6.2) so both paths get identical extraction/consolidation.
func buildMemoryStack(cfg *config.Config, client conversation.Caller, memoryMgr *memory.Manager) (*memory.Extractor, memory.Strategy) {
	memoryExt := memory.NewExtractor(memoryMgr)
	memoryStrategy := memory.NewStrategy(memory.StrategyOptions{
		Kind:    memory.ParseStrategyKind(cfg.Memory.Strategy),
		Extract: memoryExt,
		Consolidator: memory.NewConsolidator(memory.ConsolidatorOptions{
			Manager: memoryMgr,
			OneShot: memoryConsolidationOneShot(client, cfg),
			AfterN:  cfg.Memory.ConsolidateAfter,
		}),
	})
	return memoryExt, memoryStrategy
}

// memoryConsolidationOneShot adapts the wired conversation caller into the
// one-shot LLM callback required by the consolidation strategy. It returns nil
// when the caller or model is unavailable so consolidation degrades gracefully.
func memoryConsolidationOneShot(client conversation.Caller, cfg *config.Config) func(ctx context.Context, prompt, input string) (string, error) {
	if client == nil || cfg == nil || strings.TrimSpace(cfg.Model) == "" {
		return nil
	}
	return func(ctx context.Context, prompt, input string) (string, error) {
		messages := []protocol.Message{
			protocol.NewTextMessage(protocol.RoleUser, prompt+"\n\n"+input),
		}
		req := conversation.NewRequest(cfg.Model, min(cfg.MaxTokens, 2048), "", "", messages, nil)
		resp, err := client.Call(ctx, req)
		if err != nil {
			return "", err
		}
		return protocol.BlocksText(resp.Content), nil
	}
}

// deepseekToolsClientForConfig builds the DeepSeek Search/Fetch client from the
// DeepSeek LLM provider credential. Returns nil when no key is configured, which
// keeps the "deepseek" search provider and the Fetch fallback inert.
func deepseekToolsClientForConfig(cfg *config.Config) *tools.DeepSeekToolsClient {
	if cfg == nil {
		return nil
	}
	provider, ok := cfg.LLMProviders["deepseek"]
	if !ok {
		return nil
	}
	key := strings.TrimSpace(provider.APIKey)
	if key == "" {
		return nil
	}
	return tools.NewDeepSeekToolsClient(key)
}

func providerOrderIncludes(order []string, name string) bool {
	for _, item := range order {
		if strings.EqualFold(strings.TrimSpace(item), name) {
			return true
		}
	}
	return false
}

func callerForConfigProfile(cfg *config.Config, primary config.ModelProfileConfig) conversation.Caller {
	if cfg == nil {
		return conversation.NewCallerForProfile(primary)
	}
	profiles := cfg.StrategyModelProfiles(primary.ID)
	strategy := llm.NormalizeStrategy(cfg.LLMStrategy).Type
	if len(profiles) <= 1 {
		profiles = []config.ModelProfileConfig{primary}
		if cfg.AutoFallbackEnabled {
			for _, id := range cfg.FallbackProfileIDs {
				profile, ok := cfg.ModelProfileByID(id)
				if !ok || strings.TrimSpace(profile.ID) == strings.TrimSpace(primary.ID) {
					continue
				}
				profiles = append(profiles, profile)
			}
		}
		strategy = llm.StrategyFallback
	}
	if !cfg.AutoFallbackEnabled && strategy == llm.StrategyFallback {
		strategy = llm.StrategyPrimary
	}
	return conversation.NewStrategyCallerForProfiles(strategy, profiles)
}

func newAgentWithDependencies(cfg *config.Config, deps dependencies) *Agent {
	handler := tools.NewToolHandler()
	if deps.pluginMgr == nil {
		deps.pluginMgr = pluginrt.NewManager(pkgregistry.IsPlatformCapability)
	}
	var pluginKV *pluginrt.PluginKVBroker
	if cfg != nil {
		var err error
		pluginKV, err = pluginrt.NewPluginKVBrokerDurable(filepath.Join(cfg.StateDir, "plugins"), "plugin_kv")
		if err != nil {
			// KV is an optional capability: packages declaring `memory` would
			// silently lose it, so surface the failure instead of dropping it.
			fmt.Fprintf(os.Stderr, "Warning: plugin KV store unavailable: %v\n", err)
		}
	}
	if deps.subagentJobs == nil {
		deps.subagentJobs = newSubagentJobStore(subagentJobsDir(cfg))
	}
	if deps.workflows == nil {
		deps.workflows = newWorkflowStore(filepath.Join(cfg.StateDir, "workflows"))
	}
	if deps.flows == nil {
		deps.flows = newFlowStore(filepath.Join(cfg.StateDir, "flows"))
	}
	if deps.summarizer == nil {
		deps.summarizer = compress.NewRuleBasedSessionSummarizer(deps.compressor)
	}
	if deps.sandbox == nil {
		deps.sandbox = sandboxFromConfig(cfg)
	}
	agent := &Agent{
		cfg:               cfg,
		toolHandler:       handler,
		todoMgr:           deps.todoMgr,
		taskboard:         deps.taskboard,
		taskboardExec:     deps.taskboardExec,
		skillLoader:       deps.skillLoader,
		instrLoader:       deps.instrLoader,
		memoryMgr:         deps.memoryMgr,
		memoryExt:         deps.memoryExt,
		memoryStrategy:    deps.memoryStrategy,
		notesMgr:          deps.notesMgr,
		mcpMgr:            deps.mcpMgr,
		compressor:        deps.compressor,
		summarizer:        deps.summarizer,
		taskMgr:           deps.taskMgr,
		bgMgr:             deps.bgMgr,
		webSearch:         deps.webSearch,
		webFetch:          deps.webFetch,
		browser:           deps.browser,
		permissions:       deps.permissions,
		historySearch:     nil,
		sessionAdmin:      nil,
		cron:              deps.cron,
		heartbeat:         deps.heartbeat,
		media:             deps.media,
		msgBus:            deps.msgBus,
		teamMgr:           deps.teamMgr,
		subagentJobs:      deps.subagentJobs,
		workflows:         deps.workflows,
		flows:             deps.flows,
		humanTasks:        deps.humanTasks,
		templateMgr:       deps.templateMgr,
		client:            deps.client,
		pluginMgr:         deps.pluginMgr,
		packageRuntimeIDs: make(map[string]struct{}),
		pluginKV:          pluginKV,
		sandbox:           deps.sandbox,
		roleBundles:       newRoleBundleRegistry(),
		screener:          buildScreener(cfg, deps.client),
		decisionCaller:    buildDecisionCaller(cfg, deps.client),
		messages:          []protocol.Message{},
		activeSkills:      make(map[string]*activeSkillState),
		transcriptRefs:    nil,
		now:               time.Now,
		prompts: conversation.PromptLayers{
			Base: "You are a helpful AI agent working inside this workspace. Use available tools and skills to solve tasks.",
		},
	}
	agent.jevCompactionCaller = buildJevCompactionCaller(cfg)
	if deps.sessionAdmin != nil {
		agent.sessionAdmin = deps.sessionAdmin.Bind(agent)
	}
	if deps.history != nil {
		agent.historySearch = deps.history.Bind(agent)
	}
	agent.toolHandler.AddBeforeInterceptors(tools.NewPermissionInterceptorWithReview(deps.permissions, agent.reviewPermissionRequest))
	agent.workerRuntime = localGoDexWorkerRuntime{agent: agent}
	agent.RegisterConfiguredACPHarnesses()
	// Wire the plugin kernel into the prompt pipeline: active plugins' prompt
	// contributions (e.g. WASM plugins) become runtime prompt sections.
	if agent.pluginMgr != nil {
		agent.SetPluginPromptProvider(func() []runtimePromptSection {
			return pluginPromptSectionsFromManager(deps.pluginMgr)
		})
	}
	return agent
}

// pluginHTTPGet returns a controlled HTTP host callback for WASM plugins that
// routes through the configured web fetch policy (allow/deny domains, timeout,
// max chars). It returns an error when web fetch is unavailable so plugins
// cannot silently bypass policy.
func (a *Agent) pluginHTTPGet() func(context.Context, string) (string, error) {
	return func(ctx context.Context, rawURL string) (string, error) {
		if a == nil || a.webFetch == nil {
			return "", fmt.Errorf("web fetch is not available to plugins")
		}
		result, err := a.webFetch.Fetch(ctx, rawURL, "auto", 0)
		if err != nil {
			return "", err
		}
		return result.Content, nil
	}
}

// pluginPromptSectionsFromManager maps pluginrt prompt sections onto runtime
// prompt sections (P4 prompt/context contributor).
func pluginPromptSectionsFromManager(manager *pluginrt.Manager) []runtimePromptSection {
	sections := manager.PromptSections()
	out := make([]runtimePromptSection, 0, len(sections))
	for _, section := range sections {
		kind := protocol.KindBackground
		if section.Kind == "memory" {
			kind = protocol.KindMemory
		}
		out = append(out, runtimePromptSection{
			Key:    "plugin:" + section.PluginID + ":" + section.Key,
			Kind:   kind,
			Text:   section.Text,
			Tokens: compress.CountTokens(section.Text),
		})
	}
	return out
}

func loadMessageBus(teamDir string) *message.Bus {
	inboxDir := fmt.Sprintf("%s/inbox", teamDir)
	msgBus := localstore.NewMessageBus(inboxDir)
	if err := msgBus.Load(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to load persisted inbox messages: %v\n", err)
	}
	return msgBus
}

func newSkillLoader(cfg *config.Config, client conversation.Caller) *skill.Loader {
	skillLoader := skill.NewLoader(cfg.SkillsDir)
	if strings.TrimSpace(cfg.APIKey) != "" {
		skillLoader.SetFallbackNormalizer(skill.NewLLMNormalizer(client, cfg.Model, min(cfg.MaxTokens, 2048)))
	}
	return skillLoader
}

func newTeamManager(cfg *config.Config, taskMgr *task.Manager, msgBus *message.Bus, client conversation.Caller) *teammate.Manager {
	teamMgr := teammate.NewManager(cfg.WorkspaceDir, cfg.TeamDir, taskMgr, msgBus, cfg.Model, client, teamtools.NewLoopToolFactories())
	teamMgr.Configure(teammate.RuntimeConfig{
		TeamName:         cfg.TeamName,
		WorkLoopLimit:    cfg.TeammateWorkLimit,
		IdlePollInterval: cfg.TeammatePollEvery,
		IdleTimeout:      cfg.TeammateIdleFor,
	})
	return teamMgr
}

func notesDirForConfig(cfg *config.Config) string {
	if strings.TrimSpace(cfg.HomeDir) != "" {
		return filepath.Join(cfg.HomeDir, "notes")
	}
	return filepath.Join(cfg.StateDir, "notes")
}
