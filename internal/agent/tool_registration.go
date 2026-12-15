package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/core/ptc"
	"github.com/tim5wang/godex/internal/platform/tooling"
	"github.com/tim5wang/godex/internal/platform/workspacefs"
	"github.com/tim5wang/godex/internal/plugins/taskboard"
	"github.com/tim5wang/godex/internal/tools"
	"github.com/tim5wang/godex/internal/tools/teamtools"
)

const (
	bundleCoreCode   = "core_code"
	bundleWriting    = "writing"
	bundlePlanning   = "planning"
	bundleBackground = "background"
	bundleTaskBoard  = "task_board"
	bundleTeam       = "team"
	bundleSubagent   = "subagent"
	bundleMCP        = "mcp"
	bundleWeb        = "web"
	bundleBrowser    = "browser"
	bundleDesktop    = "desktop"
	bundleDelivery   = "delivery"
	bundlePackages   = "packages"
	bundleExternal   = "external_agents"
	bundleLSP        = "lsp"
	// bundleNotes is deliberately its own opt-in bundle. Notes live outside the
	// workspace sandbox (cfg.HomeDir/notes), so loading it is an explicit decision
	// to let a session write user-level notes. Read-only subagents never get it:
	// the durable subagent runtime only provides an allowlisted tool surface.
	bundleNotes = "notes"
)

const bundleRemoteWorkspace = "remote_workspace"

// bundlePTC groups the programmatic-tool-calling tool. It is deliberately its
// own opt-in bundle and is never DefaultActive: PTC adds an interpreter layer
// between the model and the tools, so a session must opt in explicitly through
// tool_exchange (or a template that pins the bundle) rather than inheriting it
// from core_code. See docs/ptc-programmatic-tool-calling.md for the measured
// benefit boundary that made this opt-in instead of on-by-default.
const bundlePTC = ptc.Bundle

// bundleNodes groups the node tools: read-only observation (node_list /
// node_get) plus remote execution (node_exec). None of them are DefaultActive:
// node data is center-scoped, so a session opts in through tool_exchange or a
// template rather than every turn carrying a control-plane tool. node_exec in
// particular must stay opt-in because it runs shell commands on a remote
// machine. The bundle is deliberately separate from remote_workspace, whose
// tool reads one exported directory on the configured tool node instead of
// listing registry entries.
const bundleNodes = "nodes"

// builtinPluginOwner* identify the owning dynamic component of builtin tools
// that are registered through the pluginrt ownership model. UnregisterOwner
// with one of these ids cleanly removes the whole builtin group.
const (
	builtinPluginOwnerMCP = "godex:builtin:mcp"
)

// registerToolTo registers a tool and returns its reversible registration
// handle. Dynamic components (plugins, packages, MCP bridges) can keep the
// handle and call Dispose to unload the tool cleanly.
func (a *Agent) registerToolTo(handler *tools.ToolHandler, tool tools.Tool, meta tools.ToolMeta) *tools.Registration {
	return handler.RegisterWithMeta(tool, meta)
}

// registerOwnedTool registers a tool owned by the named dynamic component
// (e.g. a plugin or package id). The returned handle is reversible, and
// UnregisterOwner on the handler removes every tool of that owner.
func (a *Agent) registerOwnedTool(handler *tools.ToolHandler, owner string, tool tools.Tool, meta tools.ToolMeta) (*tools.Registration, error) {
	return handler.RegisterOwned(owner, tool, meta)
}

