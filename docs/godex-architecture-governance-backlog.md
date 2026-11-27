# GoDex 架构治理实施任务

> 状态：Partial（M0–M2 已实施；M3/M4 按下列任务继续复验）
> 设计与源码依据见 [架构治理与演进计划](./godex-architecture-governance.md)
> 所有任务以独立 PR 为交付单位。编号用于建立任务依赖和复验记录。

## 1. 基线和执行方式

### 初始实测

| 项目 | 2026-11-22 GoDex 基线 `8d7d640` |
| --- | --- |
| Go 测试 | Go 1.26.4，darwin/arm64。`go test -p 4 ./... -count=1` 退出码 1，唯一失败为 `TestGoFunctionComplexityBudget`，`internal/services/backend/work_context.go:Service.DelegateWork` 复杂度 41，限制 40。Agent、HTTP API、backend、Memory、WorkContext、ToolRuntime、Taskboard 测试通过。以后使用 Makefile 的显式包集，避免本地忽略目录下的 fixture 被 `./...` 纳入。 |
| Web | `corepack pnpm run typecheck` 通过。`corepack pnpm exec vitest run --maxWorkers=4` 通过，69 文件、727 测试。 |
| 工作桌面浏览器回归 | `CI=1 corepack pnpm exec playwright test e2e/work-desktop.spec.ts --project=chromium-desktop --reporter=line` 通过，56 项。使用 spec 内的模拟后端。 |
| Go 静态检查 | `go vet ./cmd/... ./examples/... ./internal/...` 通过。 |
| 文档 | 规范化已有 `codex-cache.md` 状态行后，`make docs-check` 和 `make docs-build` 通过。 |
| 可执行文件 | `CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' ./cmd/godex` 的本机临时产物 78,557,250 字节，`--help` 正常。使用本地现有的嵌入 UI，这是本机对照值。正式基线用全新 Web build 和各平台 release 产物记录。 |
| gmem 基线 `34d58e4` | `go test -p 4 ./memory ./recall ./sqlite ./ops -count=1` 通过。把 GoDex 的 `go.mod`/`go.sum` 复制到临时目录并替换到本地 gmem 后，这四个包在 GoDex 选定的 `modernc.org/sqlite v1.49.1` 下也通过。`memory` facade 无同目录测试，GoDex 的宿主集成仍需 fixture。 |
| 待采集 | Provider 请求逐段 token、实际缓存用量、真实渠道长度分布、冷启动 RSS/耗时、全平台包大小、生产节点 RTT。 |

### 2026-11-27 代码治理收尾

| 门禁 | 当前结果 |
| --- | --- |
| backend 生产代码 | 18,966 行，`internal/architecture` 预算已收紧到 19,000 行。 |
| workcontext 生产代码 | 11,085 行，预算 11,100 行。 |
| 在线二进制边界 | `cmd/godex` 依赖闭包不含 `internal/services/memorymigration`。 |
| 领域包边界 | 新增可复用服务包不得反向 import `internal/services/backend`，对应 adapter 另设文件行数上限。 |
| 验证 | 指定 package 集全量测试、`go vet` 和 `go test ./internal/architecture -count=1` 通过。会话重放游标、journal 去重与 checkpoint 摘要由 `sessionstore` 共用实现覆盖。 |

本批将桌面注意力、项目账本、gmem 运行时、安全审计、Taskboard 观测与执行提示、Timeline/compaction 投影、LongTask 视图和员工模板策略从产品 backend 中按职责抽出。`backend.Service` 保留兼容门面和会话协调职责。后续清理以行为和依赖边界为准，不再通过放宽预算或简单搬文件降低单包行数。

### 派发和合并

- 有 Go 或产品实现的任务从当前通过其前置任务的基线开分支。每次仅派发一个任务，向实施模型提供本任务、相关架构段落、指定的源码入口、通过条件及上游合约。若预定文件正在被另一个任务修改，先落契约再分派，或按表中建议串行。
- 任务标注 S（一个局部用例与测试）、M（一个边界内的纵切）、L（含实验或迁移的里程碑）。L 为派发顺序容器，其中子任务分别开 PR。测试优先 fake clock、fake provider、临时 SQLite 和内存事件流。实机、真实 Provider、历史副本验证用单独记录。
- 每个 PR 提交范围、行为变化、fixture、定向测试命令与结果、预期故障和回退路径。接口或持久化改动同时提交兼容回放。先用现有特性开关、部署配置或版本化适配；任何新开关应有清理任务。
- 基线恢复后按受影响的入口跑定向测试，合并到阶段分支前跑 `make verify`。涉及跨进程、取消、异步写入及迁移时再跑相应 package 的 race 测试。涉及 Web 行为时用指定 Playwright spec，涉及发布时在临时 `DIST_DIR` 验证归档和可运行平台 smoke。
- 低成本模型适合处理 fixture、单 adapter、UI 映射、旧调用迁移和数据转换。会话身份、授权、gmem 切写和跨节点 lease 的 PR 保留人工或更强模型的边界复核。优先由自动检查判定行为，线上样本只用于离线结果不足的指标。
- 模型任务回执固定为五项：实现的任务 ID、实际改动文件、行为或持久化契约变化、验证命令及退出结果、可回退的动作。发现设计需要改变资源权限或写入语义时，附最小反例和受影响入口，供契约评审。

### 依赖与并行顺序

| 批次 | 首次按顺序派发 | 可并行任务 |
| --- | --- | --- |
| M0 | A01 → A02 | A03 与 A01 可并行，A04 从 A01 后开始 |
| M1 | B01 → B02 → B03 → B04 → B05 | B06 在 B03 后可与 B04 并行，B05c 等 B06。B05 与 C02 都改桌面 Web 时串行 |
| M2 | C01 → R02 → C02 → C03 | R01 在 A03 后可做，R02 等 R01 和 C01。C02 后 C04、C05 可分派 |
| M3 | G01 → G02 → G03 → G04 | N01 在 B01 和 B02 后可设计，N02 在 N01 后按 Provider、工具顺序。G03 需 M1 的分区授权和观测。 |
| M4 | P01 → P02，G05 前要过回退窗口 | P01 可在 A04 后试验。稳定发布等 turn 契约与产品纵切通过。C06 在数字员工 MVP 和跨节点试点之后按数据决定。 |

