package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/tim5wang/godex/internal/contracts/protocol"
	"github.com/tim5wang/godex/internal/core/conversation"
	"github.com/tim5wang/godex/internal/core/memory"
)

// ErrSideQueryNoAgent is returned when a side query is built without an agent.
var ErrSideQueryNoAgent = errors.New("side query requires an agent")

// SideQueryInstruction is the boundary + no-tool + brevity guidance appended as
// the final user message of every side question.
//
// Why guidance exists at all: the side query deliberately keeps the SAME tools
// schema as the main request, because dropping it truncates the cacheable
// prefix to the system block (client.go marks cache_control on the last tool)
// and because the provider may reject a tool_result/assistant mismatch. Keeping
// the schema means the prompt must say the schema is not actionable here.
// Enforcement (rewriting a tool_use into "（此项未执行）") is the seatbelt; this
// instruction is how the model is supposed to drive.
const SideQueryInstruction = `这是一次侧问（/btw）：只回答下面这一个问题，不要恢复、继续或 steer 主任务。
- 你没有工具：不能读写文件、不能执行命令、不能搜索、不能调用任何工具。请不要尝试调用工具。如果这个问题必须查证代码或运行环境才能回答，就直接说明「需要升级为正式任务」。
- 只依据上面已经给出的会话上下文回答。上下文里没有的东西就说不知道或不确定，不要编造。
- 直接给结论，三五句话内说完。不要复述上下文，不要分节展开，不要长篇解释。

侧问：`

// Caller exposes the session's model caller so a caller outside this package
// (the backend's /btw path) can run one extra request without opening a turn.
// The returned caller is the same instance the turn loop uses, which is what
// keeps the two request shapes comparable.
func (a *Agent) Caller() conversation.Caller {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client
}

// BuildSideQueryRequest assembles the one-shot, read-only model request behind
// /btw.
//
// It reuses the main request's cacheable segments exactly as the main turn
// builds them — system prompt, the quasi-stable prefix (memory index, runtime
// prompt sections, identity/core memory) and the tool schemas — then appends a
// single new user message holding the side question. Nothing here mutates
// conversation state: no compaction, no runtime ack, no history append, no tool
// activation, no injection recording. The snapshot is taken at submit time,
// which is the documented contract ("以提交时刻的快照为准").
//
// The volatile runtime tail (memory recall, project ledger, todos, date) is
// omitted on purpose: it changes every request so it cannot help the cache, and
// the ack it carries would silently consume notifications the main turn still
// needs to see.
func (a *Agent) BuildSideQueryRequest(ctx context.Context, sessionID, question string) (protocol.Request, error) {
	if a == nil {
		return protocol.Request{}, ErrSideQueryNoAgent
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return protocol.Request{}, errors.New("side query question is empty")
	}

	agentProfile := agentProfileFromContext(ctx)
	system, promptStateSections, err := a.contextPrompts(ctx, agentProfile)
	if err != nil {
		return protocol.Request{}, err
	}
	history, _ := a.messageState()
	history = dedupeRepeatedLargeToolResultSummaries(history)
	// Read-only recall: collectMemoryMessagesReadOnly never records an
	// injection, so asking a side question cannot change what the next main
	// request recalls.
	_, memoryLayers, err := a.collectMemoryMessagesReadOnly(history)
	if err != nil {
		return protocol.Request{}, err
	}
	memoryIndexMessage, _, err := a.buildMemoryIndexPromptMessage()
	if err != nil {
		return protocol.Request{}, err
	}
	quasiStable := make([]protocol.Message, 0, len(promptStateSections)+2)
	if memoryIndexMessage.Metadata != nil {
		quasiStable = append(quasiStable, memoryIndexMessage)
	}
	quasiStable = append(quasiStable, runtimePromptMessages(promptStateSections)...)
	// Identity/core memory is quasi-stable and therefore part of the cacheable
	// prefix; the volatile "relevant" layer is left out on purpose (see below).
	quasiStable = append(quasiStable, memoryLayerMessages(memory.ContextLayers{
		Identity: memoryLayers.Identity,
		Core:     memoryLayers.Core,
	})...)

	messages := make([]protocol.Message, 0, len(quasiStable)+len(history)+1)
	messages = append(messages, protocol.CloneMessages(quasiStable)...)
	messages = append(messages, protocol.CloneMessages(history)...)
	messages = append(messages, protocol.NewTextMessage(protocol.RoleUser, SideQueryInstruction+question))

	apiMessages, err := conversation.BuildAPIMessages(ctx, messages, conversation.BuildInputOptions{
		SessionID:     sessionID,
		SupportsImage: true,
		Processor:     a.media,
	})
	if err != nil {
		return protocol.Request{}, err
	}
	model, maxTokens, reasoningEffort := a.sideQueryModelSettings()
	// Same tool schema as the main request on purpose: it is the difference
	// between a prefix that caches up to the last tool and one that caches only
	// the system block. Whether that actually hits is UNMEASURED — see
	// docs/plans/btw-implementation-2026-12-04.md.
	req := conversation.NewRequestFromAPIMessages(
		model,
		maxTokens,
		reasoningEffort,
		system,
		apiMessages,
		a.toolSchemasForContext(ctx, agentProfile),
	)
	req.Stream = true
	if sid := strings.TrimSpace(sessionID); sid != "" {
		req.PromptCacheKey = clampCacheKey(sid)
		req.PromptCacheRetention = protocol.CacheRetentionLong
	}
	return req, nil
}

// sideQueryModelSettings snapshots the fields the request needs under one lock
// so a concurrent model-profile switch cannot produce a mixed request.
func (a *Agent) sideQueryModelSettings() (model string, maxTokens int, reasoningEffort string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.TrimSpace(a.cfg.Model), a.cfg.MaxTokens, a.cfg.ReasoningEffort
}
