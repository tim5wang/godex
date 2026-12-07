package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tim5wang/godex/internal/core/config"
	"github.com/tim5wang/godex/internal/tools"
)

// Editor-facing completion for the Files code editor.
//
// Why this route exists at all: the backend has had a complete LSP client for a
// while (internal/tools/lsp.go: definition/references/hover/completion/…, with
// gopls / typescript-language-server / pyright-langserver / rust-analyzer), but it
// was only registered as an AGENT TOOL. The Web UI could not reach it, so the
// editor's completion popup was limited to whatever the CodeMirror language
// packages derive from the buffer. This route is the missing seam.
//
// Two properties drive the design, and both are load-bearing:
//
//  1. The buffer may be UNSAVED. The agent tool opens documents by reading the
//     file from disk, which is right for a tool call and wrong for an editor: the
//     suggestion list would describe the text as of the last save. The request
//     therefore carries the whole buffer, and the backend feeds THAT to the
//     language server (tools.LSPClient.CompleteWithContent — the disk is never
//     read on this path).
//
//  2. A language server may be absent, still indexing, or slower than a keystroke.
//     None of those is an error a user can act on while typing, so they are
//     reported as a normal 200 with `available:false` and a reason, and the
//     editor silently keeps using its local sources. A 5xx here would surface as
//     a red toast on every keystroke on a machine without gopls.
//
// Timeouts and fan-out are bounded for the same reason: the first request against
// a cold workspace has to answer fast enough to be useless rather than annoying.

const (
	// completionRequestTimeout bounds ONE completion request. A cold gopls spends
	// seconds loading the package graph, and blocking the popup that long is worse
	// than showing local candidates, so the request gives up early and reports
	// "warming". Warming itself runs detached (see tools.LSPClient.EnsureServer),
	// so a later keystroke gets the real answer.
	completionRequestTimeout = 2 * time.Second

	// maxCompletionContentBytes matches the agent tool's own 500 KiB document cap
	// (readFileContent). Beyond it the payload would dominate the request and no
	// server would finish inside completionRequestTimeout anyway.
	maxCompletionContentBytes = 500 * 1024

	// maxCompletionRequestBytes caps the whole body: the buffer plus JSON escaping.
	maxCompletionRequestBytes = maxCompletionContentBytes*2 + (64 << 10)

	// defaultCompletionLimit mirrors tools.DefaultCompletionLimit: a bare prefix
	// can match thousands of symbols, and none of them past the first screenful
	// is useful in a popup.
	defaultCompletionLimit = tools.DefaultCompletionLimit

	// maxCompletionLimit is the hard ceiling, so a caller cannot ask for a list
	// large enough to bloat the response.
	maxCompletionLimit = 500
)

// completionOutcome is the provider's answer, shaped for the HTTP response.
//
// Only Available=true carries Items. Everything else carries a Reason, which the
// front end uses for its own (silent) fallback decision and which a developer can
// read in the network tab — never shown to a user while typing.
type completionOutcome struct {
	Available bool
	Reason    string
	Language  string
	Items     []tools.LSPCompletionItem
}

// Reasons a completion request produced no items. Deliberately stable strings:
// the editor treats every one of them the same way (fall back to local sources),
// so this is observability, not control flow.
const (
	completionReasonUnsupported = "unsupported-language" // no configured server for this extension
	completionReasonNotInstalled = "server-not-installed" // binary missing from PATH
	completionReasonWarming     = "warming"               // server exists but has not finished initialize
	completionReasonUnavailable = "unavailable"           // started but died, or the request failed
	completionReasonTimeout     = "timeout"               // exceeded completionRequestTimeout
	completionReasonTooLarge    = "content-too-large"     // buffer past maxCompletionContentBytes
)

// fileCompletionProvider is the seam the route talks to. It is an interface so
// the route can be tested without spawning a real language server, and so an
// embedder could swap in something else.
type fileCompletionProvider interface {
	Complete(ctx context.Context, workspaceDir, filePath, content string, line, character, limit int) completionOutcome
}

