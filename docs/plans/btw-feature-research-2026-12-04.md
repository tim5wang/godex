# Coding Agent 的 btw（side question）设计调研与 Godex 适配方案

日期：2026-12-04 · 卡片 `t-1796384089331-2` · 范围：**只做调研与方案，不改任何实现代码**

---

## 0. 结论先行

业界已经把「btw」拆成了**两件本质不同的事**，并且各家都在同一个位置分裂：**轻量的"侧问"**（复用主上下文、无工具、单轮、不留痕，成本近乎为零）和**可持久的"侧会话"**（独立 thread、有工具、可多轮、留痕，成本等同一次新会话）。Claude Code 的 `/btw` 是前者，PandaCode 与 OpenClaw 把前者做成默认、把后者做成"升级"（`f` / Open as full thread），Cursor 的 side chat 直接就是后者。**没有一个产品把侧问做成 subagent，因为侧问的全部价值来自"不产生副作用 + 命中主对话的 prompt cache"，而 subagent 在结构上必然两样都破坏。**

对 Godex 的结论：**做方案 A（ephemeral side query，侧问走"旁路一次性模型调用"，完全绕开 turn 队列与事件日志）作为 MVP**，因为 Godex 有一个别家没有的硬约束——`session.tryAcquire()` 的单 run 锁使得**任何走 `SubmitAsync` 的消息在会话忙碌时都会被排进队列**（`internal/services/backend/turn.go:61-68`）。也就是说，如果 `/btw` 被实现成"发一条 turn"，它在最需要工作的场景（主任务正在跑）下**必然排队**，功能等于不存在。方案 A 之所以可行，是因为 Godex 已有一个成熟先例：`LLMSessionSummarizer` 就是"拿会话历史做一次额外模型调用、不开 turn"（`internal/core/compress/llm_session_summarizer.go:24-45`）。**不要复用 subagent 实现侧问**；subagent 是方案 A 的**升级路径**（把侧问 fork 成正式工作），不是它的实现方式。

---

## 1. 证据与核实状态

| # | 产品 | 来源 | 核实方式 | 状态 |
|---|---|---|---|---|
| 1 | Claude Code `/btw` | `https://code.claude.com/docs/en/interactive-mode`（§ Side questions with /btw，锚点 `#side-questions-with-btw`） | 抓取 `interactive-mode.md` 原文（英文 + 中文版交叉比对） | ✅ 已核实 |
| 2 | PandaCode `/btw` side threads | `https://github.com/aicodeking/pandacode` → `docs/btw.md` | 抓取 `raw.githubusercontent.com/.../main/docs/btw.md` 全文 | ✅ 已核实 |
| 3 | OpenClaw `/btw` + Side chat | `https://docs.openclaw.ai/tools/btw` | 抓取官方文档页全文 | ✅ 已核实 |
| 4 | Cursor side chats | 搜索命中的 canonical URL 为 `cursor.com/help/ai-features/side-chats` | **抓取被重定向到非官方镜像站（`docs.grok.com/...`），无法确认为 Cursor 官方文档** | ⚠️ **未核实，仅作参考** |

补充说明（诚实边界）：

- **关于 Cursor**：我能读到的 side chat 描述（parent history 作为 hidden reference context、`/side`、Shift+Cmd+S 发起、@-mention 回灌主线程、durable 子会话、局部可用）在结构上与 PandaCode 高度一致，但**由于来源不可确认，本文件不把它作为结论依据**，仅在对比矩阵中标注为"未核实"。若需要 Cursor 的权威结论，须由人工用浏览器打开官方帮助页确认。
- **关于 OpenAI Codex**：搜索中出现"ephemeral child threads / in progress"的说法，来源是 **Cursor 社区论坛的 feature request**（`forum.cursor.com/t/ephemeral-side-questions-...`），属用户提案而非官方设计文档，**不采纳为事实**。OpenClaw 文档中另有"Codex harness session 的 BTW 通过 fork Codex app-server thread 实现"的说明（见 §2.3），这是**第三方对 Codex 能力的集成描述**，可作旁证但不等同于 Codex 官方语义。
- 另有 `docs.openclaw.ai` 之外的两个第三方实现（`opencode-claude-code-plugin`、`dsh-command-btw` 插件）印证 Claude Code 的 `/btw` 是**原生 control protocol**（`side_question`），而不是"再发一条消息"。这与本方案 A 的判断一致，但属佐证，不进对比矩阵。

---

## 2. 各家设计（逐条，含行为差异）

### 2.1 Claude Code — `/btw` 单轮侧问（最克制的形态）

官方文档明确的六条契约：

| 属性 | 行为 |
|---|---|
| 上下文 | **完整继承**。能看到"你的消息、它的回复、它收集的工具结果"；**除了** Claude 正在书写中的那条回复之外的一切 |
| 工具 | **零工具**。侧问只能基于上下文里已有的内容回答，不能读文件、跑命令、搜索 |
| 轮次 | **单轮**。overlay 里没有后续回合；要继续就再发一个 `/btw` |
| 主任务 | **不打断**。Claude 正在处理回复时也能发；侧问独立运行 |
| 留痕 | **不留**。Q/A 永不进入对话历史；终端把 thread 放在内存里，退出即消失。后续侧问会重放**最近 20 条**交换，直到你 `x` 清除 |
| 成本 | 文档措辞是"当对话的 prompt cache 处于热状态时，附加问题只是答案本身之外的少量成本" |
| 升级路径 | 答案 overlay 上按 `f` → **fork 成后台 subagent**，继承父对话 + 这个 Q/A，从而获得完整工具访问；你留在原会话，在 prompt 下方的面板里观察/steer |

两个容易被忽略但很关键的细节：

1. **模型可能仍然"写出"工具调用**。文档显式说明：如果 Claude 无论如何把工具调用写成了文本，答案会以一条注释结尾，说明**没有执行任何操作**。这说明它的实现是"不派发 tool_use"，而非"物理上没有 tools 字段"——这正是 §5 里 Godex 的缓存取舍问题的参考答案。
2. **它对 subagent 会话记录也能 `/btw`**：打开某个 subagent 的 transcript 时，`/btw` 基于那个 transcript 回答而非主对话。文档还给了分工原则：**用 `/btw` 问"Claude 已经从本会话里知道了什么"；用 subagent 去"发现新东西"**。

### 2.2 PandaCode — `/btw` side threads（把"侧问"做成"独立但受控的 task"）