下文每项列出开始所需的额外依赖。互相独立的实现与迁移共用同一份 harness、Principal 与交付契约。

## 2. M0 基线与代码边界

### A01 复杂度门禁与桌面委派回归 · S

- [x] `DelegateWork` 的输入归一化和校验已提取为一个函数。复杂度由 41 降到 32。新增回归用例验证空白验收项优先于无效项目报错。保留授权、目录继承、重试与卡片预留的原有顺序。
- 验收 `go test ./internal/architecture -count=1` 以及 `go test ./internal/services/backend -run 'Test(DelegateWork|WorkCollaborationDelegatesAndBindsWorker)' -count=1`。复杂度在 40 内且例外数量持平或减少。回退以独立 PR revert 完成。

### A02 会话兼容回放与依赖检查 · M

- [x] 固定旧格式会话 `web-b7387795bca5d32f`、回合 `turn-legacy-1` 的持久化样本。JSON 和 SQLite 使用同一份样本验证恢复、工具失败回执、附件引用与重复事件的去重，再运行相同的 fork、待审批重启、附件下载内容和取消场景。HTTP SSE 在模型阻塞时验证重放事件属于该回合，断开前等待任务完成。
- [x] 扩展依赖检查，保护中立协议、会话存储及 HTTP 应用入口之间的依赖方向。用临时反向导入验证门禁会拒绝违规依赖。
- 双后端取消测试发现同一 SQLite 存储的并发写入会返回 `SQLITE_BUSY`。将该存储限制为一个连接后，重复 20 次取消均正常返回并持久化终态。
- 验收 `go test ./internal/architecture ./internal/sessionstore ./internal/services/backend ./internal/runtime/httpapi -count=1`。同 fixture 两个存储后端的 observable snapshot 语义一致。回退移除新门禁及 fixtures，以支持旧分支交接。

### A03 记录可复现的上下文、交付和发布基线 · M

- [x] 复用 `internal/core/llmcapture` 的请求指纹和前缀差异。用单轮、20 轮追加历史、连续进展更新、bundle 激活及 fast compaction 夹具报告分段与总 token 估算、共享前缀、本地首字和完成率。按会话首请求与后续请求、模型配置和端点分组。 [复测命令与数据](./godex-refactor-baseline.md)
- 真实 Provider 的 cache-read / input、总 token、首字和任务完成率仍待实测。离线 SSE 夹具不返回 usage，已验证 `internal/agent/cache_stats.go` 的计数保持为空。 [现有诊断](./codex-cache.md)
- [x] 记录 Web/Wear/IM 文本预算样例，统计前端首次载入压缩体积。以 `f73451172cf5` 和同一份 Web 资产构建四个平台的归档，并在 macOS arm64 验证空状态启动。 [复测命令与数据](./godex-refactor-baseline.md)
- 进展：编排默认页改为进入「流程库」时加载流程代码。本地 `make web-bundle-check` 的编排路由冷加载预算测量从 1304.4 KiB 降到 773.1 KiB，上限 1280.0 KiB。生产构建的 Chromium smoke 覆盖默认编排页、两个旧入口、切换标签和实际资源请求。
- 验收可用同一 fixture 重跑，并有可比的计量口径。真实模型样本需注明 Provider 缓存能力、请求参数和样本数。参考命令 `make web-bundle-check` 与 `make release DIST_DIR="$(mktemp -d)"`。回退使用现有 usage 和 release 检查。

### A04 缩小 Serve 装配面 · M

- [x] `app.NewNodeRelay` 装配节点 registry、本机登记、relay hub 与状态、活跃度、观测回调，以及本机心跳。`Serve` 将同一份装配交给 HTTP 路由和生命周期列表，远端节点组件的热重载仍由 `controlRuntime` 管理。
- `ServeRuntime` 依次启动本地心跳、hub、转发服务。关闭 HTTP 后逆序停止三者。hub 的 ping 循环仍由其构造器启动。
- 验收 `go test ./cmd/godex ./internal/app ./internal/runtime/httpapi ./internal/services/relay -count=1`、二进制 `--help` 和临时配置的回环启动。新增回归通过 WebSocket 核对连接状态、pong 更新、观测投影及单条事件只入库一次。回退恢复原装配调用。

## 3. M1 会话级运行时治理

### B01 会话引用与 turn 入口收口 · M

- [x] `SessionRef` 含 owner node 和 canonical session ID。HTTP `POST /sessions` 接受 `ref` 或既有 locator。引用由后端解析，owner 权限来自可信上下文。历史会话从当前节点解析缺失的 owner node，并在后续写入时保存。终端仍支持本机 locator。
- [x] HTTP 和 TUI 经 `SubmitTurn` 写入入口与请求身份。会话、turn、事件格式延用现有存储。`publishTurnCompletion` 按原顺序发布快照、记录桌面进展、发布终态并维护事件日志。
- [x] SSE 为可重放事件提供 `id`。重连可用 `Last-Event-ID` 取保留窗口中游标之后的事件。无效格式返回 400，窗口外返回 409，客户端可用会话快照恢复。流式文本与思考片段随现有规则合并或丢弃。
- 验收覆盖 HTTP 与 TUI 共享会话、发起回合、恢复中断回合、取消和事件重连，以及 JSON/SQLite 重开、跨 owner 拒绝和无效凭据。客户端通过同一后端实例时共享活跃回合。跨进程访问使用后续网关工作。回退切回旧 locator、`SubmitAsync` 和无游标 SSE。

### B02 统一授权操作和审计 · M

