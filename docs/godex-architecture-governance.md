# GoDex 架构治理与演进计划

> 状态：Planned（架构与实施计划，待按任务逐步落地）
> 基线：2026-11-22，GoDex `8d7d640ebfb7d81f77e48407500553423be426d1`，gmem `34d58e44a9dec234cc944ab28df6e619d73c8cfd`
> 实施入口：[任务拆解与验收](./godex-architecture-governance-backlog.md)

GoDex 继续以 Go 单二进制提供完整 Agent 系统。近期优先收敛会话、能力、授权和交付四条契约，在现有工作桌面跑通一次 Agent 自助配置与交付，然后沿同一套契约演进 gmem、跨节点执行和数字员工。每个里程碑都可以独立交付并保留兼容路径。节点可以在同一进程内承担所有角色，也可以按部署需要分别承担界面接入、会话归属、模型调用或工具执行。

## 1. 代码现状与判断

用户提供的分层图覆盖了产品、入口、网关、运行时、生态、Harness、Agent 基建与操作系统依赖。当前实现需要把其中三个关系单独建模。Chat、Taskboard 和工作桌面是共享运行时的产品视图，数字员工是跨会话持续运作的产品身份。ACP 既有 GoDex 作为 server 的入口，也有 GoDex 作为 client 的外部内核与工具。认证、审批和审计贯穿网关、应用服务与执行端。