// lspCompletionProvider answers completion requests from the backend LSP client.
type lspCompletionProvider struct {
	pool *lspClientPool

	mu sync.Mutex
	// installedOnce memoizes "is this server binary on PATH" per language. See
	// installed().
	installedOnce map[string]bool
}

func newLSPCompletionProvider() *lspCompletionProvider {
	return &lspCompletionProvider{pool: newLSPClientPool()}
}

func (p *lspCompletionProvider) Complete(ctx context.Context, workspaceDir, filePath, content string, line, character, limit int) completionOutcome {
	client := p.pool.forWorkspace(workspaceDir)

	language := client.LanguageForPath(filePath)
	if language == "" {
		return completionOutcome{Reason: completionReasonUnsupported}
	}
	if !p.installed(client, language) {
		return completionOutcome{Reason: completionReasonNotInstalled, Language: language}
	}

	// Start (or keep waiting for) the server, then answer from whatever state it
	// is in now. EnsureServer is idempotent and starts the process at most once.
	if err := client.EnsureServer(language); err != nil {
		return completionOutcome{Reason: completionReasonUnavailable, Language: language}
	}
	if !client.ServerReady(language) {
		// The first request against a workspace lands here. Answering 200 with
		// "warming" (instead of blocking) is what keeps typing responsive.
		return completionOutcome{Reason: completionReasonWarming, Language: language}
	}

	items, err := client.CompleteWithContent(ctx, filePath, language, content, line, character, limit)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return completionOutcome{Reason: completionReasonTimeout, Language: language}
		}
		if errors.Is(err, tools.ErrLSPServerUnavailable) {
			// The server exited between the readiness check and the request.
			return completionOutcome{Reason: completionReasonWarming, Language: language}
		}
		return completionOutcome{Reason: completionReasonUnavailable, Language: language}
	}
	if items == nil {
		items = []tools.LSPCompletionItem{}
	}
	return completionOutcome{Available: true, Language: language, Items: items}
}

// installed memoizes the PATH probe.
//
// CheckServers runs exec.LookPath for every configured server, and this route is
// called on nearly every keystroke batch — four PATH resolutions per call is
// waste on a hot path. The answer cannot change while the process runs (installing
// gopls mid-session is handled by the editor's next reload).
func (p *lspCompletionProvider) installed(client *tools.LSPClient, language string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if answer, ok := p.installedOnce[language]; ok {
		return answer
	}
	answer := client.ServerInstalled(language)
	if p.installedOnce == nil {
		p.installedOnce = make(map[string]bool)
	}
	p.installedOnce[language] = answer
	return answer
}

// lspClientPool keeps ONE LSP client per workspace directory.
//
// Reusing the client is the whole point: its servers are child PROCESSES, and the
// editor sends a request per keystroke batch. Constructing a client per request
// (tools.NewLSPClient) would spawn a fresh gopls/typescript-language-server each
// time — the servers would never live long enough to finish indexing, and the
// machine would be covered in short-lived processes.
//
// The cycle is: client → servers (per language) → openedDocs (per URI, kept in
// sync by CompleteWithContent). All three levels must persist across requests for
// completion to work at all.
//
// Keyed by the workspace directory, because a language server is rooted at one
// workspace. Clients are process-lifetime; the number of distinct workspace roots
// an instance serves is small (its own workspace, plus one per root= a user opens)
// and each client only spawns a server when asked, so this does not accumulate
// runnable processes.
type lspClientPool struct {
	mu      sync.Mutex
	clients map[string]*tools.LSPClient
	// newClient is a field so tests can count instantiations instead of spawning
	// real language servers.
	newClient func(workspace string) *tools.LSPClient
}

func newLSPClientPool() *lspClientPool {
	return &lspClientPool{
		clients:   make(map[string]*tools.LSPClient),
		newClient: tools.NewLSPClient,
	}
}