- [x] 桌面架构读取、预览、提交与补偿共用身份策略和 SQLite 操作。HTTP 从 Principal 提取身份。模型从可信的会话与 turn 取身份，执行时重新读取绑定与角色。lead 可预览，worker 可读取，授权中的节点、动作、预览和 revision 需要与正式变更一致。
- [x] HTTP 在 `/v1/work-contexts/{id}/architecture` 下提供 `preview`、`commit`、`withdraw`。预览接受 `if_revision` 与完整 `draft`，有效期为 30 分钟。提交与补偿接受 `preview_id` 和 `idempotency_key`。补偿只可恢复当前提交的前一版并生成新 revision。正式版本、幂等回执与操作事件在同一事务落库。
- [x] 模型通过默认关闭的 `work_architecture` bundle 按需加载 schema。回归覆盖模型准备草稿、用户确认提交、重启读取预览、版本冲突、角色变化、跨 owner、只读设备、过期授权和错误节点。运行 `go test ./internal/core/identity ./internal/core/workcontext ./internal/runtime/httpapi ./internal/services/backend -count=1`。
- 现有 `tool_exchange` 授权策略继续管理 bundle 启用。任务内授权发放和撤销接入 B03，Web 的确认体验和旧 PUT 的版本化迁移由 B04 承接。回退关闭新动作入口并保留既有 HTTP 架构读写格式。

### B03 任务内能力选择和按动作投影 · L

- [x] **B03a** 从 turn 入口、SessionContext 和模板生成任务内可选能力。以 turn ID 或实际 Job ID 绑定作用域，保留模板 exact 集、Agent Step key overlay 和 step narrowing。记录实际策略版本、资源范围、预算和授权来源。
- [x] **B03b** `task_capabilities` 用简短描述发现动作，选择后在下一次模型请求投影相应 schema。准备、执行和恢复重验权限，任务结束释放临时动作。现有 Job/Taskboard 直接激活路径纳入回归。
- [x] **B03c** Web 和 TUI 从 turn 回执查看选择、授权、动作额度、等待原因和产物引用，并可撤销获准的范围。恢复沿用原 turn 或 Job 的回执和剩余额度，以当前授权复核。临时选择在每轮或执行尝试结束后释放。
- [x] **B03 首个端到端用例** 在已绑定工作桌面的 Web、终端用户新回合中组合架构读取和草稿预览。`task_capabilities` 返回简短动作描述，Agent 选择后从下一次模型请求取得对应 schema。回合预算为 4 次动作执行，动作可单独释放。宿主撤销整个能力范围后，尚未获得执行许可的调用失效。沿用 B02 的角色、资源绑定和正式写入规则。
- [x] `TurnRecord.capabilities` 和会话快照记录桌面引用、策略版本、授权来源、选过的动作、已开始调用数及释放状态。`POST /sessions/{id}/turns/{turnID}/capabilities/revoke` 可撤销进行中、等待审批或中断的能力范围。JSON 和 SQLite 重开后保留摘要。
- [x] 桌面对话的手动恢复和审批续跑沿用原 turn、预算和动作回执。在动作执行前持久化扣减，已完成的预览保留预览 ID。恢复时核对当前绑定和授权，由 Agent 重新选择动作。结果未知的预览保留原扣减并暂停该动作，允许继续可用的读取。重试继续使用原路径。
- [x] 启用 `runtime.recovery.auto_resume_interrupted_turns` 后，重开会话时优先从原 turn 自动恢复桌面能力回合，再处理已排队的新输入。继续使用原额度、回执和撤销状态，第一次自动尝试在模型请求前落盘，再次中断后可手动恢复。旧的普通回合继续使用原有自动恢复队列。
- [x] Web 在聊天的「状态 → 轮次」可展开查看任务能力、调用额度、授权来源和动作回执，也可撤销可继续执行的范围。实时通知只更新对应 turn 的状态，重连时通过快照恢复。TUI 用 `/capabilities [turn-id]` 查看，用 `/capabilities revoke <turn-id>` 撤销。
- [x] Agent Step 启用了模板显式声明的项目只读动作试点。业务密钥隔离会话，执行前重新验证密钥，模板、密钥和请求共同限定候选。回归覆盖单步网关、直接 Step、查询、回复、并发提交、撤销密钥和项目目录边界。
- [x] 本地 durable subagent Job 可按角色策略延迟加载 `read_file`。宿主绑定会话、Job、执行尝试与工作区，并检查父 Agent 当前工具权限。读取前将额度和回执写入 Job，重开沿用已扣减额度并清空当前选中状态。Taskboard 现有直接激活保留。
- [x] 桌面回合的 HTTP、Web 与 TUI 支持撤销单个动作。新请求收回该动作的 schema，同轮旧版架构工具也执行撤销规则。原 turn 的额度和回执保留，撤销状态在审批续跑和重开后继续生效。
- [x] 本地 durable subagent Job 的 HTTP 与 Web 检视面板支持撤销已声明的 `read_file` 动作。只有会话所有者可撤销本会话的 Job 动作。回执写入保留撤销记录，沿同一 Job ID 恢复时继续拦截读取。
- [x] 架构预览接入首个结构化交付引用。动作回执可以打开原草稿，HTTP 重新校验当前权限。JSON、SQLite 重开和旧预览回执兼容均纳入回归。
- [x] 轮次和本地 Job 的任务能力摘要持久化最近一次审批暂停的工具、权限动作和请求 ID，重开和同一轮次或 Job 恢复后可追溯。Web 和 TUI 展示历史暂停，审批记录本身不消耗动作额度。
- [x] 动作回执记录每次执行消耗的调用额度。未知结果的架构预览会标记暂停原因并拦截旧工具路径。子进程持有同一存储重新打开 turn，验证角色变更后只有获准读取仍能执行，原回执与调用额度延续。
- 后续计量由 R01 对接真实 Provider 用量。其他交付与等待原因按 C01–C03 扩展。跨节点授权由 N01/N02 验收。
- 验收用 fake caller 分别运行简单任务、同轮组合两种能力、并发撤销、额度耗尽和重开恢复。第二任务不继承首个任务的临时能力，下一请求没有多余 schema。测试 `go test ./internal/toolruntime ./internal/tools ./internal/agent/... ./internal/services/backend -count=1`。回退禁用任务能力视图与投影，将旧 bundle 恢复为模型请求来源。 [对话级运行时编排](./conversation-runtime-orchestration.md)