与 Claude Code 相反，PandaCode 选择了**重**的那一侧，但用工程手段保住了"不干扰主 run"：

- **入口与前提**：prompt 开头 `/btw <question>`；**agent 空闲或运行中都能用**；`/btw` **拒绝附件**。
- **核心承诺**：消息**永不进入主任务队列，也永不 steer 主 run**。
- **运行位置**：side thread 是**同一 project / harness / model / checkout 下的一个普通 task**，标题 `BTW: <question>`。worktree 里的 task 通过 `fork_session_at_message` 分叉获得 side thread（文档称这是"共享该 checkout 的唯一方式"），被复制的 transcript **隐藏在面板里**。
- **限制**：跑在另一台机器/云上的 task 不能开 side thread；bot 会话不能；**已归档/已完成的 task 可以**（"问已完成的工作而不重新打开它"）。
- **面板**：inspector 的 *By the way* tab（`src/inspector-tabs.ts` 里的 view `btw`，`src/btw-panel.ts`，样式 `src/btw.css`）。刻意"不重新实现"渲染：`main.ts` 通过 panel host 把主面板的 `turnRowsHtml()` / `paintStream()` / `messageActionsHtml` 按 session 参数化后传给它。状态为 *Working* / *Needs your input* / *Ready*，外加 *· main running*。每条最终答案有 *Insert into main*。
- **独立 composer（这是它最重的部分）**：有自己的 model 选择器（`configure_session` / `set_reasoning_effort`）、权限模式（`update_session`）、审批栏（`taskApprovalsHtml()`）、队列（`queue_add`）。Enter 空闲时发送、工作中排队；**⌘/Ctrl+Enter 或 Steer 只 steer 它**；Stop 只停它。slash 命令走白名单 `SIDE_SAFE_SLASH`，会作用于"当前打开 thread"的命令（`/pwd`、`/diff`、`/copy`）被拒绝并提示"Open the side thread as a full thread to use /x"。
- **主线程引用机制**：每条 side-thread 消息（含排队 follow-up）都携带一个 `Main thread context:` block（`mainContext()` in `src/btw.ts`）——主线程标题/状态 + side thread **还没看过的**主线程 user/agent 消息 + 正在进行中的回复，**上限 24 KB，保留最新文本**，并声明截断了多少。
- **链接关系**：`localStorage['pandacode.btw']` 映射 main task → `{ sideId, seenId, hiddenThrough? }`；删除/归档的 side thread 不被复用（取消归档会恢复）。

**取舍解读**：PandaCode 用"独立 task + 24KB 主上下文快照"来换取"可多轮、可有工具、可持久"，代价是**放弃了对主对话 prompt cache 的复用**（新 task、新 session、独立 messages），且必须自己维护 `seenId` 这类增量水位。它清楚地展示了这条路的全部复杂度成本。

### 2.3 OpenClaw — 双契约（与 Godex 最同构的参照）

OpenClaw 是**多入口网关**（TUI、Telegram / WhatsApp / Discord、Control UI Web），因此它的设计几乎是为 Godex 量身定制的参考：

- 文档开篇即声明：`/btw`（别名 `/side`）"modeled after Claude Code's `/btw`，**adapted to OpenClaw's Gateway and multi-channel architecture**"。
- **两套契约刻意分离**：
  - **BTW** = 在**会话真实模型**上的**一次性**问题，保留 harness 行为，服务**渠道入口**（WhatsApp/Telegram/Discord）、TUI、`tui --local`；"TUI stays on BTW by design"。
  - **Side chat** = 面向 Control UI 类客户端的**持久只读 RPC thread**；首个问题才惰性准备有界可见上下文；history 临时失败仍可重试，**不会退化成跑一个空 session**。"Channels cannot use Side chat because they do not have an RPC connection."
- **四步语义**：① 快照当前会话（**含 in-flight 主 run 的 prompt**）作为背景上下文；② 跑一次**独立的、一次性的** side query，明确要求模型**只回答侧问、不恢复也不 steer 主任务**；③ 以 **live side result** 投递，而**不是**普通 assistant 消息；④ Q/A **绝不写入** session history 或 `chat.history`。
- **投递模型（关键工程点）**：正常聊天用 Gateway `chat` 事件，**detached BTW 用独立的 `chat.side_result` 事件**，这样"客户端不会把它误认成常规对话历史"。且 `chat.history` 不重放它 → 刷新后消失。
- **分 surface 行为表**：TUI = 内联渲染、视觉上与普通回复有别、Enter/Esc 关闭；外部渠道 = **一条明确标注的一次性回复**（"Telegram/WhatsApp/Discord 没有本地临时 overlay"）；Control UI = 路由到 Side chat 只读 thread（**每人私有**、从 Gateway 内存 rehydrate、失败的问题保留可 Retry）。
- **按 harness 分叉**：Codex harness 会话下，BTW **不**走独立 provider call，而是把 Codex app-server thread **fork 成 ephemeral child thread**，保留父线程的审批策略、sandbox、原生工具面；并注入**boundary prompt**，告诉模型"边界之前全是继承来的参考上下文、不是活指令，只有边界之后的消息才是 live"。
- **工具权限按路径分化**：CLI runtime 别名 → 一次性模式，**禁用工具打包与可复用 session 状态**，并加 no-resume/no-tools 标志；**符合条件**的 Codex 侧问**可以使用与主线程相同的 Gateway shell 工具**。→ 即"工具权限不是全局开关，是 per-harness 的事实"。
- **不做的事**：不创建 durable session、不继续未完成主任务、不把 Q/A 持久化进 transcript、**detached 结果不跨 reload 存活**（Side chat 可 rehydrate 内存 thread，但会被 session reset / Gateway restart / idle 超时清除）。
- 还有 **highlight → Ask in side chat** 的选择区右键入口，语义仍遵循普通 `/btw`。

**取舍解读**：OpenClaw 给 Godex 的最大启示不是"怎么调模型"，而是**"多入口下必须有一个 surface 无关的后端契约 + 每 surface 的降级策略 + 一个与主对话事件流物理隔离的投递事件类型"**。它的 `chat.side_result` 就是本方案 `EventSideQueryResult` 的原型。

### 2.4 Cursor side chats（未核实，仅供参考）