| 分层图所指 | 当前已有的实现与证据 | 演进判断 |
| --- | --- | --- |
| Chat、Web、TUI、Wear、IM | `httpapi.go:277–288` 挂载 GoDex 会话、turn、WorkContext 路由和独立的 Codex connector。TUI 通过 `internal/tui/mintui/session.go` 的 Backend 接口和 `dispatchInput` 接入。Wear 有节点代理和设备 scope。IM 由 `internal/runtime/channels` 管理。 | GoDex 的会话可共享程度受入口身份和 locator 约束。统一访问需要显式授权的会话引用与订阅恢复。Codex 原生 thread 继续由 `codexnative.Service` 访问，以明确绑定接入交付。 |
| Gateway、跨节点、用户隔离 | `cmd/godex/main.go:320` 组装节点访问策略、节点注册、Relay。HTTP Principal、NodeAccess、中心本地执行能力、Wear scope 分别有真实路径和测试。Relay 已支持转发到节点。 | 现有转发是新增跨节点能力的承载点。会话 owner、接入节点、模型位置、工具位置须独立审计。延续已有租户分享策略和中心不持久化会话内容的约束。 [多租户授权矩阵](./multi-tenant-authorization-matrix.md) · [Node Mesh](./node-mesh-design.md) |
| ReAct、Session、Provider | `backend.Submit/SubmitAsync` 进入 `startUserTurnLocked` 与 `finishAgentTurnLocked`。后者调用 `Agent.RunWithOptions`，内建路径组装上下文、进入 `conversation.Run`，外部路径走 Harness。Session 已有 JSON/SQLite 接口、checkpoint、事件 journal 和 graph。模型分辨由 `core/llm.Registry` 及 `conversation.NewCallerForProfile` 承担。 | 将现有 turn 的生命周期、提交和回放语义固化成契约。Provider 路由与 transport 独立于本地模型配置。保留流式工具交互、重试、暂停恢复及老数据路径。 |
| Agent 模板、Kernel、生态 | `internal/agent/session_template.go:29` 实现模板的精确工具集和 engine。已配置 ACP Harness 支持模板固定和单轮请求。Skill、MCP、WASM 与插件已有接入点。未知模板 engine 当前回退到 GoDex，显式不可用请求在 turn 路径报错。 | 固化模板版本、内核选择优先级和能力握手。每种 Harness 明确权限、恢复和交付能力。浏览或使用一个模板的权限与修改其定义的权限分别判定。 [外部内核设计](./agent-template-agent-implementation-design.md) · [扩展运行时](./extension-runtime-user-guide.md) |
| 工具与渐进式披露 | `NewToolExchangeTool` 支持推荐、查询、启停 bundle。模型请求通过 `activeToolSchemas` 读取已激活工具 schema。WorkContext 绑定后暴露一个描述和动作分支都较大的 `work_context`。Taskboard 执行器另有直接激活 bundle 的路径。 | 借用 `tool_exchange` 做发现入口。权限、发现、激活、schema 投影与执行要分别建模。先把工作桌面架构读写做成一小组可测试的能力，再用同一机制扩展。 |
| 工作桌面、Taskboard、知识与交付 | WorkContext 已是 SQLite 持久化的工作主线，支持 lead/member/worker、计划、资源、checkpoint、知识、委派和事件下钻。Web Chat 嵌入 `WorkDesktopPanel`。架构读写已走专用 HTTP 路由与 `Store.SaveArchitecture`，现有 `work_context` 动作入口未接入它。Taskboard 执行器在第一轮前绑定 worker 会话。 | 修正索引中“仍为 UI 原型”的旧状态。WorkContext 拥有目标、参考资料和工作桌面，Taskboard 拥有卡片和人工验收，架构、图表、表单和说明文档有独立可回放的交付引用。 [工作桌面设计](./work-context-desktop-design.md) · [Taskboard](./taskboard-plugin-design.md) |
| 文档知识库 | `core/notes.Manager` 提供 Markdown Notes 管理。WorkContext 维护带来源的工作资源，`godex_docs` 提供产品自查。 | 链接原文、摘要和授权范围用现有资源引用表示，已审可复用知识进入 Memory。统一搜索可按需求接入这些来源。 [自查工具](./self-knowledge-design.md) |
| 多 Agent、Workflow、数字员工 | durable subagent、LongTask、FlowSession、Taskboard 和 cron 有各自入口。 `workerruntime.Runtime` 已定义 Dispatch/Resume/Cancel/Review/Merge，默认由 `Agent.WorkerRuntime` 接到本地 durable subagent。Taskboard 目前通过自己的执行器进入普通 Session，FlowSession 自己维护 lane 运行状态。 | 复用既有领域状态，先收敛履约证据、预算和取消/恢复，再试用跨节点 driver。数字员工首版将现有模板、工作桌面、任务、触发器和交付组装成产品身份。 [Workflow runtime](./workflow-runtime.md) · [架构 2.0](./architecture-v2-spec.md) |
| Memory | `core/memory.Manager` 管理 Markdown、索引、候选、注入及 Dream 等策略。桌面 fact 由 `core/workcontext` 写 SQLite 并召回。 `backend.configureSessionMemory` 在普通会话与桌面绑定之间组装不同读写边界。历史召回来自会话历史，仓库顶层 `memory/` 也有项目笔记。 | 收敛的是产品的长期记忆存储和召回引擎。候选审核、主线归属、显式分享和删除语义仍由 GoDex 定义。Session transcript、checkpoint、资源和任务保留各自的主记录。 [Memory 设计](./memory-design-principles.md) |
| 代码组织、开源与分发 | 现有约定为 `cmd + internal`，已有 import、Go 复杂度和 Web 文件长度门禁。按 Git 跟踪的非测试 Go 文件统计，`internal/agent` 92 文件约 3.28 万行，`services/backend` 60 文件约 1.89 万行，`runtime/httpapi` 70 文件约 2.14 万行。 `cmd/godex/main.go` 同时在组装 CLI、产品服务和 Serve。Vite Web 产物已嵌入 Go 二进制。 | 以职责和依赖约束为拆分标准。先切 turn、授权操作和交付各自的接口，再逐步搬动代码。先证明轻量外部 import，再考虑独立 Go module。用既有产物清单和冷路由预算约束分发。 [项目结构](./project-structure.md) · [技术债审计](./technical-debt-audit-2026-09-30.md) |

### 重点运行路径