### B04 自主发现桌面能力并交付架构草稿 · L

- [x] **B04a** 通过同一对话按需组合架构读取和草稿预览。工作桌面模板引导助手优先发现本轮动作，受限角色按可用能力交付。离线测试验证 schema 回收，真实模型复验用同一张合成桌面构造三种任务。
- [x] **B04b** 桌面 Web 全量编辑使用 `if_revision`，冲突时保留表格草稿。旧 PUT 与 B02 的预览、提交和补偿共用授权、版本比较和审计路径，响应结构兼容。审计单独标记无条件写入，部署可开启 `runtime.require_architecture_revision` 结束兼容。B03 回执可打开原预览，由用户确认发布或撤回。
- 验收最初指令无工具名或步骤，Agent 自选能力并交付草稿。用真实模型复验有干扰候选、主选能力不可用和替代交付三种输入，按结果和边界判定。用户授权范围内直接执行，需加授权的正式修改只暂停该动作。错版本保留草稿，重复提交可查回执，正式变更可以补偿。运行 `go test ./internal/core/workcontext ./internal/services/backend ./internal/runtime/httpapi -count=1` 和 `cd ui/web && corepack pnpm exec playwright test e2e/work-desktop.spec.ts`。回退保留旧读写格式和已写 revision，撤下新工具入口。
- 2026-11-22 使用 `GODEX_M1_LIVE_PROFILE=deepseek.deepseek-v4.1-flash go test ./internal/services/backend -run '^TestLiveDesktopArchitectureDelivery$' -v -count=1` 通过三个场景。有无关待办时完成一次读取和一次草稿预览，成员会话只读后用回复交付，指定 Mermaid 时只读后从对话交付。正式修订均保持为 1。Chromium 桌面工作台、轮次回执和 Job 撤销合计 61 项通过。

### B05 扩展治理动作 · L

- [x] **B05a** 未关联的工作桌面模板会话提供按需草稿动作。用户从 Web 回执或 HTTP 确认后，在 SQLite 同一事务创建桌面、按草稿决定是否关联原会话并保存重放回执。覆盖跨所有者、只读设备、错误节点、绑定并发变更和重启。
- [x] **B05b** 主会话可按需读取当前桌面已委派的卡片、预览派工和启动。启动检查同轮预览引用、卡片修订、模板修订与执行目录，执行会话采用通过校验的模板内容。在 Taskboard 的版本写入内检查并行冲突并保存执行 ID，重复启动沿用原执行。回归覆盖越权卡片、角色变化、虚构预览、卡片与模板版本冲突、重启重放和人工验收。
- [x] **B05c** 可信本机操作员的桌面主会话可按需检查模板版本、准备新建或编辑草稿。校验 schema、模型、Skill、工具与 ACP 内核，已有模板的动作和工具权限受原版本约束。Web 展示字段差异，由草稿所有者以当前操作员权限发布。旧编辑造成的版本冲突保留草稿，重开和重复确认沿用审批回执。
- [x] **B05d** 完成桌面、看板、模板、附件交付、MCP/Skill 与会话设置的入口和授权动作清单。每类操作连接实际入口和测试，后续可委托动作列为 D1–D5。 [用户入口与 Agent 授权动作](./agent-runtime-action-matrix.md)
- B05a–c 分别验收 P0 权限矩阵、失败/重复提交、重启、同入口重放与旧 API 兼容。B05d 逐项关联 handler/工具和至少一条测试，给剩余可委托用例预留独立任务。只在工具目录或 catalog 已注册能力内提供动作。回退关闭各自注册项，草稿可继续由原客户端读取。依赖 B04，B05c 同时依赖 B06。
- `TestDraftApprovalWithWebToken` 经真实 HTTP 鉴权，验证同一桌面主会话的桌面创建及关联、模板草稿和审批。`TestTemplateDraftHTTPRequiresOwnerAndReportsStaleRevision` 验证旧编辑冲突、跨租户拒绝和重开后审批回执。

### B06 Harness 能力与恢复合同 · M

- [x] 回合预检并保存已解析的内核。不可用的模板内核保留旧 fallback，未知的显式选择在接受回合前返回可用项。ACP 初始化校验协商版本，发送 prompt 前将会话 ID 与内核 ID 一起持久化，旧记录仍从模板内核恢复。Codex 原生 connector 使用独立入口。
- [x] fake ACP 和双存储回归验证重新连接、取消、一次性审批的回合隔离、清理重启后失去等待者的请求，以及握手失败与图像能力。GoDex 的任务能力回执与 ACP 文本和工具事件各自沿用对应投影。
- 验收旧 session 能恢复，未知请求和不支持的能力在开始前可解释，已撤销的权限在恢复路径不生效。 `go test ./internal/agent ./internal/services/backend ./internal/acp/server -count=1`。回退使用原 resolver，保留既有 engine ID。

### M1 验收索引

| 任务 | 主要回归入口 |
| --- | --- |
| B01 | `TestSessionEntryHTTPAndTUIShareLifecycle` 核对共享会话、认证、取消与 SSE 游标。 `TestSessionRefAndReplaySurviveReload` 核对 JSON/SQLite 双后端和 owner 边界。 |
| B02 | `TestWorkArchitectureHTTPOperations`、`TestWorkArchitectureToolSharesOwnerOperationAndLoadsOnDemand` 和 `TestArchitectureOperationsPersistReceiptsAndCompensate` 核对 HTTP 与 Agent 路径、版本比较、审批权限、持久化和补偿。 |
| B03 | `TestDesktopTurnComposesAndReleasesTaskCapabilities` 核对作用域、预算与 schema 释放。 `TestDesktopCapabilitiesReauthorizeInAnotherProcess`、Step 和 subagent Job 的任务能力测试覆盖恢复与撤销。 |
| B04 | `TestLiveDesktopArchitectureDelivery` 验证真实模型的三种交付场景。 `ui/web/e2e/work-desktop.spec.ts` 和 `turn-capabilities.spec.ts` 覆盖 Web 版本冲突、草稿回执、发布与撤回。 |
| B05 | `TestDraftApprovalWithWebToken` 和模板草稿测试覆盖真实本机认证、旧 API、重启审批及权限。 `TestDesktopTaskboardDispatchBindsThePreviewedTemplateRevision` 和 `TestPreviewedDispatchChecksRevisionAndReplaysAfterRestart` 覆盖派工版本、重放与人工验收。 [动作矩阵](./agent-runtime-action-matrix.md) |
| B06 | `TestACPSessionCheckpointBindsToResolvedHarness` 覆盖双后端的内核绑定和失效审批。 `internal/agent/acp_harness_test.go` 覆盖握手、会话重连、图像、取消与交互审批。 |