抓取被重定向到非官方镜像站，**不作为结论依据**。搜索摘要中描述的能力集为：`/side` 打开、父对话历史作为 **hidden reference context**（不渲染进 side chat transcript）、focus 在 reading/searching/answering、durable 子会话可多轮、@-mention 把 side chat 上下文拉回主线程、非 fork、不可嵌套、Cloud Agents 暂不支持。

**推断依据（若人工确认属实）**：它属于 §2.2 那一类"可持久侧会话"，而不是 §2.1 的侧问。这也符合 GUI 产品的必然选择——GUI 没有 TUI 的 overlay 心智模型，用户对"面板里能多轮"的期待天然更高。

---

## 3. 对比矩阵

| 维度 | Claude Code `/btw` | PandaCode `/btw` side threads | OpenClaw `/btw` | OpenClaw Side chat | Cursor side chats（未核实） | **Godex 现状** |
|---|---|---|---|---|---|---|
| **上下文继承** | 完整会话（除正在写的回复） | 独立 task + 主线程 `Main thread context:` 增量块（≤24KB，保留最新） | 会话快照（含 in-flight 主 run prompt） | 惰性准备的有界可见上下文 | 父历史作 hidden reference context | ❌ 无机制；只能靠 steer/follow-up 污染主历史 |
| **工具权限** | **无**（写出 tool_use 也只回注"未执行"） | **有**，独立权限模式 + 独立审批栏 | CLI runtime：禁用；Codex harness：可用主力 shell 工具 | 只读 | focus on reading/searching（默认偏只读） | 有（= 主 turn 全量工具），这正是问题 |
| **是否阻塞主任务** | 否（独立运行） | 否（消息永不入主队列、永不 steer 主 run） | 否（主 run 完全不动） | 否 | 否 | ⚠️ **会阻塞/排队**：`session.tryAcquire()` 忙则 `enqueueTurn`（`turn.go:61-68`） |
| **是否留痕** | **不留**（内存 thread，退出即失；重放最近 20 条） | **留**（是一个普通 task，出现在列表；transcript 复制隐藏） | **不留**（独立 `chat.side_result` 事件，不入 `chat.history`，刷新即失） | **轻度留**（内存 thread 可 rehydrate，reset/重启清除） | 留（durable 子会话，可 archive） | 全留（一切进 `events.jsonl` journal） |
| **能否 steer 主任务** | 不能（设计上就断开） | 不能（只 steer 自己） | 不能（明确指令"不 steer 主任务"） | 不能 | 不能（要通过 @-mention 显式回灌） | 能（`QueueModeSteering`，这正是要避免的默认行为） |
| **成本 / prompt cache** | 极低；文档措辞为"prompt cache 热时仅答案成本" | **不复用**（新 task/新 messages），用 24KB 快照替代 | 一次性调用；Codex 路径是 thread fork（继承前缀） | 只读 RPC thread | 未核实 | 复用度高但以**污染**为代价（主前缀被 Q/A 改写，后续 cache 断点后移） |
| **多轮** | 否（单轮；`f` 升级为 subagent） | 是 | 否 | 是（持久 thread） | 是 | 是（但即污染） |
| **升级路径** | `f` → fork subagent（完整工具） | Open as full thread | TUI inline / 渠道一次性回复 | — | @-mention 回灌 | 现有 subagent（过重） |
| **多入口处理** | 终端 overlay；VS Code 扩展改为**面板**（v2.1.227+），thread 跨 reload 保留 | 仅 inspector（桌面 UI） | **per-surface 降级**：TUI 内联、外部渠道"标注的一次性回复" | 仅 Control UI 类（需 RPC） | 仅本地，Cloud 不支持 | 四入口（Web/CLI/TUI/IM），**尚无任何 btw 语义** |

**矩阵读出的一句话**：所有产品在"上下文继承"上一致（都必须继承），分歧全在**"工具 + 留痕 + 持久化"三件事上做加法**；而 Godex 的特殊性是——它的默认路径（turn 队列）连"不阻塞"这一条都做不到，所以 **Godex 的第一性问题不是"要不要留痕"，而是"必须先绕开 turn 锁"**。

---

## 4. Godex 现有架构（实现落点的事实基础）

> 以下均为本次阅读代码所得（仅读，未运行、未修改）。未标"已核实"的行为性判断属于推断。

### 4.1 session / timeline（留痕的物理位置）

- 事件类型常量：`internal/domain/events/events.go:15-46`。已有 `user_message_accepted`、`assistant_text_delta`、`assistant_thinking_delta`、`model_request_completed`、`tool_call_started/finished`、`subagent_job_updated`、`message_injected`、`turn_completed`、`browser.view` 等。
- **留痕的唯一闸门**：`internal/domain/events/recorder.go:103-118` 的 `recordableEvent()` —— 一个只有两种例外的白名单：`turn_capabilities_changed` 不记录；其余全记录。⚠️ 判断留痕与否**只需改这一处**，这让"不留痕"在 Godex 里是一个**可审计的机制**，而不是散落的 if。
- 持久化路径：`internal/services/backend/backend.go:514-531` `persistentTimelineSink.Emit()` —— 先写内存 `Recorder`，再在 `RecordableEvent` 为真时 `session.journal.Add(event)`；其中 `assistant_thinking_delta` 被显式排除在 journal 之外（历史上 events.jsonl 曾涨到几十 MB）。落盘实现在 `internal/services/backend/session_timeline.go:68-92`（`appendSessionEventJournal` / `...Batch`）。
- 读取路径：`internal/services/backend/timeline.go:61-84`（`Timeline` 走内存 Recorder；`TimelinePage` 走全量 journal）+ `internal/services/timelineprojection/timeline.go:22-71`（`PageRequest` 带 `Types`/`Query`/`TurnID` 过滤、游标分页）。
- 实时 fanout：`internal/services/backend/session_subscribe.go:11/18/24/78/84`（`Subscribe`、`SubscribeReplay`、`AttachSink`、`AttachSessionSink`）—— 都挂在 `session.events` 这个 Broadcaster 上。
- 内存 Recorder 有界（默认 200，`recorder.go:19-31`），且会把同 turn 连续的 `assistant_text_delta` 合并（`recorder.go:31-56`）—— 侧问若复用同一 turnID 会产生合并/污染，**必须用独立标识**。

### 4.2 turn queue（btw 的真正障碍）