// registerMCPServerTools discovers and registers one first-class tool per
// declared tool of every configured MCP server (stdio or streamable-http).
// Each server owns its tools (owner "mcp:<server>"), so unregistering one
// server's tools never affects another. Server-tool discovery failures are
// non-fatal: the generic list_mcp_tools/call_mcp_tool bridge remains available
// as a fallback.
func (a *Agent) registerMCPServerTools(handler *tools.ToolHandler) {
	if a.mcpMgr == nil {
		return
	}
	servers := a.mcpMgr.ListToolServers()
	configured := make(map[string]bool, len(servers))
	for _, name := range servers {
		configured["mcp:"+name] = true
	}
	for _, bundle := range handler.Catalog().Bundles {
		if bundle.Name != bundleMCP {
			continue
		}
		for _, name := range bundle.Tools {
			if owner := handler.OwnerFor(name); strings.HasPrefix(owner, "mcp:") && !configured[owner] {
				handler.UnregisterOwner(owner)
			}
		}
	}
	for _, serverName := range servers {
		owner := "mcp:" + serverName
		decls, _ := a.mcpMgr.CachedServerTools(serverName)
		if decls == nil {
			continue
		} // No successful schema snapshot yet.
		active := handler.ActiveToolNames()
		handler.UnregisterOwner(owner)
		for _, decl := range decls {
			tool, toolErr := tools.NewMCPServerTool(a.mcpMgr, serverName, decl)
			if toolErr != nil {
				continue
			}
			_, _ = a.registerOwnedTool(handler, owner, tool, tools.ToolMeta{
				Bundle:  bundleMCP,
				Summary: "first-class tool from MCP server " + serverName,
			})
		}
		handler.SetActiveToolsExact(active...)
	}
	if handler == a.toolHandler {
		a.mu.Lock()
		active := handler.ActiveToolNames()
		pending := a.pendingMCPActiveTools[:0]
		for _, name := range a.pendingMCPActiveTools {
			if strings.HasPrefix(handler.OwnerFor(name), "mcp:") {
				active = append(active, name)
			} else {
				pending = append(pending, name)
			}
		}
		a.pendingMCPActiveTools = pending
		handler.SetActiveToolsExact(active...)
		a.mu.Unlock()
	}
}

// RegisterTransientMCPServerTools discovers one transient MCP server and
// exposes its tools on this session's active tool surface. Re-registering the
// same owner replaces its prior declarations.
func (a *Agent) RegisterTransientMCPServerTools(ctx context.Context, owner, serverName string) error {
	if a == nil || a.mcpMgr == nil || a.toolHandler == nil {
		return fmt.Errorf("mcp runtime is unavailable")
	}
	decls, err := a.mcpMgr.ListServerTools(ctx, serverName)
	if err != nil {
		return err
	}
	a.toolHandler.UnregisterOwner(owner)
	active := a.toolHandler.ActiveToolNames()
	for _, decl := range decls {
		tool, err := tools.NewMCPServerTool(a.mcpMgr, serverName, decl)
		if err != nil {
			return err
		}
		if _, err := a.registerOwnedTool(a.toolHandler, owner, tool, tools.ToolMeta{
			Bundle:  bundleMCP,
			Summary: "ACP client MCP server " + serverName,
		}); err != nil {
			return err
		}
		active = append(active, tool.Name())
	}
	a.toolHandler.SetActiveTools(active...)
	return nil
}

// UnregisterTransientMCPServerTools removes all tools contributed by one ACP
// session-scoped MCP server.
func (a *Agent) UnregisterTransientMCPServerTools(owner string) {
	if a != nil && a.toolHandler != nil {
		a.toolHandler.UnregisterOwner(owner)
	}
}

func (a *Agent) registerTool(tool tools.Tool, meta tools.ToolMeta) *tools.Registration {
	return a.registerToolTo(a.toolHandler, tool, meta)
}

func executionConfigFromRuntime(cfg config.ToolExecutionConfig) tooling.ExecutionConfig {
	return tooling.ExecutionConfig{
		Mode:               cfg.Mode,
		DockerImage:        cfg.DockerImage,
		DockerNetwork:      cfg.DockerNetwork,
		SSHTarget:          cfg.SSHTarget,
		SSHWorkspace:       cfg.SSHWorkspace,
		SSHOptions:         append([]string{}, cfg.SSHOptions...),
		RelayCenter:        cfg.RelayCenter,
		RelayNode:          cfg.RelayNode,
		RelayToken:         cfg.RelayToken,
		ShellAllowPatterns: append([]string{}, cfg.ShellAllowPatterns...),
		ShellDenyPatterns:  append([]string{}, cfg.ShellDenyPatterns...),
	}
}

// RegisterTools registers available tools.
func (a *Agent) RegisterTools() {
	a.registerToolsWith(a.toolHandler)
	if err := a.ActivateInstalledPackageRuntimes(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to activate one or more package runtimes: %v\n", err)
	}
}