## 4. M2 交付、并行与数字员工

### C01 最终交付与事件投影 · M

- [x] 在 `internal/domain/events`、`backend/turn.go`、`httpapi` 及 Web timeline adapter 添加可持久化的 delivery 记录及兼容投影。先用现有文本、工具、审批、附件和错误事件派生，逐步让 Harness 显式发出完成项。按事件类型和入口权限投影，内部诊断通过单独授权的调试入口读取。
- [x] 把 Cron 和 Heartbeat 的交付文本选择收口到 `internal/domain/events`，两者从同一个事件转译提取正文和记账尾注，复用原有回归用例。
- [x] GoDex 会话将共享选择结果存入 turn，在完成事件和会话快照发布同一交付 ID。正文保留长度续写，审批与附件保留引用，失败反馈沿用用户侧错误分层。Web 用同一记录呈现和复制正文，旧会话从已有时间线恢复。 `TestSessionRefAndReplaySurviveReload` 覆盖 JSON、SQLite 和续写回合的事件重放。
- 验收流式、重连和刷新选中同一最终交付，最后一个工具调用或短尾注不会替换正文，老数据还能展示。失败保留具体阻塞和现成产物。B01、A02 通过后开工。回退为现有 timeline 展示，并保留可忽略的扩展事件。

### R01 性能 fixture 和前缀收敛 · M

- [x] 以 A03 的捕获和 `agent/context.go`、`system_prompt_dynamic.go`、`cache_stats.go` 为起点，固定 section/schema 顺序，对每次变化标记原因。把按轮变化且语义允许的内容放入动态尾部，减少 Tool/Skill catalog 重复说明。保持 compaction 和模型输入语义。
- 验收 stable fixture 连续 20 轮的稳定前缀相同，重放不改变序列化顺序，角色/工具可用性变化有明确指纹。B03 接入后测 1 次按动作加载与回收。初始目标为有代表性的 fixture 中工具 schema 与 catalog token 合计中位数下降至少 25%，无授权误回归，任务通过率不降。真实缓存 hit rate 按 Provider 单独比较。回退用旧上下文组装器或关闭单项节策略。
- [x] 首轮收敛把提示中的 bundle 目录缩为名称，详细说明保留在 `tool_exchange`。A03 回环 fixture 增加 20 轮连续前缀断言和工具目录估算。56 个请求的目录中位数由 517 降至 343，schema 与工具目录合计由 6,099 降至 5,925，下降 2.9%。后续按真实模型任务与 Provider 用量继续验证。

### R02 场景化回复和渠道适配 · M

- [x] 在 `backend/helpers.go`、`internal/domain/automation`、`runtime/channels`、`runtime/cron`、Wear HTTP 和 Web/TUI 展示处增加 reply policy。先接 Web 与 Wear，再接 IM/TUI/cron。策略包括详略、适用范围、可见媒体和完整内容获取路径。状态反馈与最终交付使用不同的呈现规则。
- 验收用中文与混合文本 fixture。试行预算 Wear 首屏摘要 120 中文字符、IM 首段 300、Web/TUI 由用户指定或继续展开。超过预算保留摘要与有授权的详情链接，审批、安全提示和错误关键信息完整。用户明确要求详尽时，Web/TUI 可呈现完整正文。A03 后按实机、字符与渠道协议调整。回退以渠道开关恢复旧渲染。

### C02 结构化交付与桌面交互 · M

- [x] Web `features/workdesktop` 先将 B04 的架构变更附到一条有版本的交付卡，再试用受限表单或表格。复用内部附件、`ui_card` 及组件。对照 AG-UI 的事件映射与 A2UI 的 schema，适配实现和版本放在展示边缘。
- 验收合法组件渲染、未知组件退化为纯文本摘要、读者可从分片事件重放，表单动作检查 scope/schema/revision 并幂等。服务端给出可以访问的证据链接。Web 单测与桌面 Playwright 通过，Wear/IM 用项目内适配 fixture 对照。回退撤下 renderer 注册，保留摘要和附件。

### C03 单次可恢复委派 · M

- [x] 桌面预览派工在启动模型前将 worker 回合 ID 与 execution 原子写入任务板。重复提交同一预览返回原执行和回合。worker 忙时，新派工返回 busy，可在空闲后重新预览派工。
- [x] 成功交付落入会话后关联到原 execution。任务板 reconcile 可从 JSON 或 SQLite 补写丢失的关联，校验会话拥有者并匹配原回合。取消或失败的执行拒绝覆盖，同卡后来发生的会话回合各自保留交付。工作卡的验收仍走既有流程。
- [x] 已授权的桌面 lead 可在 B03 选择架构直接读取或 `desktop_architecture_review`。评审沿用本地 durable worker，每轮最多两个并行 Job，每个仅接收选定发布版本的至多八个节点、400 字的评审问题和 12 KB 输入。每个 Job 只有一轮模型请求、最多 512 输出 tokens 和 30 秒预算，以原 turn 及稳定槽位去重。
- [x] 复验直接起草与并行评审后起草，分别验证 schema 按需披露、工作区和工具隔离、跨 owner 拒绝、重复调用复用、重开找回 Job 和回执。撤销本轮评审会取消其未完成的 Job，发布版本变化会阻止旧评审交付。
- [x] 将只读 durable Job 接入已有任务板 execution 引用，贯通 `context → card → execution → job → delivery` 的卡片派工和人工验收。
- [x] 为首个预览派工的 worker 保存启动前检查点。对账确认已登记的回合尚未被接受时，关闭该执行并释放卡片供重新预览。新执行通过 `retry_of` 保留来源。已接收记录、在途提交和较新的会话检查点均不会触发此类关闭。缺少可验证的会话检查点时保留原记录。
- [x] 任务板可取消已接收的执行，涵盖在线回合、等待审批和重启后尚未打开的会话。先关闭指定执行，再向在线回合发停止信号。新预览派工保留 `retry_of`，原回合仅允许在授权有效时显式续跑。
- [x] worker 移卡和交付写回使用同一桌面授权校验，校验会话链接及归档时间。同一会话解绑重绑、桌面归档后恢复，都不能让先前的执行重新取得权限。取消及撤权保留已有执行历史。
- 验收同一架构草稿场景覆盖容易与可并行两种输入。前者就地完成，后者在已授权范围内验证一次并行派工。重复触发只有一个有效执行，进程崩溃后找到已完成回执，权限撤销或取消后迟到结果不能推进状态，人工验收后才完成卡片。 `go test ./internal/workerruntime ./internal/plugins/taskboard ./internal/services/backend ./internal/agent -count=1` 加定向 race。依赖 B02/B03/B04/B06/C01，可和 R02 并行。回退关闭新适配，保留已落账 job/执行引用。