- `internal/services/backend/backend.go:337-361`：`QueueMode` 只有 `follow_up` 和 `steering`；`QueuedTurn`、`SubmitOptions{QueueMode}`。
- `internal/services/backend/turn.go:48-68`：`SubmitAsync` → `submitAsync`，**`if !ok := session.tryAcquire(); !ok { return s.enqueueTurn(...) }`**。源码注释写得很明确：*"Session is busy: every inbound message goes to the queue... Steering is explicit — the user picks the '_↑' button...; it is never done implicitly at submit time."*
- **这就是 btw 必须旁路的理由**：主任务运行时，任何 `SubmitAsync` 都会排队。若 `/btw` 走这条路，用户在最想提问的时刻得到的是"排队中"。
- 相关：`turn.go:106-128`（`enqueueTurn`）、`turn.go:174-230`（`injectActiveTurn`，含 `steeringFrame()` 把 steer 文本包装成"中断"语义）、`turn.go:299-305`（`normalizeQueueMode`）、`turn.go:778-856`（`runSink` + `DrainInjections` 把 drain 出来的 envelope 还原成 `protocol.Message`）。
- 既有"不新开 turn"的政策先例：`internal/services/backend/background_completion.go:22-66` —— **busy 时什么都不做**（等主 run 下一次请求自然拾取）、idle 时才开 follow-up turn、上一轮是 canceled/interrupted 时**不开 turn**（"would turn their interruption into a model request they never asked for"）。这条"按会话状态选通道"的判断法，正是侧问该复用的决策模型。
- HTTP 入口：`internal/runtime/httpapi/routes_turns.go:31-63`（`POST /sessions/{id}/messages`，透传 `queue_mode`）。

### 4.3 subagent（为什么它不能替代 btw）

- 规模与位置：`internal/agent/subagent_run.go`(903) / `subagent_store.go`(1178) / `subagent_tool.go`(835) / `subagent_merge.go`(544) / `subagent_policy.go`(435) / `subagent_events.go`(397) / `subagent_git.go`(213) / `subagent_views.go`(235)，backend 包装 `internal/services/backend/subagents.go`(96)。
- 能力面：`StartDurableSubagent`(`subagent_run.go:35`)、`...WithContext`(`:47`)、`startDurableSubagentWithContext`(`:47/47`)、`ResumeDurableSubagent`(`:233`)、`IterateDurableSubagentWithContext`(`:243`)、`ListDurableSubagents`(`:346`)、`CancelDurableSubagentWithContext`(`:373`)、`runSubagentJobAsync`(`:401`)、`runSubagentJob`(`:509`)。
- **结构差异的决定性一行**：`internal/agent/subagent_run.go:704` `subagentModelRequest(ctx, job, task, prompts conversation.PromptLayers, messages []protocol.Message)` —— subagent 的模型请求由**它自己的** `PromptLayers` + **它自己的** messages 组装，**不是**父会话那条 `[]protocol.Message` 的延续。后果：**父对话的 prompt cache 前缀在结构上无法命中**（也见 `internal/core/conversation/prompt.go:6-21` 的 `PromptLayers{Base,Skills,Extra}`）。
- 隔离手段已有：`subagent_run.go:855` `subagentReadOnlyIsolation()`、`:867` `subagentGitDirtyIsolation()`、`:776` `prepareSubagentWorkspace`（worktree）—— 说明"只读子作业"的开关是现成的。
- **留痕**：subagent 作业会向父会话 `session.events` 发 `EventSubagentJobUpdated`（`internal/domain/events/events.go:31`），而该类型在 `recordableEvent` 里**是**被记录的。→ 用 subagent 做侧问**必然在 timeline 留痕**，与 btw 的核心契约直接冲突。
- 还有一层：subagent 是 durable job（lease、heartbeat、max turns、timeout、可选 worktree、可 merge），并且在本仓库语境下常与 taskboard 卡片绑定。用它回答"这个变量叫什么名字"是**用起重机拧螺丝**。

### 4.4 work_context（要不要复用）

- 入口：`internal/services/backend/work_context.go:25`(`SetWorkContextOpener`)、`:39`(`WorkContexts`)、`:80`(`WorkContextDetail`)、`:148`(`DelegateWork`)、`:318`(`LinkWorkSession`)、`:386`(`OrganizeWorkContext`)、`:396`(`ProposeWorkMemory`)、`:463`(`CaptureWorkResult`)。包体在 `internal/core/workcontext/`（含 `recall_cache.go`）。

### 4.5 approval

- `internal/services/backend/backend.go:228`(`PendingApproval`)、`turn_completion.go:228`、`packages.go:266`、`taskboard_executor_observability.go:418-419`（`PendingApprovals` 计数）。
- `internal/agent/permission_facade.go:80-104`（`ApprovePendingPermission` / `DenyPendingPermission` / `CancelPendingPermission` / `reviewPermissionRequest`）、`internal/toolruntime/shell_approval.go`。
- 含义：**审批是与"当前会话 pending 队列"绑定的单一通道**。侧问若带工具，会把审批卡片混进主任务的审批栏（PandaCode 之所以要为 side thread 造独立审批栏，正是这个原因）。→ **侧问无工具 = 顺带解决了审批隔离问题**。

### 4.6 prompt cache 与模型调用

- 请求契约：`internal/contracts/protocol/protocol.go:188-216`（`PromptCacheKey`、`PromptCacheRetention`、`RuntimeTail`、`AnthropicNative`）。
- Anthropic 侧 `cache_control` 打点：`internal/core/conversation/client.go:738-796` —— **system block**（仅 `AnthropicNative`）、**最后一个 tool**、**最后一条 message 的最后一个 text block**；TTL 由 `cacheControlValue(req.PromptCacheRetention)` 决定（`short`/空 → `ephemeral`，`24h` → 带 ttl）。
- 统计：`internal/agent/cache_stats.go`、`internal/core/conversation/cache_usage_test.go`、`responses_cache.go`（OpenAI Responses 回放）。
- 上下文构建：`internal/agent/context.go:49` `buildContext`、`internal/agent/context_sources.go`（attribution，capture-only，见 `protocol.go:204`）。
- **一次性调用先例（MVP 的直接模板）**：`internal/core/turnloop/caller.go:10-18` 的 `Caller{ Call(ctx, protocol.Request) (*protocol.Response, error) }` / `StreamCaller`；`internal/core/compress/llm_session_summarizer.go:24-45` 的 `LLMSessionSummarizer{caller, model, maxTokens, ...}` + `SummarizeSession(ctx, req)`（`req.History`）——**"拿历史做一次额外模型调用、完全不开 turn"这件事在本仓库已经跑在生产路径上了**（用于 compaction）。