func (a *Agent) registerToolsWith(handler *tools.ToolHandler) {
	a.syncWorkingContext(handler)
	binding := a.SandboxBinding()
	workspaceDir := binding.WorkspaceDir
	tempDir := binding.TempDir
	execution := binding.Execution

	// Create a unified workspacefs.FS backed by the sandbox. For local
	// sessions, read_file and attach_file additionally get read-only access
	// to this session's own uploaded attachments. Writes through the same FS
	// remain workspace-bound, and other sessions' attachment dirs are not
	// exposed.
	var readAllowlist []string
	if sessionID := strings.TrimSpace(a.sessionID); sessionID != "" && a.cfg != nil && strings.TrimSpace(a.cfg.SessionsDir) != "" {
		readAllowlist = append(readAllowlist, filepath.Join(a.cfg.SessionsDir, sessionID, "attachments"))
	}
	// The file tools must share the sandbox's filesystem view: relay sessions
	// (exec_mode=relay:<node>, docs/remote-sandbox-design.md) get a RemoteFS
	// that forwards every read/write/glob/ls to the B-side node through the
	// center tunnel. newWorkspaceFSForExecution only remote-izes SSH, so using
	// it for relay would silently list local files — the bug fixed here.
	var fileToolFS workspacefs.FS
	if execution.Mode == tooling.ExecutionModeRelay {
		if fs, err := a.ensureSandbox().FileSystem(); err == nil && fs != nil {
			fileToolFS = fs
		}
	}
	if fileToolFS == nil {
		fileToolFS = newWorkspaceFSForExecution(workspaceDir, execution, readAllowlist...)
	}
	// Attach the FS to the file executor so ReadFileLines/WriteFile/EditFile
	// use the correct backend.
	fileExecutor := tooling.NewWorkspaceExecutorWithTempDirAndExecution(workspaceDir, tempDir, execution)
	fileExecutor.SetFS(fileToolFS)

	a.registerToolTo(handler, tools.NewBashToolWithExecution(workspaceDir, tempDir, execution), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewGlobToolWithFS(fileToolFS, workspaceDir, a.cfg.Tools.Glob.DefaultMaxResults), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewReadFileToolWithExecutor(fileExecutor), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewWriteFileToolWithExecutor(fileExecutor), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewEditFileToolWithExecutor(fileExecutor), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewAttachFileToolWithFS(fileToolFS, workspaceDir), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewGrepToolWithFS(fileToolFS, workspaceDir), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewFindToolWithFS(fileToolFS, workspaceDir), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewLsToolWithFS(fileToolFS, workspaceDir), tools.ToolMeta{
		Bundle:        bundleCoreCode,
		Summary:       "workspace shell commands and code file access",
		DefaultActive: true,
	})
	if node := strings.TrimSpace(a.cfg.Control.ToolNodeID); node != "" {
		a.registerToolTo(handler, tools.NewRemoteWorkspaceTool(a.cfg.Control.CenterURL, node), tools.ToolMeta{
			Bundle:  bundleRemoteWorkspace,
			Summary: "read the configured remote workspace export and replay receipts",
		})
	}
	// Node observation is registered even without a center: the tool then answers
	// "未配置 center" as ordinary output, which is more useful to the model than
	// the capability being invisible. Registration is unconditional so the bundle
	// stays discoverable through tool_exchange.
	a.registerToolTo(handler, tools.NewNodeListTool(a.cfg.Control.CenterURL), tools.ToolMeta{
		Bundle:  bundleNodes,
		Summary: "read-only: list control-center registered nodes as redacted summaries",
	})
	a.registerToolTo(handler, tools.NewNodeGetTool(a.cfg.Control.CenterURL), tools.ToolMeta{
		Bundle:  bundleNodes,
		Summary: "read-only: read one control-center registered node as a redacted summary",
	})
	// node_exec runs shell on a remote machine, so it is opt-in (no
	// DefaultActive) and additionally gated by the interactive approval rule on
	// every single call. Registration is unconditional so the capability stays
	// discoverable and degrades to guidance when no center is configured.
	a.registerToolTo(handler, tools.NewNodeExecTool(a.cfg.Control.CenterURL), tools.ToolMeta{
		Bundle:  bundleNodes,
		Summary: "run one shell command on a remote node through the center relay (requires approval on every call)",
	})

	a.registerToolTo(handler, tools.NewTaskTool(a.taskMgr), tools.ToolMeta{
		Bundle:  bundleTaskBoard,
		Summary: "persistent task board operations",
	})

	a.registerToolTo(handler, teamtools.NewReadInboxTool(a.msgBus, a.cfg.LeadName), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})
	a.registerToolTo(handler, teamtools.NewSendMessageTool(a.msgBus, a.cfg.LeadName), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})
	a.registerToolTo(handler, teamtools.NewBroadcastTool(a.msgBus, a.teamMgr, a.cfg.LeadName), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})
	a.registerToolTo(handler, teamtools.NewShutdownRequestTool(a.teamMgr), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})
	a.registerToolTo(handler, teamtools.NewListTool(a.teamMgr), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})
	a.registerToolTo(handler, teamtools.NewPlanApprovalTool(a.msgBus, a.teamMgr, a.cfg.LeadName), tools.ToolMeta{
		Bundle:  bundleTeam,
		Summary: "teammate inbox, messaging, and approval workflows",
	})

	a.registerToolTo(handler, tools.NewMemoryTool(a.memoryToolWriter()), tools.ToolMeta{AlwaysActive: true})
	// PTC is opt-in: registered unconditionally so the bundle stays discoverable
	// through tool_exchange, but not active until the session enables it. Nested
	// script calls go through this same handler, so they inherit the active-tool
	// check and the permission interceptor chain.
	a.registerToolTo(handler, ptc.NewTool(handler), tools.ToolMeta{
		Bundle:  bundlePTC,
		Summary: "programmatic tool calling: one read-only script folds several tool round-trips into one call",
	})
	if a.notesMgr != nil {
		// Not AlwaysActive and not DefaultActive: the notes bundle is opt-in, so a
		// session only gains note access through tool_exchange or a template.
		a.registerToolTo(handler, tools.NewNoteTool(a.notesMgr), tools.ToolMeta{
			Bundle:  bundleNotes,
			Summary: "read and write the user's Markdown notes, shared with the Notes workbench",
		})
	}
	if a.workContextTool != nil {
		a.registerToolTo(handler, a.workContextTool, tools.ToolMeta{Bundle: bundleWorkContext, DefaultActive: true, Summary: "current desktop work state and evidence-backed memory"})
	}
	if a.workArchitectureTool != nil {
		a.registerToolTo(handler, a.workArchitectureTool, workArchitectureToolMeta)
	}
	a.registerToolTo(handler, tools.NewSkillTool(a), tools.ToolMeta{AlwaysActive: true})
	a.registerToolTo(handler, tools.NewListPackagesTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package and prompt ecosystem"})
	a.registerToolTo(handler, tools.NewInstallPackageTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package and prompt ecosystem"})
	a.registerToolTo(handler, tools.NewRemovePackageTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package and prompt ecosystem"})
	a.registerToolTo(handler, tools.NewListPromptsTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package and prompt ecosystem"})
	a.registerToolTo(handler, tools.NewListPackageCommandsTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package command declarations"})
	a.registerToolTo(handler, tools.NewListPackageRolesTool(a), tools.ToolMeta{Bundle: bundlePackages, Summary: "declaration-only package subagent role declarations"})
	a.registerToolTo(handler, tools.NewCompressTool(a), tools.ToolMeta{AlwaysActive: true})
	a.registerToolTo(handler, tools.NewSelfdocsTool(), tools.ToolMeta{AlwaysActive: true})
	if a.historySearch != nil {
		a.registerToolTo(handler, tools.NewHistorySearchTool(a.historySearch), tools.ToolMeta{AlwaysActive: true})
	}
	if a.sessionAdmin != nil {
		a.registerToolTo(handler, tools.NewManageSessionTool(a.sessionAdmin), tools.ToolMeta{AlwaysActive: true})
	}
	a.registerToolTo(handler, tools.NewToolExchangeTool(handler), tools.ToolMeta{AlwaysActive: true})
	if a.cron != nil {
		a.registerToolTo(handler, tools.NewCronTool(a.cron), tools.ToolMeta{AlwaysActive: true})
	}
	if a.heartbeat != nil {
		a.registerToolTo(handler, tools.NewHeartbeatTool(a.heartbeat), tools.ToolMeta{AlwaysActive: true})
	}

	if a.webSearch != nil && a.cfg.Tools.WebSearch.Enabled {
		a.registerToolTo(handler, tools.NewWebSearchTool(a.webSearch), tools.ToolMeta{
			Bundle:        bundleWeb,
			Summary:       "current information lookup and page fetching",
			DefaultActive: true,
		})
	}
	if a.webFetch != nil && a.cfg.Tools.WebFetch.Enabled {
		a.registerToolTo(handler, tools.NewWebFetchTool(a.webFetch), tools.ToolMeta{
			Bundle:        bundleWeb,
			Summary:       "current information lookup and page fetching",
			DefaultActive: true,
		})
	}
	if a.browser != nil && a.cfg.Tools.Browser.Enabled {
		a.registerToolTo(handler, tools.NewBrowserTool(a.browser, workspaceDir), tools.ToolMeta{
			Bundle:  bundleBrowser,
			Summary: "interactive browser automation for dynamic pages",
		})
	}
	a.registerToolTo(handler, tools.NewDesktopTool(tools.NewDesktopService(tempDir)), tools.ToolMeta{
		Bundle:  bundleDesktop,
		Summary: "local desktop screenshots, clipboard, keyboard, mouse, and window inspection",
	})

	a.registerToolTo(handler, tools.NewBackgroundTool(a.bgMgr, workspaceDir, tempDir, execution), tools.ToolMeta{
		Bundle:  bundleBackground,
		Summary: "long-running command execution and status checks",
	})
	a.registerToolTo(handler, newWorkflowTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "isolated delegated exploration or implementation work",
	})
	a.registerToolTo(handler, newAgentGraphTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "dynamic agent graph DAG abstraction over durable workflow nodes",
	})
	a.registerToolTo(handler, newLongTaskTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "Ralph-style prioritized long task orchestration over durable workflow nodes",
	})
	a.registerToolTo(handler, newFlowInspectTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "Business Flow inspection: aggregate run health across published flows (P3 Agent 闭环定期巡检)",
	})
	a.registerToolTo(handler, newFlowDesignTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "Business Flow design method set: generate/amend/validate Flow Spec v1 definitions from natural language (Agent 辅助设计)",
	})
	a.registerToolTo(handler, newCreateFlowTool(a), tools.ToolMeta{
		Bundle:  bundleSubagent,
		Summary: "Business Flow persistence: save an approved Flow Spec draft as a new version (closes the flow_design loop)",
	})
	a.registerSubagentTool(handler)
	a.registerToolTo(handler, tools.NewACPAgentTool(a.cfg.ACP.Agents, workspaceDir), tools.ToolMeta{
		Bundle:  bundleExternal,
		Summary: "external ACP agent delegation over stdio",
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewListMCPResourcesTool(a.mcpMgr), tools.ToolMeta{
		Bundle:  bundleMCP,
		Summary: "configured MCP resource servers",
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewReadMCPResourceTool(a.mcpMgr), tools.ToolMeta{
		Bundle:  bundleMCP,
		Summary: "configured MCP resource servers",
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewListMCPToolsTool(a.mcpMgr), tools.ToolMeta{
		Bundle:        bundleMCP,
		Summary:       "discover MCP tools (bridge)",
		DefaultActive: true,
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewCallMCPToolTool(a.mcpMgr), tools.ToolMeta{
		Bundle:        bundleMCP,
		Summary:       "call MCP tools (bridge)",
		DefaultActive: true,
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewListMCPPromptsTool(a.mcpMgr), tools.ToolMeta{
		Bundle:  bundleMCP,
		Summary: "configured stdio MCP prompt servers",
	})
	a.registerOwnedTool(handler, builtinPluginOwnerMCP, tools.NewGetMCPPromptTool(a.mcpMgr), tools.ToolMeta{
		Bundle:  bundleMCP,
		Summary: "configured stdio MCP prompt servers",
	})
	// §5.2 dynamic per-server registration: each configured stdio MCP server's
	// tools appear directly in the catalog (namespaced <server>__<tool>) with
	// owner mcp:<server>, so unload/reload of one server never touches others.
	a.registerMCPServerTools(handler)
	a.registerToolTo(handler, tools.NewLSPTool(workspaceDir), tools.ToolMeta{
		Bundle:        bundleLSP,
		Summary:       "LSP code intelligence (definitions, references, hover, diagnostics, completions)",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewUICardTool(), tools.ToolMeta{
		Bundle:  bundleDelivery,
		Summary: "structured interactive cards (form / button group / markdown) for rich chat UI",
	})
	a.registerToolTo(handler, tools.NewTodoWriteTool(a.todoMgr), tools.ToolMeta{
		Bundle:        bundlePlanning,
		Summary:       "lightweight todo planning and progress tracking",
		DefaultActive: true,
	})
	a.registerToolTo(handler, tools.NewTodoListTool(a.todoMgr), tools.ToolMeta{
		Bundle:        bundlePlanning,
		Summary:       "lightweight todo planning and progress tracking",
		DefaultActive: true,
	})
	if a.taskboard != nil {
		a.registerToolTo(handler, taskboard.NewTaskboardToolWithExecutor(a.taskboard, a.taskboardExec), tools.ToolMeta{
			Bundle:  bundleTaskBoard,
			Summary: "cross-session project task board (claim/execute/accept cards, dispatch to execution sessions)",
		})
	}
	if a.cfg.Tools.Execution.ScopeWrite {
		handler.AddBeforeInterceptorsForTools(
			[]string{"write_file", "edit_file"},
			NewScopeWriteInterceptor(workspaceDir),
		)
	}
	handler.ActivateDefaults()
}