### C04 具名数字员工 MVP · M

- [x] 复用 `core/templates`、WorkContext、 `runtime/cron` 和 C03。持久化员工 ID、拥有者、模板引用、交付位置、可用动作、停用状态和预算。先交付一个已绑定桌面的员工，可手动和受控定时执行同类任务。终态由 C01 交付，卡片人工验收复用现有流程。
- 验收两次触发共享身份而各有 run ID，触发幂等，达到预算或停用后不启动新工作，审批后可续跑，平台未授权无法读或触发，消息退回原入口或已配置工作桌面。以 fake 调度器跑 e2e，依赖 C02/C03。回退停止或禁用员工触发，不删除历史与任务。

### C05 FlowSession 与 LongTask 接收统一交付 · M

- [x] 先将 `flow_session_runtime.go` 映射到 C01/C03 的执行引用与取消结果，再按同一记录接 LongTask。优先保留各自业务状态与 scheduler。引入公共预算计量和可恢复结果查看。
- [x] 将一个版本固定且输入、权限、执行预算可校验的已有 FlowRun 加入 B03 的能力视图，验证 Agent 能按任务调用并用回执继续交付。现有 FlowRun 支持的审批、取消与恢复可从父会话定位。
- 验收复用 `TestFlowSessionLLMResultBeforeCheckpointReplaysAfterRestart`、`TestFlowSessionTurnInterruptSkipsOldWorkAndFencesLateResult` 和 `TestFlowSessionServiceSideEffectReplayUsesStableIdempotencyKey`。断线、重复提交、过期 worker 通过，主 Agent 使用持久链接查看子任务证据。回退维持原本调度路径与事件格式。

### C06 数字员工试点的注意力和并发评估 · M

- [x] 完成 C04 的离线试点对照。记录人工发起、审批、验收、失败恢复、请求数与证据可达性。验证资源引用和定时去重。真实使用期间继续采集推送、等待时长、计费及失败样本，再评估 IM、跨节点和 worker 并发。
- 验收至少含手动、定时、审批卡住、预算耗尽、停用五条回放。相对相同任务的工作桌面人工委派流程，以决策/验收完成率和每任务唤醒次数判定。回退关闭对应触发和路由。

### M2 验收索引

| 任务 | 可复验的交付 |
| --- | --- |
| C01 / R02 | `TestSessionRefAndReplaySurviveReload` 覆盖两种存储和续答。Wear 通过 turn ID 取同一份正文，IM 首段最多 300 个 Unicode 码点并续发全文，TUI 用 `/delivery` 读取保存结果。普通会话接口呈现用户可见错误，原始 Provider 诊断从受保护的 capture 和日志访问。 |
| R01 | `TestRuntimeContextBaseline` 保留 20 轮稳定前缀。默认会话按需加载 `task_board` 与 `delivery`，A03 测试的 schema 与目录估算中位数从 6,099 降到 4,516。 |
| C02 | `TestArchitectureOperationsPersistReceiptsAndCompensate` 验证草稿卡和分片事件重放、证据权限、版本与幂等。Chromium 验证可操作表单及未知组件摘要。 |
| C03 | `TestBoundDesktopReviewRecordsJobsBeforeHumanAcceptance` 覆盖执行、Job 和交付的引用、重启、取消及人工验收。已有 B03 测试继续覆盖并行、授权撤销和版本变化。 |
| C04 / C06 | `TestWorkEmployeeManualScheduledApprovalBudgetAndDisable` 和 `TestCronDispatchUsesItsClockForDesktopEmployeeTicks`。真实通知和长期运营数据待使用中采样。 |
| C05 | `TestDesktopFlowPinsBudgetAndRecoversRunThroughParentTurn` 覆盖按需披露、重复触发、权限、重启及审批。既有 FlowSession 三项重启与取消门禁保持可复验。 |