### 4.7 前端与多入口

- `/chat` 前端：`ui/web/src/features/chat/`（`ChatPage.tsx`、`ChatPageView.tsx`、`useChatSessionState.tsx`、`useChatPageViewModel.ts`、`chatSubmission.ts`、`sessionDriver.ts`、`panels/InspectorTabs.tsx`、`panels/ApprovalPanels.tsx`、`panels/TimelinePanels.tsx`、`panels/SubagentTimeline.tsx`）。
- **提交边界**：`ui/web/src/features/chat/chatSubmission.ts:33-40` —— `if (text.startsWith("/")) await runSlashCommand(text)`。→ `/btw` 天然落在 slash 路径上；但注意 `executeCommand` 是**同步 HTTP**，一个同步的模型调用会挂住请求，所以必须"立即返回 + 异步推送"。
- **控制面抽象已存在**：`ui/web/src/features/chat/sessionDriver.ts:1-20` 的 `ChatSessionDriver`，带 `capabilities: { attachments, queue, steer, interrupt, approvals }`，`godexSessionDriver` 全为 true、另有 `codex` 源。→ 侧问应当作为**一个新增 capability + 一个独立的 submit 通道**接进去，而不是塞进 `submit`。
- slash 命令注册表：`internal/services/commands/commands.go:71-140` `AvailableMetadata()`（CLI/TUI/Web/ACP 共用的单一清单）；`Result` 里已有 `Output` / `ArtifactPath` / `DispatchedTurnID` / `DispatchedJobID` 等**四种返回形态**——侧问需要第 5 种"异步侧问 ID"。分发：`internal/services/backend/commands.go:13`(`ExecuteCommand`)、`:239`(`wireSlashCommandHandlers`)。
- 多入口事实：`internal/domain/message/envelope.go:18-21`（`EnvelopeSource`，含 `background`/`gateway`）；TUI 直接复用 backend（`internal/tui/mintui/backend_adapter.go:41` 透传 `QueueMode`）；IM 走 `internal/runtime/httpapi` 的 gateway。
- **现状核实**：`grep -rni "\bbtw\b|side_question|side-chat|side_thread" internal ui docs` → **0 命中**。Godex 目前**完全没有** btw 相关代码。

---

## 5. btw 与现有 subagent 的区别（为什么不能直接用 subagent 代替）

| # | 维度 | subagent | 侧问（btw）该有的样子 | 结论 |
|---|---|---|---|---|
| 1 | **意图** | "去发现新东西"（Claude Code 官方分工原话） | "回答已经从本会话里知道的东西" | 侧问的本质是**检索/复述**，不是**探索**。用 agent 探索即答非所问 |
| 2 | **模型请求前缀** | 自有 `PromptLayers` + 自有 messages（`subagent_run.go:704`） | 必须**原样延续**父会话 messages，否则 cache 归零 | 结构性冲突，非参数可调 |
| 3 | **工具** | 全量 + worktree + 可写（`subagent_git.go`） | **零工具** | 有工具就会产生写副作用与审批插入（§4.5） |
| 4 | **留痕** | 必然发 `subagent_job_updated`（被记录） | 不留痕 | 与契约正面冲突 |
| 5 | **延迟/成本** | 一个完整 agent loop（多轮、可 max turns/timeout） | **一次**模型往返 | 数量级差异 |
| 6 | **并发语义** | durable job，有 lease/heartbeat/并发上限 | 与主 run 并行的**旁路请求**，无作业状态 | 引入 job 状态即引入无谓的失败模式 |
| 7 | **生命周期** | 持久、可 resume/iterate/merge | 一次性，答完即弃 | 侧问不需要"断点续跑" |
| 8 | **正确用法** | **侧问的升级目标**：侧问发现"这需要真读文件"→ fork 成 subagent | — | 二者是**流水线上下游**，不是替代关系 |

> 一句话：**subagent 是"派一个人去做事"，btw 是"问站在旁边的那个人一句"。** Godex 已经有前者，缺的是后者。

---

## 6. 三个可行方案

### 方案 A（推荐）— Ephemeral side query：旁路一次性模型调用，不进 turn、不进 journal

**核心思路**：完全绕开 turn 机制与 `persistentTimelineSink`，用 `conversation.Caller` 做一次"只读、无工具、单轮"的模型调用，结果走**独立事件类型**实时投递，且该类型在 `recordableEvent` 中返回 `false`。

**实现落点（具体文件/模块）**

| 层 | 落点 | 动作 |
|---|---|---|
| 命令注册 | `internal/services/commands/commands.go:71-140` `AvailableMetadata()` | 新增 `{Name:"btw", Description:"ask about the current session without adding it to history", InputHint:"<question>"}` |
| `Result` 形态 | `internal/services/commands/commands.go:33-49` | 新增 `SideQueryID string`（第 5 种返回形态；**不要**用 `DispatchedTurnID`） |
| 后端主体 | **新增** `internal/services/backend/side_query.go` | `func (s *Service) SubmitSideQuery(ctx, sessionID, question string, opts SideQueryOptions) (SideQueryResult, error)`：① 取会话快照（`session.agent.GetMessages()` 只读副本 + `PromptLayers`）；② 组装 `protocol.Request`（**无 tools、无 tool_choice、`Stream:true`、沿用 `PromptCacheKey`**）；③ 加边界指令（照抄 OpenClaw 的 boundary prompt 思路：区别"继承来的参考上下文"与"活的指令"，并要求"只回答此问题，不恢复也不 steer 主任务"）；④ 异步 goroutine 调 `Caller.Stream`，把 delta 作为侧问事件发出；⑤ **绝不** `session.tryAcquire()`、**绝不** `enqueueTurn` |
| 事件类型 | `internal/domain/events/events.go:15-46` | 新增 `EventSideQueryStarted` / `EventSideQueryDelta` / `EventSideQueryCompleted` / `EventSideQueryFailed` |
| **留痕闸门** | `internal/domain/events/recorder.go:103-118` `recordableEvent()` | 上述 4 个类型 `return false` → `persistentTimelineSink`（`backend.go:514-531`）既不写 journal 也不写 Recorder |
| 投递 | `internal/services/backend/session_subscribe.go:11/78` | 复用现有 `session.events` Broadcaster；Web 走已有 SSE/WS，TUI 走已有 adapter。**不需要新通道** |
| HTTP | **新增** `internal/runtime/httpapi/routes_side_query.go` | `POST /sessions/{id}/side-query` + `GET /sessions/{id}/side-query/{sqID}`（重连补拉，对应 OpenClaw 的 Retry）。**不要**复用 `routes_turns.go` 的 messages 路由（语义不同：不发 turn） |
| 前端 | `ui/web/src/features/chat/sessionDriver.ts:1-20` | `capabilities` 新增 `sideQuery: boolean`；新增独立 `submitSideQuestion()`，**不**走 `submit`/`chatSubmission.ts:33` 的 slash 分支（那条路是同步的，会挂住 HTTP） |
| 前端 UI | **新增** `ui/web/src/features/chat/panels/SideQuestionPanel.tsx`；挂载点 `panels/InspectorTabs.tsx` | 悬浮/可折叠面板，视觉上与主回复区分；**不写入** timeline 列表（`panels/TimelinePanels.tsx` 不接这个事件类型） |
| IM/CLI 降级 | `internal/runtime/httpapi`（gateway 出口）+ TUI adapter | 照 OpenClaw 的 per-surface 表：TUI 内联并标注；IM 无 ephemeral 通道 → 发**一条明确标注的一次性回复**（前缀如 `[侧问]`），且不写入会话历史 |