1. **会话执行与恢复。** HTTP turn 路由及 Taskboard 等调用 `SubmitAsync`，同步入口使用 `Submit`，在 backend 处理身份、排队、注入、turn persistence 和结束状态。 `finishAgentTurnLocked` 同时处理模型运行、审批、记忆、产物、桌面反馈以及 journal 轮转。 `load.go` 负责 checkpoint、持久事件与增量 journal 合并。这里适合提取 turn 履约契约，拆分时用历史 fixture 防止事件或状态丢失。
2. **工具与上下文。** 模板解析激活 baseline，普通 bundle 可启停，桌面和 Taskboard 还有按场景的激活路径。 `agent/context.go:50` 已区分准稳定内容和动态尾部，`system_prompt_dynamic.go:85` 仍会把技能、环境、工具可用性和插件节纳入组装。 `cache_stats.go` 记录 usage。历史缓存调研的数值对应当时样本，当前应按模型、场景、是否换 schema、是否 compaction 重做对照。 [缓存分析](./cache-hitrate-analysis.md)
3. **产品交付。** 目前有文本流、assistant message complete、附件、工具事件和 `ui_card`。`work_context` 提示仍要求先完成工具调用。Web 的 `chatFeedUtils.ts` 已补上台账尾注的启发式识别和失败台账可见性，工作桌面浏览器测试覆盖典型正文和尾注场景。最终交付仍有场景和入口差异，Cron、Wear、IM、TUI 与 Web 应消费同一个带类型的交付结果，再按渠道决定展示密度。 [回复体验研究](./plans/agent-reply-ux-optimization.md)
4. **并行执行。** 单次桌面委派已有稳定 request ID、冻结引用和 worker 绑定。端到端仍跨 WorkContext、Taskboard 和会话发送。 `services/backend/work_context.go` 负责委派预留及卡片写入，`taskboard_executor.go` 负责冲突预检、模板和执行会话，`flow_session_runtime.go` 调度 FlowSession lane。跨边界故障要靠幂等恢复与状态可观测性治理，产品视图通过稳定关联 ID 找回证据。

### 验证范围