func (p *lspClientPool) forWorkspace(dir string) *tools.LSPClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	if client, ok := p.clients[dir]; ok {
		return client
	}
	if p.newClient == nil {
		p.newClient = tools.NewLSPClient
	}
	client := p.newClient(dir)
	p.clients[dir] = client
	return client
}

// registerFileCompletionRoute wires POST /files/completion.
//
// It is registered from registerFileRoutes so it inherits exactly the same gate as
// every other files route (centerLocal) — a new files surface must not end up on a
// weaker one just because it was added later.
func registerFileCompletionRoute(mux *http.ServeMux, protected func(http.Handler) http.Handler, manager *config.Manager, provider fileCompletionProvider) {
	if provider == nil {
		return
	}
	mux.Handle("POST /files/completion", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Root      string `json:"root"`
			Path      string `json:"path"`
			Content   string `json:"content"`
			Line      int    `json:"line"`
			Character int    `json:"character"`
			Limit     int    `json:"limit"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxCompletionRequestBytes)
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if strings.TrimSpace(req.Path) == "" {
			writeError(w, http.StatusBadRequest, fmt.Errorf("path is required"))
			return
		}
		// LSP positions are 0-based; a negative one is a client bug, not a reason to
		// ask a language server where it is.
		if req.Line < 0 || req.Character < 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("line and character must be >= 0"))
			return
		}
		limit := req.Limit
		if limit <= 0 {
			limit = defaultCompletionLimit
		}
		if limit > maxCompletionLimit {
			limit = maxCompletionLimit
		}

		// Failure from here on is reported as available:false rather than an HTTP
		// error: the editor must degrade to its local sources, not show a failure.
		unavailable := func(reason string) {
			writeJSON(w, http.StatusOK, fileCompletionResponse{Available: false, Reason: reason, Items: []tools.LSPCompletionItem{}})
		}

		if len(req.Content) > maxCompletionContentBytes {
			unavailable(completionReasonTooLarge)
			return
		}

		cfg := manager.Current()
		exec := cfg.Tools.Execution
		// A language server runs on THIS machine and needs a real directory tree. An
		// SSH workspace lives on another host behind SFTP, so there is nothing local
		// to root the server at — say so explicitly instead of failing obscurely.
		if strings.EqualFold(strings.TrimSpace(exec.Mode), "ssh") && strings.TrimSpace(exec.SSHTarget) != "" {
			unavailable("remote-workspace")
			return
		}

		fsys, err := resolveFileRootFromParam(r, manager, req.Root)
		if err != nil {
			unavailable("workspace-unavailable")
			return
		}
		// Abs validates the path against the workspace (escape → error) and gives the
		// language server the absolute path its URIs are built from.
		absPath, err := fsys.Abs(req.Path)
		workspaceDir := fsys.Dir()
		fsys.Close()
		if err != nil {
			unavailable("invalid-path")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), completionRequestTimeout)
		defer cancel()

		outcome := provider.Complete(ctx, workspaceDir, absPath, req.Content, req.Line, req.Character, limit)
		writeJSON(w, http.StatusOK, fileCompletionResponse{
			Available: outcome.Available,
			Reason:    outcome.Reason,
			Language:  outcome.Language,
			Items:     nonNilItems(outcome.Items),
		})
	})))
}

func nonNilItems(items []tools.LSPCompletionItem) []tools.LSPCompletionItem {
	if items == nil {
		return []tools.LSPCompletionItem{}
	}
	return items
}

// fileCompletionResponse is the route's body.
//
// `available:false` is a normal answer with an empty item list, never an error
// status: the editor calls this while the user types, and every unavailable case
// (no server installed, still indexing, remote workspace) means "use your local
// sources", not "tell the user something broke".
type fileCompletionResponse struct {
	Available bool                     `json:"available"`
	Reason    string                   `json:"reason,omitempty"`
	Language  string                   `json:"language,omitempty"`
	Items     []tools.LSPCompletionItem `json:"items"`
}