**与 subagent 的关系**：**平行，不重叠**。方案 A 不能用 subagent 的代码路径（§5 的 1–8 条），但可以复用它的**升级出口**：侧问答案若需要真实工具访问，提供"转为 subagent/完整会话"（对应 Claude Code 的 `f`、PandaCode 的 *Open as full thread*）。

**对 timeline 的影响**：**零**。这是本方案的关键卖点，且**只需在 `recordableEvent()` 一处返回 false 即可保证**（可写单元测试：`TestSideQueryEventsAreNotRecordable`）。附带好处：不污染 `/context`（`internal/services/backend/timeline.go:24` `Compactions` 读 journal + messages）、不污染 compaction 输入、不污染下次模型请求的 messages。

**对 prompt cache 的影响（必须诚实指出的坑）**：`client.go:781-795` 把 `cache_control` 打在**最后一条 message 的最后一个 text block** 上，而 `client.go:764-779` 把**最后一个 tool** 也打了点。因此：
- 若侧问请求**剔除 tools** → 与主请求的公共前缀**只到 system block**（`client.go:750-762`），命中率显著低于"整个对话前缀"。**这与 Claude Code 宣称的"仅答案成本"存在结构性差距**。
- 若侧问请求**保留同一份 tools schema 但禁止派发 tool_use**（即照 Claude Code 的做法：模型写出工具调用也只回注"未执行"）→ 前缀可对齐到"最后一个 tool"，命中率大幅提升，代价是多花 tools schema 的输入 token 且需要**显式的"不执行"兜底**。
- **MVP 建议：保留 tools schema 对齐缓存 + 硬禁止派发 + 若模型返回 tool_use 则回注"（此项未执行）"**。此结论需实测验证（对照 `cache_stats.go` 的命中率）。

**风险**：① 缓存收益不达预期（上述）；② 无持久化 → reload 即失，需要 IM/手表等无状态入口的降级策略；③ 主 run 运行中快照 messages 可能与主 run 实际发送的前缀**不完全一致**（主 run 的 `RuntimeTail` 会变，见 `protocol.go:198-203`），需要明确"以提交时刻的快照为准"；④ 并发多侧问需要按 session 限流；⑤ 无工具 → 用户会问"那你去读一下啊"，必须有清晰的"升级为 subagent/完整会话"出口。

---

### 方案 B — 从现有 session fork 出"侧会话"（durable side thread）

**核心思路**：复用已有的会话 fork 能力造独立子会话，`kind=btw`，不进会话列表，有自己的 timeline，可多轮、可有工具。

**实现落点**

- 已有基础：`internal/services/backend/backend.go:363-370` `ForkRequest{TurnID, MessageIndex, Title}` —— **linked session fork 已存在**，这是天然的落点。
- 新增：`internal/services/backend/side_thread.go`（`CreateSideThread` / `ListSideThreads` / `ArchiveSideThread`）、`internal/sessionstore` 侧增加 `kind` 字段与"默认列表过滤"。
- 增量上下文：把 PandaCode 的 `mainContext()` 思路移植——`Main thread context:` 块（≤24KB，保留最新，声明截断），需要一份 `seenId` 水位（放 session metadata，别学 PandaCode 放 `localStorage`，因为 Godex 是多入口，浏览器不是唯一客户端）。
- 前端：独立 tab/面板 + **独立 composer 的模型/权限/审批/队列**——这正是 PandaCode 付出巨大复杂度的部分（它的 `SIDE_SAFE_SLASH` 白名单、`btwDraftTask()` 草稿、`actionTask()` 参数化都是为这件事还债）。
- `/btw` 变成"两次点击"：先建侧会话再发问，或首条 `/btw` 隐式建。

**与 subagent 的关系**：**最接近可复用**。若实现，应把 subagent 的 durable store（`internal/agent/subagent_store.go`）与只读隔离（`subagent_run.go:855`）作为底座，而不是再写一套 job 系统。

**对 timeline 的影响**：父会话**干净**（侧会话有自己的 timeline），但会新增一个**持久会话对象**，需要处理：会话列表过滤、`/resume` 是否可见、work_context 是否关联、`ListSubagents`/`TaskCenterPanel` 是否要展示。

**对 prompt cache 的影响**：fork 复制了相同的 messages 前缀，**理论上可命中**（比方案 A 更完整），但一旦侧会话多轮演进就立刻失配；且每个侧会话都会**独立持有**一份全量前缀的存储成本。

**风险**：复杂度高（独立 composer / 独立审批 / 独立队列 / slash 白名单 / 归档语义 / 增量水位），且与 Godex 的 work_context + taskboard 语义冲突——一个"侧会话"要不要关联桌面？要不要建卡？每个问题都会引出新决策。**不建议作为第一版。**

---

### 方案 C — 复用 subagent，加一个 `btw` agent 模板（最小代码量）

**核心思路**：不做新机制，注册一个 `btw` 类型 subagent：`maxTurns=1`、`writeScope` 为空、复用 `subagentReadOnlyIsolation()`、无 worktree。

**实现落点**：`internal/agent/subagent_policy.go`（新增类型策略）+ `subagent_run.go:855`（复用只读隔离）+ `internal/services/commands/commands.go:71` 注册命令 → 返回 `DispatchedJobID`（这个 `Result` 字段已存在，见 `commands.go:33-49`）。