[M2 测量、接入及试点范围](./godex-refactor-baseline.md#m2-验收)

## 5. M3 gmem 与跨节点资源

### G01 gmem 内嵌可行性 · S

- [x] 以 `gmem_probe` 构建标签验证内嵌，并在 `go.mod` 固定可从公开代理取得的 revision。试验通过 GoDex 的 owner 和桌面权限打开独立数据库，连接现有 gmem 门面、存储和 fake LLM。
- [x] 验证默认与链接试验的构建大小、SQLite 组合、关库重开、跨 owner/租户/桌面隔离、版本链及来源。迁移先进入 G02 离线映射。G03 在线影子召回依赖 gmem 召回修复的可获取版本。 [G01 验收与上游需求](./godex-refactor-baseline.md#g01-gmem-内嵌验收)

### G02 分区映射与离线导入 · M

- [x] 按冻结清单解析旧 Markdown、工作区、个人、会话和桌面来源，生成分区对账及 mapping hash。独立 SQLite 以事务和持久回执恢复中断，稳定 ID 和原来源版本可复查。 [G02 命令与验收](./godex-refactor-baseline.md#g02-离线分区映射与导入)
- 验收同一份结构化 fixture 重复导入 3 次，ID/版本/审计计数相同。覆盖中文、重复正文不同来源、未审、过期、敏感分区、清理和取消。故意中止再补跑后对账一致。回退移除独立试验目标库和游标，经正常途径继续旧写入。

### G03 影子召回和评估 · M

- [x] 个人、会话 scoped 和桌面的离线 shadow 共用 G02 快照导入和现有评测入口。冻结主语料与别名语料分开复验，另测连续修订、有效期边界、隔离和证据引用。 [G03 影子差异报告](./godex-refactor-baseline.md#g03-离线影子召回评估)
- [x] 本地 gmem 的词法证据过滤与标识符对齐通过 G01 冻结 holdout 的三个入口门槛，G02 v2 投影补全已审阅别名。 [召回改进复验](./godex-refactor-baseline.md#g03-召回改进复验)
- [x] G02 v3 导入来源版本与适用范围核对通过的一跳关系。以 gmem 候选复用 GoDex 意图和去重排序，冻结、别名、意图和多轮语料完成配对复验。 [一跳关系与意图排序](./godex-refactor-baseline.md#g03-一跳关系与意图排序)
- [x] 单桌面在线技术试点。真实会话以同一快照配对正式召回与内存 gmem 召回，默认关闭，后台只记录数量、重合与耗时。 [在线试点验收](./godex-refactor-baseline.md#g03-单桌面在线影子召回)
- [x] GoDex 固定公开 gmem `v0.1.1`，从空模块缓存验证来源，并用该版本复验四组语料及单桌面在线影子。 [G03 发布依赖复验](./godex-refactor-baseline.md#g03-发布依赖复验)

### G04 试点切写与反向投影 · L

- [x] **G04a 本地演练** 在工作桌面数据库副本中冻结单个租户、owner、桌面分区。按源摘要备份并通过 G02 导入。重试验证冻结、导入和写权威切换回执。 [验收与命令](./godex-refactor-baseline.md#g04-桌面事实切写与反向投影演练)
- [x] **G04b 本地演练** 经试点 gmem 入口创建、改版、确认、撤回及失效，反向投影与恢复旧写权威在同一事务提交。无反向映射的记录生成协调文件，保留新库和冻结源。 [验收与命令](./godex-refactor-baseline.md#g04-桌面事实切写与反向投影演练)
- [x] **G04c 隔离运行时演练** 将单桌面的日常事实创建、审阅、候选列表、召回和导出接入切换回执。通过正常 HTTP 路由验证隔离、重启、目标丢失和回退。 [运行时试点范围](./godex-refactor-baseline.md#g04-单桌面运行时演练)
- [x] 2026-11-26 关闭旧存储回退窗口。本机 `~/.godex/state/work-contexts.sqlite` 的 6 个活动桌面均已完成 gmem 切换；实例、个人和已绑定会话迁移回执幂等复核通过。launchd 用户服务固定运行 `1b258087` 构建，重启后 `/api/meta` 返回同一版本。
- 验收在预写、切换、提交回执前后分别注入失败，重试与回退均能对账。至少跑同一用户两会话、同租户两用户、两租户、桌面绑定转移与 scope 更换。实际试点实施前以演练签收决定保留期，按分区选择启用。

### G05 移除重复的长期记忆读写 · M

- [x] 隔离桌面的候选替代在确认时批量更新两条事实。冻结源与 gmem 回执支持导出、回退和回退后的历史对账。 [运行时验收](./godex-refactor-baseline.md#g04-单桌面运行时演练)
- [x] 隔离桌面的自动采集和 `remember` 接入 gmem。验证无效证据原子拒绝、去重、任务状态丢失后恢复，以及回退后保留结果和去重键。
- [x] 隔离桌面的批量核实复用现有证据、范围和版本规则。事实版本与核实审计在同一 gmem 事务提交，回退后可用旧查询入口查看。
- [x] 隔离桌面的 Dream、撤销、人工冲突处理和到期扫描接入 gmem。验证事实和回执一起提交、丢失确认后恢复、回退和历史召回。
- [x] 隔离桌面的已核实事实可向个人收件箱提案。以来源事实版本关联候选，重试保持同一引用，审计和回退保留引用。个人收件箱沿用现有审批。
- [x] 为个人和会话长期记忆接通隔离运行时切换。个人按 tenant/owner，会话按已持久化的 owner 和 SessionRef 确定分区。验证写入与候选接受、到期、旧 ID 与路径、检索版本变更、写入栅栏及可重试反向投影。 [隔离演练](./godex-refactor-baseline.md#g05-个人与会话长期记忆运行时演练)
- [x] 个人与会话按已持久化 owner 和 SessionRef 解析分区；`godex-memory-migrate dev` 复核所有桌面、个人和已绑定会话分区。2026-11-26 停止维护旧存储回退，当前活动和已绑定分区由 gmem 承载。
- [x] 常规构建统一内嵌 gmem，删除构建标签、单桌面在线试点、在线影子召回和未用于召回的桌面事实 FTS 投影。离线评测和迁移回退命令继续可用。
- [x] 常规服务默认初始化新桌面、新个人和已绑定会话的 gmem 分区。桌面运行时按切换回执选择存储，旧偏好复制移至离线迁移。
- [x] 收紧已退出的在线兼容：会话列表不再回退到未校验的原始 JSON，旧平铺子 Agent 任务不再在启动时迁移，子 Agent 读取统一走主 `read_file` schema。仍承担回退或外部契约的 Step 路由、历史 session ID、任务看板 `root_dir` 与旧 Markdown/SQLite 分区保留到对应迁移窗口结束。
- [x] 回退窗口已结束。旧 JSON session 已批量导入 SQLite，报告逐会话核对源/目标摘要后归档原始目录；在线 session 路径删除 JSON/checkpoint 回退读取。旧 Markdown 与 SQLite 事实数据保留映射、原始审计、候选和生产数据导出入口，落库正文由 gmem 持有。
- 验收 UI/工具/Dream/导出取同一写入结果，老链接与历史仍可定位，数据清理由独立运维步骤执行。回退到最后一个支持旧格式的发布，恢复已归档的迁移映射和兼容程序。

### N01 统一跨入口访问与节点放置 · M

- [x] 用既有路由校验 `SessionRef` 的 owner node 与存储的会话 owner，公布 `session_ref_replay`，让 `Last-Event-ID` 穿过 CenterBridge 和 Relay。Web HTTP 与 Wear 入口共用 owner 节点的 turn。两进程实测和回放/隔离回归见 [N01 验收](./godex-refactor-baseline.md#n01-跨节点会话与回放)。
- 验收使用两个临时 GoDex 进程，Web/HTTP 与模拟 Wear/IM 客户端读同一 live turn，并可在 Relay 重连后继续；节点不可用显示可行动状态；跨租户失败；中心只记录必要路由和审计元数据。回退使用原路由和会话引用兼容映射。

### N02 独立 Provider 和工具执行节点 · L

- [x] **N02a 直连试点** 通过现有模型网关在独立 Provider 执行流式调用。验收用量回传、取消、错误、凭据分离和缓存能力降级。见 [N02a 配置与验收](./godex-refactor-baseline.md#n02a-独立-provider-直连试点)。
- [x] **N02a 节点放置** 在经中心 Relay 进入的已认证实时 HTTP turn 中，按 registry 节点 ID 放置 Provider 调用。每次调用重新检查用户会话、租户节点权限和节点能力。验证权限撤销、用户退出、中继中断与取消。见 [N02a Relay 配置与验收](./godex-refactor-baseline.md#n02a-provider-relay-节点放置)。
- [x] **N02b 只读工具试点** 在 `toolruntime` 通过同一放置协议按需加载远端目录清单。中心在执行和重放前复核节点 owner，工具节点复核本地导出。四进程验证响应丢失后恢复同一回执，自动化测试验证重复请求与租约过期隔离。见 [N02b 配置与验收](./godex-refactor-baseline.md#n02b-工具-relay-节点放置)。可写扩展在独立新任务里过取消恢复和并发故障门禁。
- 验收 N01 拓扑之外，增加独立 Provider/工具进程。每个角色日志明确 run id/attempt 与 actor，未授权节点不可调用，过期响应被丢弃或记录为人工待处理，断线前后避免副作用重复。测试各步可用时与不可用时的降级。回退切回本地 adapter，保留已完成回执。

## 6. M4 复用、发布和清理

### P01 外部程序使用 Go Agent 核心 · M

- [x] 交付 `github.com/tim5wang/godex/react` 试验接口。外部注入 Caller、Tool 和事件处理，支持取消及快照。GoDex 原生 Agent、Harness 和委派路径复用同一个 loop。API 与快照按试验版本固定，稳定版接口仍需实际消费者确认。 [P01/P02 验收](./godex-refactor-baseline.md#m4-复用与分发验收)
- 验收外部 `go test` 能注册 fake 工具、执行一轮、取消并恢复。用 `go list -deps` 检查不会拉入 Web、渠道或平台服务及非必需 SDK，并报告最小程序构建体积。回退停用公开 wrapper，宿主通过既有接口运行。

### P02 逐步收敛包依赖与轻量分发 · M

- [x] 独立 module 验证外部 API、取消恢复和依赖闭包。保留现有宿主的 Provider、Session、Tool 和 Delivery 契约。发布归档保留平台清单和完整二进制，加入 A03 的体积比较及可独立运行的冷启动门禁。随试验包提供最小示例、快照兼容说明及 Go 许可证。
- [x] GoDex 采用 MIT 许可证。四个平台归档加入 `LICENSE` 和由实际构建生成的第三方声明，两份文件均进入清单和 SHA-256 校验。
- [x] 含许可证的候选通过四平台包体门槛。候选 `34098db556b0` 在 macOS arm64 解包后三组 p95 均达到 A03 门槛。 [P01/P02 验收](./godex-refactor-baseline.md#m4-复用与分发验收)
- [ ] 复验最新候选的 macOS arm64 冷启动。最新候选和 A03 同机对照均出现超限。继续使用原门槛和完整冷样本。
- [x] GoDex 归档为 `min-tui v0.5.13` 保留锁定 README 的 MIT 声明并附 SPDX 标准条款。
- [ ] 正式完整二进制分发前补齐 `agent-local-voice-engine` 锁定版本的上游授权材料。
- 验收 `make verify`、本机 smoke 和 `make release DIST_DIR="$(mktemp -d)"`。对 A03 记录的可比平台，二进制大小增幅超过 5% 或冷启动 p95 增幅超过 10% 要标出主要依赖或资产与去留决策，作为试行门槛。回退到上一个可发布的兼容构建。

## 7. 跨里程碑验收场景

| 场景 | 关键断言 | 最迟验收 |
| --- | --- | --- |
| 对话编排 | owner 在 TUI 提出架构草稿目标，Agent 自行组合桌面读取与交付，Web 展示证据和用过的能力。正式提交按授权和 revision 执行，第二用户无法访问，结束后临时能力释放。 | M1 |
| 双端交付 | Web 从活跃 turn 断线后继续，Wear 看到同一交付的有界摘要。失败、审批、最终答案和产物各有可定位状态。 | M2 |
| 并行委派 | 先重试同一个请求，再中止节点并恢复。工作目录与预算隔离，迟到结果不覆盖新 attempt，用户可以验收有证据的成果。 | M2/M3 |
| 记忆迁移 | 候选、失效、已审和 scoped 数据按原权限读，影子不影响正式状态，迁移后跨用户或桌面的引用无泄漏，回退可验证。 | M3 |
| 四个节点角色 | 默认一体化通过。在入口、owner、Provider、工具分离后同一 Session 能执行与重放，凭据留在对应资源节点。 | M3 |
| 产品与包 | 从干净 module 使用最小 Go 核心；全量单二进制依旧能通过同一发布验证，数字员工任务的审计可回放。 | M4 |