按 Verify 层核对主要链路。GoDex 图索引代际为 `2026-11-21T14:28:38Z`，gmem 为 `2026-11-21T20:29:08Z`。核对两库路径覆盖并读了关键实现。GoDex 检查的 59 个路径没有记录缺口，gmem 的 `docs/TD.md` 被索引排除，直接读取。图中的接口回调或同名符号以源码为准。Android/Wear 以 Go 网关和仓库客户端接入为观察范围，真机、生产跨节点行为和实际模型缓存均需要按任务实测。 [运行基线与首批门禁](./godex-architecture-governance-backlog.md#1-基线和执行方式)

## 2. 目标职责和依赖方向

```mermaid
flowchart TD
    U["Web · TUI · Wear · IM · CLI · ACP Server"] --> G["接入网关与身份解析"]
    G --> S["Session 与 Turn 应用服务"]
    G --> C["工作桌面 · Taskboard · 数字员工"]
    C --> S
    C --> J["委派与工作流协调"]
    J --> S
    S --> R["Harness 与 ReAct Loop"]
    S --> D["授权操作与交付契约"]
    R --> D
    R --> I["模型调用 · 工具执行 · 召回端口"]
    D --> I
    S --> P["Session 持久化与事件回放端口"]
    I --> L["本地或节点适配 · ACP · MCP · Skill · gmem"]
    P --> L
```

- **装配。** `cmd/godex` 保留 entrypoint，现有 `internal/app` 负责配置读取后装配进程角色、依赖、生命周期与关闭顺序。先迁移 Serve 的组装，并保留同进程模式和原有 flags。逐个把 HTTP/TUI/IM 调用收窄为应用用例。Web 继续按 `features/` 维护。
- **会话。** Session 应用服务持有会话、turn、事件序列和审批关联。对外 SessionRef 至少带不可变的 owner node 和 canonical session ID。tenant/owner 由可信身份和存储加载。保留各渠道的原有 locator 作为 alias，用显式绑定合并访问。接入身份、会话访问者、触发入口、交付目的地分别记录。
- **内核。** 保留 Harness 与内建 Go ReAct。按调用方定义最小 turn 输入、输出、生命周期和事件接口，逐步把 GoDex 配置、桌面、工具注册和 backend 实例留在装配侧。运行前记录生效的 template revision、engine、profile、policy revision。旧模板 fallback 有可观测原因，新显式选择在运行前报告不可用和差异。
- **产品。** WorkContext 记录工作主线、资料、架构、任务引用与验收后的知识流转。Taskboard 继续管理任务状态、卡片和验收。Workflow/LongTask 保持原有流程状态。产品服务通过会话和委派契约启动工作，以引用关联各自产物。
- **可复用 Go 包。** 先以标准库类型和小接口验证 ReAct 单轮、注入外部 Caller、工具注册与取消、fake 存储和事件消费。外部最小程序运行成功再固定公开目录与版本契约；单 Go module 可先发布。Web/渠道、SaaS 控制、宿主权限策略、gmem 或 SQLite 装配、Provider SDK 与可选重型工具留在宿主。公开包的 import 图和最小二进制在 CI 有检查。
- **代码边界。** `contracts/domain` 放稳定数据契约和规则，应用服务拥有用例和端口，平台和协议实现提供适配器。`core` 按实际职责逐个收敛。以现有 import 测试增加定向边界及少量已知例外，避免全仓改包名。每次删除桥接前先列出消费者、上一版持久化 fixture 和可回退版本。

### 代码拆分顺序

| 当前聚集位置 | 优先分离的职责 | 依赖约束 |
| --- | --- | --- |
| `cmd/godex/main.go` | CLI 启动与进程装配，先搬节点组件的构建和关闭逻辑 | `internal/app` 是装配方向的终点，领域包不引用它 |
| `services/backend/turn.go`、`load.go` | turn 协调、checkpoint/journal 读写、交付投影 | 保留 `backend.Service` 兼容门面。Session 数据由用例经 `sessionstore` 访问，投影依赖事件与摘要契约 |
| `agent/runtime.go`、`context.go` 和 `tool_registration.go` | Harness 驱动、上下文组装、工具投影与注册 | 把会话与产品策略从 ReAct 中抽到调用者。具体配置、权限、MCP/技能或桌面数据经适配注入 |
| `runtime/httpapi`、TUI 和 `runtime/channels` | 入口身份、协议映射、订阅与渠道展示 | 业务动作经应用服务执行。资源 ACL 与审计在该服务重新判定，serializers 只负责传输 |
| `core/workcontext`、`plugins/taskboard`、`backend` 多处产品接线 | 工作主线、任务履约、交付和调度之间的稳定引用 | 不从持久层反向打开会话或直接调用调度器。聚合读与写侧用例由应用层连接 |

## 3. 会话治理和能力披露

### 统一授权操作

为“用户允许 Agent 代办哪些 GoDex 操作”建立一条经过策略校验的服务路径。HTTP 用户界面、工具调用与计划触发共享动作契约和目标资源的授权判定，各入口分别解析 actor。初期只覆盖桌面存取和模板草稿，其他产品操作按任务接入。

每次执行由宿主验证以下条件的交集：用户或调度主体现有权限、资源和节点访问范围、Agent 角色上限、模板允许的能力、当前会话授权和动作审批要求。授权以 host 已证实资源和身份为输入。模型可以请求能力和提出变更，宿主产生 grant、进行撤销和决定审批。历史恢复、已组装请求、ACP 回调和远端重试都重新校验当前权限。无法将外部进程的执行约束映射到宿主时，先提供满足约束的只读或受限能力。

命令需要 actor、动作、资源引用、目标版本、幂等键、关联 turn/job。预览返回有界 diff 和审批要求。提交校验相同 actor、资源、参数摘要和版本，防止批准后目标变化。审计保留决策、原因码、前后 revision、产物引用与链路 ID，并对凭据和私有正文脱敏。Grant 撤销后阻止新调用，正在执行的动作按实际副作用能力走取消或人工处理。

用户可见能力逐项从 Web route、slash command、工具与权限检查登记，给每项记录读取、预览、提交和撤回适用性。覆盖所有可以委托的产品用例是长期验收目标。审批本人身份、读取明文密钥、接受任务或扩大权限等动作按现有策略保留显式人类路径。Agent 自配置先改变本会话可撤回的 overlay，模板或全局配置发布通过草稿和原有管理权限。

### 渐进式披露和对话级编排

1. **发现。** 在 `tool_exchange` 提供小而稳定的 capability descriptor，包括用途、动作类别、是否需要审批及 schema 版本。只给当前 actor 可发现的能力，不返回敏感配置与其他桌面信息。
2. **激活。** Session 以版本化 overlay 记录 active capability、作用域、来源和期效。支持本轮、会话显式授权及到期回收。以模板 baseline 和 overlay 计算有效视图，并在重连或重启重建。运行中禁用从下一次工具调用起生效。
3. **加载。** 优先只送模型需要的动作 schema 和短用法。Provider 支持动态工具时通过 adapter 使用。通用兼容路径在下一次模型请求中以稳定顺序追加当前动作的 schema，完成后卸载。避免常驻大枚举、重复例子与一次请求改变多个前缀片段。
4. **执行。** 复用 ToolHandler 的实现与生命周期，提交到统一的授权操作服务。适配旧 bundle、`work_context` 和 Taskboard 入口。既有模板 exact 语义用兼容 fixture 验收，避免后台或插件绕开 overlay 的上限。
5. **回退。** 有版本且无外部副作用的配置支持回到旧 revision。对已提交业务写入使用带版本检查的补偿，并记录原操作。外发通知、外部命令和不可撤回交付使用明确预览、审批、幂等与失败状态。会话设置记录适用范围和 TTL，重开时区分会话 overlay 与宿主配置。

首条纵切采用“在当前桌面读取已声明架构，预览 patch，获准后保存并撤回到上一版本”。浏览器直接编辑与 Agent 对同一资源并发时返回版本冲突和当前 revision。下一条纵切覆盖创建/绑定桌面、Taskboard 动作、AgentTemplate 草稿、选用外部内核，分别经过相同授权和审计。

## 4. 交付、注意力与多 Agent

### 可回放的交付

Session 仍保留原始 timeline。另为可读交付增加有类型的投影，例如进展、待审批、最终答复、产物和错误。交付包含 `session/turn/run` 引用、稳定 delivery ID、可读摘要、结果状态、附件/证据和版本。适配已有 assistant/tool 事件和 `ui_card`，老 session 允许兼容投影。新轮次显式选择最终文本，工具尾部补写只更新状态。正常完成和部分完成都保留可解释结果。

按入口解析持久或临时回复策略，优先使用当前用户的详细程度请求，其次入口默认。Wear、IM、Web、TUI 和自动任务均使用同一交付，可按设备能力展示不同正文长度和可用操作。生成时传递预算，展示时提供展开或打开产物的路径。错误、审批条件、影响和可验证的结果优先保留。文本预算按中文字符、承载协议和富文本能力验收。

首个交互产物使用工作桌面既有架构数据，后续加一个图表或带校验的简表单。交付内容与交互操作分开验证。渲染器声明可用组件和动作，客户端只渲染已登记组件。提交动作回到授权操作服务，带目标、版本和幂等键。交互端不可用时，显示摘要和受授权的详情引用。

### 多 Agent 执行与数字员工

- **统一关联和履约状态。** 复用 worker runtime 端口，在一个选定 dispatch 路径先传递 WorkContext、card、job、execution、session 和交付 ID。调度层统一接受运行预算、并发、取消及恢复。任务验收由父 Agent 建议或用户确认，卡片的人工验收规则继续生效。按债务大小分批接上 FlowSession 和 LongTask 投影。
- **可恢复约束。** 串行或有限并行由 host 控制，按 tenant、employee、work context 与 run 逐层预留预算。运行时保存 lease/epoch 和 attempt，过期结果只能审计。重试沿用逻辑幂等键。有外部副作用的动作单独跟踪执行回执，出现结果未知时先协调，不盲目重派。使用现有 taskboard/worktree 冲突检查和分离的工作目录。
- **减少人工注意力消耗。** 复用桌面的注意力收件箱、提醒预算与处理记录。只把需要决策、阻塞和最终交付送给用户。进展合批，有状态和证据变化时再更新。子任务传递目标、约束、验收和产物引用，按需读取。默认收件箱能够定位到责任人、证据和下一步，队列拥塞产生用户可理解的状态。 [工作桌面注意力设计](./work-context-attention-economics.md)
- **数字员工首版。** 一个持久身份链接模板 revision、一个首选 WorkContext、允许的入口/触发器、可执行动作、预算、交付渠道与负责人。支持启停、领用预算、暂停审批、运行历史和交接。先实现一次已授权的手动/定时触发，能分派一个子任务并产出带证据的结果。停用后阻止新触发，已运行任务按取消策略进入可审计终态。平台运维凭据和租户用户凭据维持各自权限边界。

### 外部参考与采用范围

| 参考 | GoDex 采用点 | 首次验证 |
| --- | --- | --- |
| AG-UI | 用事件协议做外部交互适配，映射 lifecycle、message、tool 和局部状态。维护现有内部事件的 replay 顺序与去重。 | 选一个 Session 做 run、文本和 state 的 SSE replay fixture，用户能从同一个 cursor 继续。 [AG-UI Events](https://docs.ag-ui.com/concepts/events) |
| A2UI | 借用版本化组件 catalog、声明式 surface 和结构化 action。由客户端组件和后端操作注册表共同限定。 | 现有架构视图加一个受限表单或图表，Wear/IM 能拿到摘要和详情引用。 [A2UI Catalogs](https://a2ui.org/concepts/components/) |
| Grok Bot | 借鉴可委派的长期身份、交付回原发起渠道和暂停/接管的产品流程。 | 一个身份反复接单，用户在工作桌面看到状态、审批和结果。 [Grok Bot](https://x.ai/news/introducing-grok-bot) |
| DeepSeek Super-Agent | 借鉴任务有独立 session/目录、回原渠道交付和明确的人工待处理项。官方仓库将公开版本定位为研究原型。 | 从桌面任务到独立执行、验收和产物的闭环。多 Agent 调度、权限和持久性以 GoDex 契约和实测为准。 [DeepSeek 原型](https://github.com/deepseek-ai/dsh-superagent-prototype) · [DeepSeek Harness](https://www.deepseek.com/harness/en/) |

## 5. gmem 迁移决策与上游需求

首选宿主直接 import `github.com/tim5wang/gmem/memory` 和必要的存储包，由 GoDex 注入模型调用和权限。可重复构建固定到可取得的版本，生产构建保持同一模块解析方式。用本地可逆试验验证纯 Go SQLite 依赖版本组合、生命周期和大小。gmem `Remember/Recall/Get/List/Forget/History` 及底层版本、FTS、图和维护能力可用。其 `store.Scope` 是 `user/agent/project/global` 枚举，`Namespace` 是 episode 元数据，结构化 ID 由 scope/kind/content 派生，直接 `Get` 和 `History` 接收 ID。无查询 owner/desktop 边界时，按 GoDex 边界隔离实例或库，并由宿主校验每个进入的 ID 与数据边界。一个多租户共享库只有在 gmem 端口与所有读取、图和维护操作都强制 partition 后才采用。

GoDex 的 `per-turn`、`agent-only` 与 `consolidated` 是 `core/memory` 的采集和整理策略。迁移需要保留用户设置对应的写入时机和候选审核。单独核对桌面 fact 生命周期与普通记忆，以确认统一后仍能追溯来源和审阅。

| GoDex 现有语义 | 迁移处理 | 需要向 gmem 提出的能力或先做的实证 |
| --- | --- | --- |
| 租户、个人、桌面、session 与模板 `none/scoped/shared` | GoDex 解析并持久化明确分区。以物理库隔离试点，任何分区访问都经过 owner 与关系授权。有声称可跨范围复用的知识须经审阅投影。 | G1 若库数/维护成本无法满足预算，要求全栈 partition key 和跨分区否定测试。包括 get、history、graph、FTS、向量、后台整理与删除。 |
| Markdown memory key、来源、抑制、编辑历史和桌面 fact | 用持久导入映射保留旧 ID、revision、类型、来源、人工证据和时间，写入新版保留原记录的可查性。候选和审核状态由 GoDex 持有，确认后投影到 gmem。 | G2 需要可指定外部身份、时间、来源和期望版本的幂等结构化写入，或等价原子导入 API。普通 `Remember` 对相同内容可能产生相同 ID，直接重放不能表达全部旧语义。 |
| 未确认、驳回、被替换、过期和删除 | 保留 GoDex 产品状态，使用 gmem 历时字段表达已确认事实的有效性。显式区分用户可恢复的失效、读取过滤和不可恢复删除。 | G3 核验 `Forget` 与 Prune/备份的实际语义，验证只读 shadow 是否更新触达计数。 `RecallRequest.NoTouching` 在当前 facade 的转发处未被使用，利用独立快照或上游只读修正后再做线上比较。 |
| Identity/Core 注入、相关召回、Dream、工作桌面特定 recall | GoDex 保持现有注入分层、审阅、任务证据与 Dream 触发。按质量 fixture 决定哪些检索和整理交给 gmem。桌面关联仍在 WorkContext，明确事实正文切源后哪个库是写权威。 | G4 覆盖中文别名、短查询、源证据/时间、无答案过滤、处置链和成本。缺失的通用召回或诊断能力提交 gmem issue；桌面工作流需求留在 GoDex。 |

迁移按 **适配器 → 幂等离线导入 → shadow compare → 可控写入切换 → 清理旧召回实现** 推进。导入验证 ID 映射、每个分区/状态计数、来源、版本、冲突和终止后续跑。试点采用“每个分区只有一个写权威”。切换时停短暂写入或通过 durable outbox 补增量，确认对账高水位后启用。回退先停写、对账并反投影切换后写入，再恢复旧路由。反向投影不完整时暂停该分区写入并导出待协调记录。直到回退演练和保留期通过，旧目录与清理命令保持冻结。

## 6. 节点角色和兼容边界

| 角色 | 负责的数据或动作 | 初始部署 |
| --- | --- | --- |
| 入口网关 | Principal、入口路由、会话引用解析和事件订阅，检查双端授权 | 延续本地网关和中心中继 |
| Session owner node | turn 顺序、队列、checkpoint、事件、审批关联和最终交付 | 一个 Session 固定一个 owner，导出/迁移沿现有存储演进 |
| Provider resource node | 用本节点的 provider profile/凭据执行模型调用，返回流事件与用量 | 保留本地 caller 和现有 provider gateway，随后加一个受限远端 caller |
| Tool execution node | 按资源和 workspace 绑定执行受授权工具，回传状态/产物引用 | 默认本地，首个远程试点选只读或天然幂等能力 |
| UI | 展示与发起授权操作，按屏幕/渠道适配交付表现 | Web/TUI 先验收，Wear/IM 复用同一结果 |

通过既有节点 registry/relay 承载新 adapter。转发声明包含 actor/tenant、session/turn、目标节点、能力、超时和稳定调用 ID，由可信链路签发并验证。网关和资源节点各自按当前权限决策。Provider 密钥留在其资源节点。设置断线回退语义，跨节点 Execute 的结果未知时允许恢复查询或人工确认。避免工具节点断开时把有副作用的动作转发到任意可用节点。兼容现有节点协议版本，对缺失能力做显式降级并保留旧路径。

先验证两个互通实例和本地 UI，证明 owner 的 history 不复制进中心日志或数据库。随后验证入口、Session、Provider、工具分居的拓扑。按 GoDex 现有部署继续提供一体化二进制。需要时才评估可选构建和 SDK module，发布仍沿 `make release` 的平台清单与 smoke 流程。

## 7. 实施里程碑

| 里程碑 | 可交付能力 | 放行依据 |
| --- | --- | --- |
| M0 基线可复验 | 恢复架构门禁，冻结会话、授权和交付 fixtures，记录冷启动、体积与缓存对照方案 | 首批已有失败得到修复，老数据和关键入口回放通过 |
| M1 会话内治理 | Web/TUI 共享 session，Agent 渐进发现能力并在获准后更新桌面架构，用户看得到修改、版本和审计 | 同一操作经两种入口结果一致，过期授权/错版本失败，回退可演练 |
| M2 产品交付与多 Agent | 短回复、受限交互产物、一次可恢复委派和具名数字员工首个任务 | 人工只处理审批和验收，重启复现卡片状态，主会话能定位交付物 |
| M3 gmem 与节点放置 | 分区试点切换，验证跨端访问和分离的 Provider、工具资源 | 迁移对账、反向投影、断线和双租户验证通过 |
| M4 复用与扩展 | 外部 Go 程序复用运行核心，数字员工试点扩大，逐步淘汰迁移适配 | 依赖方向、分发大小和失败恢复达到预算，参与者能按文档重建 |

M0 后可以并行做 gmem 适配验证和跨节点契约设计。M1 的授权与能力契约先为后续产品写路径收口。M2 的数字员工首个闭环使用单 owner、受控触发与已有本地 runner，之后再扩权限、并发和部署范围。每一步的代码范围、测试命令、回退动作与先决任务见 [实施任务](./godex-architecture-governance-backlog.md)。