**优点**：**一天可验证**。无需新事件类型、新 HTTP 路由、新前端面板——`panels/SubagentTimeline.tsx` 已经能显示。

**缺点（也就是为什么只当 spike）**：

1. **必然留痕**：`subagent_job_updated` 被 `recordableEvent` 记录 → 污染 journal、`/context`、后续请求上下文，**正是 btw 要消除的问题**。
2. **cache 归零**：`subagent_run.go:704` 用自有 `PromptLayers` + 自有 messages。
3. **成本与延迟**：仍是 job（lease/heartbeat/并发上限），回答"这个变量叫什么"要付一套作业系统的开销。
4. **语义误导**：用户会在 subagent 列表/任务中心里看到一堆 `BTW:` 作业。

**结论**：**可选的 1 天需求验证 spike**，不是产品形态。若做，必须在文档和 UI 上明说"这是临时实现，会留痕"。

---

## 7. 推荐方案与理由

**推荐方案 A（ephemeral side query）作为 MVP，并以方案 B 作为后续升级路径；方案 C 只在需要"1 天内验伪需求"时作为 spike 使用。**

**为什么是 A**：

1. **它直接命中 Godex 的结构性障碍**。Godex 的默认路径是 turn 队列（`turn.go:61-68`），任何"再发一条消息"的实现都会在主任务运行时排队——也就是说，**方案 A 之外的所有实现，在最关键的场景下都是失效的**。
2. **它有本仓库的生产级先例**。`LLMSessionSummarizer`（`llm_session_summarizer.go:24-45`）已经在做"读历史 → 一次 Caller 调用 → 不产生 turn"，`background_completion.go:22-66` 已经在做"按会话状态选通道"。方案 A 是这两条既有模式的组合，**不是新范式**。
3. **"不留痕"在 Godex 里是一行代码的事，也是可测的事**。`recordableEvent()`（`recorder.go:103-118`）是唯一闸门，一个单元测试就能锁死契约。
4. **它顺带解决了审批隔离**。无工具 ⇒ 不触碰 `permission_facade.go` 与 `PendingApproval` 队列。
5. **它把复杂性留在了正确的地方**。方案 B 的复杂度（独立 composer / 审批 / 队列 / slash 白名单 / 增量水位）在 PandaCode 的文档里占了整整一节，Godex 没有必要在第一版承担它。

### 7.1 MVP 最小可行范围

**做**：

1. 一个命令：`/btw <question>`，进 `commands.AvailableMetadata()`（`commands.go:71-140`）。
2. 一个后端入口：`Service.SubmitSideQuery`（新文件 `internal/services/backend/side_query.go`），**无工具、单轮、只读、不取 turn 锁**。
3. 四个事件类型 + 在 `recordableEvent()` 返回 false（`events.go:15-46`、`recorder.go:103-118`）。
4. 一个 HTTP 路由（新文件 `routes_side_query.go`）+ 一个查询接口（重连补拉）。
5. 一个 Web 面板（`panels/SideQuestionPanel.tsx`）+ `sessionDriver.ts` 增加 `sideQuery` capability。
6. 两个 surface 的降级：TUI 内联标注；IM 一次性标注回复且不入历史。
7. 三条守卫测试：`TestSideQueryEventsAreNotRecordable`、`TestSideQueryDoesNotAcquireTurnLock`（并发主 run 时不排队、不阻塞主 run 提交）、`TestSideQueryEmitsNoToolCalls`（模型写出 tool_use 时只回注"未执行"）。
8. 一个真实场景验收：主 run 正在跑长任务时发 `/btw`，答案必须**立即**返回、主 run 的 timeline **不新增**任何 Q/A 条目、且下一次主请求的 messages **不含** Q/A。

**不做（明确排除）**：

- ❌ 多轮侧会话、侧会话持久化、侧会话出现在会话列表 —— 留给方案 B。
- ❌ 侧问携带附件（PandaCode 与 Claude Code 都拒绝，Godex 也无必要）。
- ❌ 侧问对远端/云节点（node）上的会话生效 —— 与 PandaCode 的限制同理。
- ❌ 侧问 steer 主任务、写入 `work_context`、建 taskboard 卡、写 memory/notes。**侧问的定义就是"不产生持久副作用"**。
- ❌ 移动端/手表端专门 UI（先降级为一次性回复）。
- ❌ 侧问使用独立模型/独立 provider 选择器（PandaCode 有，但 MVP 不需要）。
- ❌ 让侧问加入 compaction 输入或 `/context` 统计。

### 7.2 关于两个必答问题的明确立场

- **是否复用 work_context？**
  - **读：是，且免费**。侧问复用父会话的上下文构建（`context.go:49` `buildContext`），work_context brief 若已进主 prompt 就自然进侧问，无需额外代码。
  - **写：绝对不**。`ProposeWorkMemory`(`work_context.go:396`)、`CaptureWorkResult`(`:463`)、`LinkWorkSession`(`:318`) 全部不参与。理由：侧问是一次性的、可能说错的、可能半途而废的**临时疑问**；写进 work_context 会破坏 leader 的 checkpoint 语义，且与 §7.1 的"不留痕"契约矛盾。若用户想让侧问结论进入工作记忆，**必须通过显式的"升级为完整会话/subagent"**（方案 B），由那条路径承担持久化责任。
- **是否要写 timeline？**
  - **不进 durable journal，不进内存 Recorder**。只走 `session.events` Broadcaster 的实时链路。理由有三：① `/context` 与 compaction 读的就是 journal（`timeline.go:24`、`timelineprojection`），写进去会污染主上下文；② 重连 replay（`session_subscribe.go:18` `SubscribeReplay`）会把已关闭的侧问重放给新客户端，造成"幽灵上下文"；③ 内存 Recorder 会把同 turn 的 delta 合并（`recorder.go:31-56`），侧问混入同一 turn 会与主 run 的流式文本交错，导致前端渲染错乱（这也是 `subagent_run.go` 需要独立 `target subagentEventTarget` 的原因）。
  - **需要一个 `sq_id` 独立标识**（不要复用 turnID）。若需要审计，写独立的 side-query store（对标 PandaCode 的 `localStorage['pandacode.btw']` / OpenClaw 的内存 RPC thread），**永不**写 `events.jsonl`。

---

## 8. Godex 与对比产品的结构差异（为什么不能照搬）

| # | 差异 | 对比产品的情况 | Godex 的情况 | 对设计的强制影响 |
|---|---|---|---|---|
| 1 | **多入口（Web / CLI / TUI / IM / 手表）** | Claude Code = 单一终端（VS Code 扩展只是**另一个**单一界面）；PandaCode = 单一桌面 inspector；OpenClaw 与 Godex 最像 | Web（`ui/web/src/features/chat/`）、CLI、TUI（`internal/tui/mintui`）、IM/手表（`internal/runtime/httpapi` gateway，`EnvelopeSource` 见 `envelope.go:18-21`） | **不能有"一个 overlay"的心智模型**。必须"一个后端契约 + 每 surface 降级"，即 OpenClaw 的 `chat.side_result` + per-surface 表。IM 无 ephemeral 通道 → 只能用"标注的一次性回复"且不入历史 |
| 2 | **单 run 锁 + 显式队列** | Claude Code 无 per-session 锁，侧问可与主 turn 并发；PandaCode 用"独立 task"绕开 | `session.tryAcquire()`（`turn.go:63`）：忙则**一切**入队；steering 必须显式 `_↑` | **`/btw` 必须完全不走 `SubmitAsync`**。这是 Godex 独有的第一性问题，照搬"发一条消息"的实现必失败 |
| 3 | **durable timeline 是模型上下文的一部分** | 各家的侧问只影响 UI，不影响模型 | `events.jsonl` journal 参与 `/context`、compaction、replay（`timeline.go:24`、`session_timeline.go:68`） | **"留痕"在 Godex 里是有语义后果的**：写进 journal 会改变模型下一次看到的东西。因此必须用 `recordableEvent()` 硬隔离，不能只在 UI 层隐藏 |
| 4 | **已有 work_context（跨会话工作记忆）** | 对比产品都没有等价物（OpenClaw 有 Home agent 但语义不同） | `internal/core/workcontext/` + `work_context.go` 的 8 个入口 | 侧问**读**它（免费），**绝不写**它。否则一次临时疑问会污染 leader 的 checkpoint 与候选事实 |
| 5 | **已有成熟 subagent 体系** | Claude Code 也有 subagent（且侧问 `f` 能升级为它）；PandaCode 用 task | 6 个文件 ~4000 行 + backend 包装，durable job + worktree + merge | **侧问必须与 subagent 显式划界**（§5）。Godex 不缺"派活"，缺"问一句"；同时 subagent 是侧问的**升级出口**，不是实现手段 |
| 6 | **taskboard / 桌面协作语义** | 无 | 会话常与卡片、桌面、delegation 绑定（`work_context_delegation_*`、`taskboard_executor_*`） | 侧问**不得**建卡、不得改卡片状态、不得触发 delegation。这条要在实现里写成注释 + 测试，否则很容易"顺手"违反 |
| 7 | **prompt cache 是分段打点且与 tools 耦合** | Claude Code 可实现"仅答案成本"（同一 harness 前缀） | `cache_control` 打在 system / 最后 tool / 最后 message（`client.go:750-795`） | 剔除 tools 会**截断**可命中前缀到 system。必须显式决策"保 tools 对齐缓存"还是"剔 tools 省钱但低命中"（§6 方案 A 的坑） |

---

## 9. 未验证事项与后续动作

**本次已验证**：三个产品的官方文档原文（§2.1/2.2/2.3）；Godex 全部落点代码的**存在性与行号**（仅阅读，未运行任何测试，未执行 git 写操作，未修改 `internal/**` 与 `ui/**`）。

**未验证 / 需人工或后续确认**：

1. **Cursor side chats**：抓取被重定向到非官方镜像，**无法确认**。需人工用浏览器打开官方帮助页核实后才可写入对外文档。
2. **OpenAI Codex 的 ephemeral child thread**：仅见于社区 feature request 与第三方集成文档，**无官方来源**。
3. **`Service` 如何拿到带正确 provider/model 的 `conversation.Caller`**：`Service` 持有 `cfg *config.Config` 与 `shared *agent.SharedDependencies`（`backend.go` 内 Service 定义），`LLMSessionSummarizer` 是从 agent 侧注入 caller 的；后端直连 caller 的具体取法**未逐一追读**，实现前需确认（这是方案 A 的第一个待验证点）。
4. **缓存命中率的真实收益**：需要在实现后用 `internal/agent/cache_stats.go` 的口径实测"剔除 tools vs 保留 tools"两种请求形态，才能验证 §6 的建议。**本文件不对收益做任何数字承诺。**
5. **IM 渠道（飞书/微信）是否能渲染"标注的一次性回复"**：需查具体 gateway 出口的渲染能力，属实现期验证。

**建议的下一步**：

- 若要推进，先做**方案 A 的 spike（不接线，只跑通"快照 messages + 一次 Caller 调用 + 非记录事件"）**，用真实会话验证缓存命中与延迟。
- 同时用**方案 C 做 1 天需求验证**（能立刻看到"用户到底会不会用 `/btw`"），但须在 UI 上标注"临时实现，会留痕"。
- 需求确认后，再决定是否投入方案 B。

---

## 附录：一句话记忆点

| 问题 | 答案 |
|---|---|
| 业界怎么做？ | 两条路：**轻侧问**（Claude Code / OpenClaw BTW：无工具、单轮、不留痕、靠 cache 便宜）与**重侧会话**（PandaCode / Cursor：独立 thread、有工具、多轮、留痕）。PandaCode 与 Claude Code 都提供"侧问 → 升级为完整会话/subagent"的按钮 |
| Godex 该怎么做？ | 做**轻侧问**，且**必须旁路 turn 锁与 journal**；用 `recordableEvent()` 一处返回 false 实现"不留痕"，用 `LLMSessionSummarizer` 的模式实现"一次调用不开 turn" |
| 最容易被忽略的坑？ | Godex 的 `cache_control` 打在**最后一个 tool** 上；剔除 tools 会把可命中前缀截断到 system，所以"复用 cache"不是免费的，必须实测 |
| 为什么不用 subagent？ | subagent 自有 PromptLayers + 自有 messages（`subagent_run.go:704`）⇒ cache 归零；必发 `subagent_job_updated` ⇒ 必然留痕。两条都与侧问的定义相反 |
| 要不要写 work_context？ | **读可以（免费），写绝对不行** |
| 要不要写 timeline？ | **不写 durable journal**，只走实时 Broadcaster |
