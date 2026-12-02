# GoDex 重构测量基线（A03）

> 状态：Analysis · 2026-11-22
> 源码与发布基线为 `f73451172cf5`。A03 新增本地测量入口，使用合成数据。

## 上下文与请求前缀

```sh
go test ./internal/agent -run '^TestRuntimeContextBaseline$' -v -count=1
```

每个模型配置发出 28 个请求。测试经 `Agent.RunWithOptions` 和生产 Responses 适配器打到本地 `POST /responses`，用 `llmcapture` 持久化并读取实际请求上下文和 wire 指纹。每条 `A03_CONTEXT` JSON 记录包含运行阶段、首请求标记、分段估算、共享输入项数、首个变化位置及请求耗时。连续两次运行的 56 条记录除耗时外逐字段一致。

| 阶段 | System | 工具 schema | 动态尾部 | 输入总估算 Terra / 5.1 | Wire 共享 / 当前输入项 |
|---|---:|---:|---:|---:|---:|
| 新会话首请求 | 1,539 | 5,589 | 28 | 8,195 / 8,187 | — / 2 |
| 追加第 1 轮 | 1,539 | 5,589 | 28 | 8,208 / 8,200 | 2 / 4 |
| 追加第 20 轮 | 1,539 | 5,589 | 28 | 8,455 / 8,447 | 40 / 42 |
| 连续更新进展第 1 轮 | 1,539 | 5,589 | 79 | 8,519 / 8,511 | 42 / 45 |
| 连续更新进展第 3 轮 | 1,539 | 5,589 | 79 | 8,545 / 8,537 | 48 / 51 |
| 激活工具包前 | 1,539 | 5,589 | 28 | 8,507 / 8,499 | 51 / 54 |
| 激活工具包后 | 1,539 | 5,923 | 28 | 8,880 / 8,872 | 0 / 56 |
| 手动 fast compaction 前 | 1,539 | 5,923 | 28 | 8,894 / 8,886 | 56 / 58 |
| 手动 fast compaction 后 | 1,539 | 5,923 | 28 | 9,319 / 9,311 | 0 / 60 |

估算沿用 GoDex 的文本、消息和 schema 计数。总估算包含 System、请求消息内容、工具 schema 和动态尾部，计量对象是 Agent 组装后的请求。共享输入项用 `llmcapture` 的诊断口径，按同会话、job、模型和请求来源比较。System、Tools 或 Settings 任一指纹变化时，共享项数归零。

20 个追加请求和 3 个进展更新请求都保留了上一请求的完整输入前缀。激活 `packages` bundle 增加 334 个 schema 估算 token，并改变工具指纹。短历史上手动压缩会写入摘要并保留近期原文。本样例里工具指纹未变，输入重新排列导致共享项归零，本次请求较上一轮多 425 个估算 token。该增量包含为发起下一轮加入的新对话。

| 模型配置 | Responses 缓存模式 | 完成数 | 本地首字中位数 | 本地请求耗时中位数 |
|---|---|---:|---:|---:|
| `gpt-5.6-terra` | `explicit` | 28/28 | 1 ms | 7.5 ms |
| `gpt-5.1` | `server_default` | 28/28 | 1 ms | 7 ms |

耗时和完成数来自回环 SSE 固定响应。模型名仅用于选择请求配置，首请求与后续请求按会话序号分组。SSE 无 usage，所有 Provider token 与 cache read 占比字段为 `null`，Agent 的 Provider 用量计数为空。真实端点如需对照，记录端点类型、模型、缓存能力与参数、首请求和后续请求样本数。用 Provider 返回的 usage 计算 `cache_read / (uncached_input + cache_read + cache_write)`，并记录输入和输出总计。 [现有缓存诊断](./codex-cache.md)

## Web / Wear / IM 交付

| 入口 | 本地样例已验证行为 | 当前预算 |
|---|---|---|
| Web 聊天 | 同一轮中，400 字符报告经桌面记账调用后仍可见，短收尾也保留，记账调用未渲染为工具行。 | 此用例验证内容保留，未测最长正文。 |
| Wear API | 摘要在可能时按句截断。900 字符回复在列表截断，点开详情可取回完整样例。 | 摘要 120、原始预览 140、历史列表 600、单条详情 20,000 个 Unicode 码点。 |
| IM 回复组装 | 桌面记账调用后，正文仍在前，中文短收尾附在其后。 | 组装样例验证交付顺序。 |
| 飞书 | 假客户端收到一张长 Markdown 卡片，样本文本由同一句中文重复 600 次。 | 卡片创建失败后回退的富文本按 2,600 码点分段，附件失败通知按 3,200 码点分段。 |
| 微信 | 回复发送路径会对文本分段。 | 1,200 个 Unicode 码点为单条文本的源码上限。 |
| 通用主动推送 | 发送 session 回复时走独立分段实现。 | 默认 1,200 个 Unicode 码点。 |

Wear 行记录服务端行为，Web 行使用 Chromium 和模拟接口，IM 行使用本地组装或模拟客户端。M2 的渠道预算和按回合取回方式见下方验收。 [任务拆解](./godex-architecture-governance-backlog.md)

```sh
go test ./internal/runtime/httpapi ./internal/runtime/channels ./internal/runtime/channels/feishu \
  -run 'TestWatchReplySummary|TestWatchHistoryFullTextReturnsTheUncutReply|TestReplyTextAssemblerKeepsReportWhenWrapUpFollowsRecording|TestReplySenderSplitsLongReplyPlan' -count=1
go test ./internal/runtime/channels/weixin -count=1
(cd ui/web && CI=1 corepack pnpm exec playwright test e2e/work-desktop.spec.ts \
  --project=chromium-desktop --grep 'a finished turn keeps its report visible when ledger calls follow it')
```

## 前端首次载入

`make web-bundle-check` 用 Vite manifest 汇总 HTML、JS、CSS 及静态依赖资产去重后的 gzip 字节数。路由总计包含 Shell 与该路由的静态依赖。页面内继续触发的动态加载另计。

| 路径 | 总计 KiB | 路由增量 KiB | 上限 KiB |
|---|---:|---:|---:|
| Shell | 748.2 | — | 900.0 |
| Chat | 2,260.6 | 1,512.4 | 2,304.0 |
| 编排默认页 | 773.1 | 24.9 | 1,280.0 |

编排默认页延后加载流程库后，首次载入由 1,304.4 KiB 降至 773.1 KiB。Chat 距现有门禁还有 43.4 KiB。

## 发布与空状态启动

构建环境为 macOS arm64，Go 1.26.4、Node 24.20.0、Corepack 管理的 pnpm 10.11.0、Python 3.13.7。一次 `make release` 生成同一份嵌入 Web 资产，再构建四个平台。发布目标校验了归档清单、SHA-256，并在本机运行解包后的 `godex --help`。

| 发布平台 | 二进制字节 | 归档字节 |
|---|---:|---:|
| Linux x86-64 | 80,785,570 | 26,025,484 |
| macOS arm64 | 78,557,282 | 25,636,604 |
| macOS x86-64 | 83,293,904 | 26,776,690 |
| Windows x86-64 | 81,386,496 | 25,571,980 |

在 macOS 27.2.1 arm64 上，解包后的二进制成功启动 5/5 次。就绪耗时中位数 72.9 ms，p95 为 831.7 ms。就绪时 RSS 中位数 50,656 KiB，p95 为 51,056 KiB。

每个样本独立创建空的 `HOME`、`GODEX_HOME` 和工作目录，在回环地址启动进程，从启动计至 `/api/meta` 返回版本。就绪探测间隔 20 ms，随后用 `ps` 读取 RSS。p95 取 nearest-rank，5 个样本时等于最大值。首次探测到就绪用时 831.7 ms，后四次为 68.6–73.5 ms。该测试保留操作系统的正常缓存行为，RSS 是就绪时快照。

```sh
(cd ui/web && corepack pnpm install --frozen-lockfile)
dist_dir=$(mktemp -d)
make release VERSION=v1.6.0 DIST_DIR="$dist_dir" BUILD_DATE=2026-11-22T12:58:12+08:00
tar -xzf "$dist_dir/godex-v1.6.0-mac-apple.tar.gz" -C "$dist_dir" godex-v1.6.0-mac-apple/godex
python3 scripts/measure_local_startup.py "$dist_dir/godex-v1.6.0-mac-apple/godex" --samples 5
```

## M4 复用与分发验收

`github.com/tim5wang/godex/react` 提供 Caller、工具注册、事件、取消和 JSON v1 快照。外部计算器在临时 Go module 中用公开路径测试成功，包括完成工具批次后取消并恢复。依赖闭包只有 Go 标准库、`react` 及 GoDex 的共享 loop、模型上下文和消息契约三个内部包。macOS arm64 剥离调试信息后的示例为 2,623,570 字节。现有 GoDex 客户端经适配使用同一个 loop，延续产品的事件与持久化契约。

`make verify` 通过 Go 测试、静态检查、文档构建、Web 测试及路由体积门禁。发布包通过本机空状态启动、自身节点发现、代理元数据和文件列表冒烟。`make release` 的四个平台包通过校验。GoDex 采用 MIT 许可证。归档同时校验 `LICENSE` 和 `THIRD_PARTY_NOTICES.txt`。声明从对应平台的实际 Go 依赖和 Vite 构建输出生成。npm 包缺项按锁定版本补齐，`bezier-js` 保留作者和上游 MIT 声明并附 SPDX 标准条款，`format` 保留锁定版本的版权行和作者链接的 MIT 条款。`min-tui v0.5.13` 保留锁定源码 README 的 MIT 声明并附 SPDX 标准条款。当前 Go 依赖缺项为 `agent-local-voice-engine` 的上游授权材料。独立 `react` 包已提供 GoDex 和 Go 许可证。

## 2026-11-27 重构收尾门禁

`internal/services/backend` 的非测试 Go 源码为 18,966 行，架构测试预算从 21,990 收紧到 19,000。`internal/core/workcontext` 为 11,085 行，低于 11,100 行预算。`cmd/godex` 的 `go list -deps` 结果不含离线迁移包。

本批把 Project Ledger、桌面注意力、gmem 运行时、Taskboard 执行提示和观测、Timeline/compaction、安全审计、包质量统计、LongTask 视图、上下文诊断摘要与员工模板策略按领域抽出。`domain_package_test.go` 要求这些包不反向依赖产品 backend，并对兼容适配器设置独立行数上限。会话 checkpoint 摘要、journal 合并、重放键和身份去重改由 `sessionstore` 共用实现。

验证使用 Go 1.26.4、darwin/arm64，运行指定的架构、ToolRuntime、backend、HTTP API、gmem/迁移、所有新增领域包、sessionstore 和 `cmd/godex` 包集。测试和 `go vet` 均通过。会话重载、事件重放游标和 journal 去重专项用例通过。全仓 `go test ./... -count=1` 也作为补充检查执行，不以忽略目录中的 fixture 代替上述明确包集。

| 平台 | GoDex 二进制字节 | 较 A03 增幅 |
| --- | ---: | ---: |
| Linux x86-64 | 81,957,026 | 1.45% |
| macOS arm64 | 79,585,218 | 1.31% |
| macOS x86-64 | 84,490,016 | 1.44% |
| Windows x86-64 | 82,574,848 | 1.46% |

macOS arm64 以 A03 记录的 831.7 ms 为基准，p95 上限为 914.87 ms。每组包含解包后首次运行。最初 ReAct 候选的换序对照中，两组 p95 分别为 3,843.3 ms 与 839.6 ms，A03 分别为 834.5 ms 与 830.0 ms。另一次连续对照为候选 3,938.3 ms、A03 1,149.4 ms。候选组的后续启动约 67–84 ms。独立 `GODEBUG=inittrace=1` 定位测试中，A03 也出现约 3.89 秒的首次启动，其中首次 Go 初始化日志在约 3.80 秒才出现。候选的一次 1.22 秒启动中，Go 初始化日志在约 1.12 秒才出现。已观测到的主要等待发生在可见的 Go 初始化前。现有证据无法归因到新增依赖或资产。保留全部冷样本，门禁结果仍有波动。

含 MIT 和第三方声明的候选 `34098db556b0` 三次独立解包测得 p95 为 855.6、844.4 和 866.1 ms，均在门槛内。四个平台的归档及 SHA-256 校验通过。

补齐 Web 声明后的候选 `b785dd8c508d` 四平台包体增幅为 1.31%–1.47%。单独测得 macOS arm64 p95 为 1,129.7 ms。同机交替重新解包后，候选三组 p95 为 923.3、1,038.3 和 905.2 ms，A03 为 1,361.7、887.9 和 889.2 ms。以 914.87 ms 为限，候选通过一组，A03 通过两组。保留首次启动样本，候选的冷启动门禁尚未稳定复验通过。

```sh
make react-check
make release DIST_DIR="$dist_dir"
make release-startup-check DIST_DIR="$dist_dir"
```

### 2026-11-28 Session 存量切换

本机旧 JSON session 目录包含 401 个完整会话、约 4.9 GB。切换使用
`godex migrate sessions` 一次性导入
`~/.godex/state/session-store.sqlite`，并为每个会话记录源和目标内容摘要的
幂等报告。导入结果为 401 个成功、0 个跳过、0 个失败，所有摘要一致。代表性
长会话 `web-dc810c6bf8ee4aaf` 通过 HTTP 读取到 1,088 条消息，确认历史状态可
恢复。

迁移完成后原 JSON 目录移至
`~/.godex/archive/sessions-legacy-json-20261127T174334Z`，`latest` 指针与迁移
报告保留。在线 `ListSessions`、会话打开、timeline/journal、graph 和损坏审计
路径均只使用 SQLite。附件仍按 session ID 保存在 `sessions_dir` 下的
`attachments/` 子目录。

切换后的认证 API 验收返回 401 个会话，代表性长会话恢复为 1,088 条消息、
20 个 turn 和最多 200 条 timeline。首次冷启动曾因 macOS launchd 对会话
工作目录执行 `getcwd()` 而阻塞。服务单元不再设置 `WorkingDirectory`，
`GODEX_PROJECT_DIR` 继续标识项目。工作区根句柄的目录探测和打开使用 2 秒
边界，异常文件系统只会让该工作区的文件工具暂时不可用，不会阻塞会话恢复。
同一长会话的复现从超过 120 秒无响应降为 2.25 秒完成打开。

```sh
godex migrate sessions \
  --from "$HOME/.godex/sessions" \
  --to "$HOME/.godex/state/session-store.sqlite" \
  --report "$HOME/.godex/state/session-migration-report.json"
```

## M2 验收

### 交付与版本

Web、Wear、IM、TUI、Cron、Heartbeat 和工作桌面使用会话保存的交付选文。兼容已有消息时间线。Wear 首屏摘要为 120 个 Unicode 码点，`GET /watch/sessions/{id}/turns/{turnID}/delivery` 可在同一设备授权下取全文。IM 成功回复的首段最多 300 个码点，余文由同一渠道续发，续段重试沿用已成功的首段。审批和错误保留独立状态。TUI 可用 `/delivery [turn-id]` 查看保存的正文、审批和引用。Wear 验收包含服务端协议和 Debug APK 构建。

架构交付卡随预览在 SQLite 原子写入。工作桌面可从最近的交付卡或事件详情回到证据。客户端使用 `schema_version=1` 的受限表单确认发布或撤回，提交带上期望修订和幂等键。未知组件按摘要呈现。Wear 和 IM 从同一交付保留正文或可读摘要。

GoDex 的事件与展示结构采用边缘映射。回合 ID 和完成状态分别对应 AG-UI 的 run 标识与完成事件。重放以 GoDex 的游标和已保存交付为准，草稿卡可映射为带版本的 `CUSTOM` 事件，刷新可由 `STATE_SNAPSHOT` 恢复。 [AG-UI 事件](https://github.com/ag-ui-protocol/ag-ui/blob/main/docs/spec/1.0/schema.mdx)

A2UI 的 `createSurface` 和 `updateComponents` 可以映射到架构预览的证据 ID 与客户端表单。动作的数据边界仍由 GoDex 保持，版本、修订、拥有者和幂等键由既有提交 API 校验。当前 Web 使用项目的 `UiCardView` 和内部 schema v1。 [A2UI v1.0](https://github.com/a2ui-project/a2ui/blob/main/specification/v1_0/docs/a2ui_protocol.md)

### 前缀与真实用量

A03 的 56 个请求中，schema 与工具目录合计估算中位数为 4,516，较最初的 6,099 下降 **26.0%**。默认会话把任务板和 `ui_card` 分别放到 `task_board` 与 `delivery` 按需加载，已有显式激活集合仍可恢复。两种模型配置都通过了连续 20 轮的前缀断言。任务范围内能力的选择、披露和释放由 B03 及 M2 定向用例校验。

真实请求使用配置 `deepseek.deepseek-v4.1-flash`，端点适配器为 Responses。每组请求 1 次起始轮及 5 次追加，同一版本 prompt，变更项为预加载或按需披露策略，题目为相同的合成算术题。12 个回答均通过断言，下面的命中率取追加请求，避免复用缓存的起始请求影响对比。

| 工具策略 | 整组 Provider 输入 | 整组输出 | 追加单次输入中位数 | 追加缓存读取占比 |
| --- | ---: | ---: | ---: | ---: |
| 预载任务板与交互卡 | 49,269 | 25 | 8,233 | 97.01% |
| 按需披露 | 39,705 | 27 | 6,639 | 97.17% |

DeepSeek 的样例中单次追加输入中位数下降 19.4%，缓存读取占比上升 0.16 个百分点。回环测试使用的两种模型配置只提供前缀指纹，Provider 实测结果仅适用于上表配置。真实模型的三条架构交付样例另由 `TestLiveDesktopArchitectureDelivery` 验证。

```sh
go test ./internal/agent -run '^TestRuntimeContextBaseline$' -v -count=1
GODEX_M2_CACHE_PROFILE=deepseek.deepseek-v4.1-flash go test ./internal/agent -run '^TestLiveRuntimeContextDeliveryCache$' -v -count=1
```

### 具名员工和 FlowRun

每个桌面可绑定一个员工。用已认证的桌面 API `POST /v1/work-contexts/{id}/employee` 创建，提交 `name`、`template_id`、`task`、`project_id`、`acceptance` 和 1 至 50 次的 `run_budget`。可加 `every_seconds` 设置固定间隔，最短 60 秒。首期使用显式 GoDex 模板及有限的本地和任务板工具。按创建时解析的模板版本启动，继续使用会话现有权限审批。预算以持久化的运行预留计数，重复键复用原运行。Cron 已启用时会处理到期计划和未派发的预留。运行中、审批等待和可恢复中断时自动触发暂缓，跳过的间隔不会积压一批重复派工。

桌面概览显示员工、运行次数和最新执行对话。立即运行等同于带 `Idempotency-Key` 的 `POST /v1/work-contexts/{id}/employee/runs`。停止新工作可在概览停用，也可对员工 API 提交 `PATCH {"enabled":false}`。原任务及验收证据可继续查阅。回合、Job、会话交付和任务板执行各自沿用已有恢复和人工验收路径。

给桌面授权一个 FlowRun 时，本机操作员通过 `POST /v1/work-contexts/{id}/resources` 添加 `kind=flow_run`、本机 `node_id` 和形如 `flow://<flow-id>/<version>/<digest>` 的资源。已发布版本的 digest 可从流程版本 API 读取。桌面主 Agent 按任务选择 `desktop_flow_run` 后才出现 schema。每个回合至多启动一次，单次运行最多 8 KiB 输入、120 秒、8 个节点和 2 个纯模型节点。允许人工节点及声明式分支，流程的人工任务队列、取消与调度沿用现有入口。会话回执和交付引用定位原运行。FlowSession 输出携带可按 journal sequence 重放的引用，LongTask 交付引用绑定原会话及工作流。预算回执复用现有计量，以带单位的 `limit` 和 `used` 呈现流程时限、FlowSession lane 截止时间与 LongTask 迭代次数。FlowRun 的会话关联保存在运行记录中。

### 离线试点对照

同一任务的手动派工对照使用相同模板、虚拟 Provider 和清单，人工批准后提交验收。回放不包含真实用户或外部推送。人工介入按实测的批准和验收操作计数，另列人工发起动作。

| 场景 | 回放结果 | 人工发起 | 人工批准 / 验收 | 模型请求 |
| --- | --- | ---: | ---: | ---: |
| 原桌面派工 | 创建卡、派工、审批与验收通过 | 2 | 1 / 1 | 3 |
| 员工手动运行 | 重复触发命中同一 run，最终交付可查 | 1 | 1 / 1 | 3 |
| 员工定时运行 | 经过模拟 Cron 时钟，重复 tick 只留一条 run | 0 | 0 / 1 | 2 |
| 审批卡住 | 同一审批和执行在重启后可定位。等待期间的到期 tick 未重复派工 | 0 | 归入手动运行 | 0 |
| 预算耗尽 | 拒绝新预留和模型运行 | 1 | 0 / 0 | 0 |
| 停用 | 手动触发被拒，定时 tick 保留历史 | 1 | 0 / 0 | 0 |

员工回放中发生的 1 次审批等待恢复成功，2 次交付均可定位并完成人工验收，重复触发产生 0 次额外模型运行。用量按请求数记录。真实使用中的每任务推送、等待时长、Provider 计费、恢复率及证据访问率仍需在试点运行中测量。

```sh
go test ./internal/services/backend ./internal/runtime/cron -run 'TestWorkEmployee|TestCronDispatchUsesItsClock' -v -count=1
go test ./internal/services/backend -run 'TestBoundDesktopReview|TestDesktopFlowPins|TestFlowSessionLLMResultBeforeCheckpointReplaysAfterRestart|TestFlowSessionTurnInterruptSkipsOldWorkAndFencesLateResult|TestFlowSessionServiceSideEffectReplayUsesStableIdempotencyKey' -count=1
```

### 发布风险简报试点

在工作桌面概览中添加「发布风险简报」员工，选定证据所在的任务板项目，然后提供本次发布范围、版本和证据文件路径。员工先在无项目工具的回合核对交办范围。需要人决定时，工作桌面显示问题，提交回答后会续做原任务。需要修改代码或执行测试的交办显示「待转交」，用户可将原要求发送到桌面的主对话。岗位范围内的任务沿原任务卡及执行对话自动推进，范围核对和执行共用五个回合的上限。交付正文非空且每条原验收要求都已附证据时，任务进入人工验收。验收后可编辑交付风格和可复用流程，供下次交办使用。

接口沿用员工的运行入口。传入 `{"input":"本次工作资料"}` 启用这条交付流程。回答、查看交付、验收及保存偏好分别使用该运行下的 `POST /answer`、`GET /delivery`、`POST /accept` 和 `PUT /learning`。在途步骤与回答由持久记录恢复，Cron 负责补偿未及时唤醒的工作。进程停止时仍在执行的工具回合沿用 `runtime.recovery.auto_resume_interrupted_turns` 设置。

## G01 gmem 内嵌验收

以下 G01 至 G05 章节记录当时的试验及验收命令。现行构建已默认内嵌 gmem，在线影子召回与单桌面试点环境变量已移除。迁移后的桌面通过迁移回执解析索引和存储，个人与会话分区通过各自的切换标记解析。

试验以 `gmem_probe` 标签编译，通过宿主注入 fake LLM。GoDex 先校验认证 owner 和桌面归属，再按 tenant、owner、desktop 的组合选独立 SQLite 文件。个人库使用 gmem `user` scope，桌面库使用 `project` scope。默认构建的依赖与二进制检查均未出现 gmem 包。试验路径使用临时数据库。

| 验证项 | 结果 |
| --- | --- |
| 首轮模块固定 | `v0.0.0-20261121052334-34d58e44a9de` 对应 `34d58e44a9dec234cc944ab28df6e619d73c8cfd`。空模块缓存从公开 Go 代理取得相同校验和。 |
| SQLite 组合 | GoDex 继续选用 `modernc.org/sqlite v1.49.1`，链接的 SQLite 为 3.53.0。gmem schema 9 可打开、写入、关闭、重开，FTS5、WAL 和外键通过检查。 |
| 分区 | 6 个库覆盖同租户不同 owner、同名用户在另一租户、同 owner 两桌面和他人桌面。重开后本库召回 6/6，跨库召回、已知 ID 读取和版本历史均为 0 命中。6 个关库文件各一条记录，共 1,449,984 字节，平均 236 KiB。 |
| 构建体积 | macOS arm64、Go 1.26.4、`CGO_ENABLED=0`、`-trimpath -ldflags '-s -w'`。同一份嵌入 Web 资源，默认 GoDex 79,382,818 字节，临时强制链接试验入口 80,339,938 字节，增量 957,120 字节（1.21%）。 |

体积对照通过临时 `go build -overlay` 在 `cmd/godex` 增加一段由环境条件控制的代码，引用 `OpenGmemProbe`、`Remember`、`Recall`、`Close` 的函数地址，确保链接器保留实际依赖。链接后的二进制通过 `--help` 冒烟。

### 上游需求及后续放行条件

| 项目 | 固定版本实测与处理 |
| --- | --- |
| G1 分区 | 相同 scope、相同正文的原始写入在两个 namespace 返回同一 episode ID。共享单库需要 tenant/owner/desktop 分区键贯穿 ID、Get、History、FTS、向量、图和维护操作。G02 先按独立库规划映射，并把小库固定成本纳入容量估算。 |
| G2 稳定身份、版本和来源 | 结构化写入按 scope、kind、正文派生 32 位摘要 ID。同内容、同时间重放维持 v1，改时间可产生 v2，改正文产生新 ID。结构化写入缺少 `SourceEpisode`，原始抽取保留 episode 引用，门面的 History 返回版本和有效时间字段。需要以外部 ID、来源、有效时间、期望版本和幂等键做原子结构化导入，才能复现 GoDex 的审阅、修改及两条同正文不同来源的记录。 |
| G3 失效和只读 | `Forget` 写入失效时间并保留历史，Prune 默认保留 Invalidated。默认 `Recall` 仍会从词法结果取出失效条目。试验显式传入 `AsOf`，验证失效后不可召回及失效前仍可回溯。该路径全量读取分区，在线接入前需让各召回通道在候选截断前过滤失效记录，并能按 ID 读取历史版本。 `NoTouching` 当前未从门面传递，带或不带该标志的实测都未改变已有召回计数和版本。正式影子召回应有可测试的只读契约，或使用一致性快照。 |
| G4 召回质量 | fake LLM 通过宿主接口抽取中文实体，中文短查询和英文别名样例有命中，无答案样例返回空。G03 采用相同语料验证来源、有效时间、排序和降级，另测索引体积、请求量和延迟。 |

G03 比较基线使用 `examples/memory-recall-eval` 原始 48 条数据、40 个查询，语料 SHA-256 为 `220378819a22508d5125d23e65b0e5b4274d9f180070433a95a90704ac45779d`。以其中 20 个 holdout 查询对照，工作桌面和个人召回的 Recall@5、无答案准确率均为 1.00，越权命中为 0，返回项精确率均为 0.9412，MRR 分别为 0.9688 和 1.0000。G03 放行需保持这些正确性指标，并核对证据和状态。单次本机 holdout p95 分别为 0.678 ms、3.548 ms，延迟使用同机配对测量。评测未调用真实模型。

```sh
GOWORK=off go test -mod=readonly -tags=gmem_probe ./internal/services/backend -run '^TestGmemProbe' -v -count=1
GOWORK=off go test ./internal/core/memory ./internal/core/workcontext ./internal/services/backend -count=1
GOWORK=off go run ./examples/memory-recall-eval -label g01-legacy
```

### G01 召回修复复验

gmem 的 `7be8d2c` 在 SQLite 词法和向量排名截断前按 scope、类型及有效性筛选。图通道按请求类型查找记忆。历史召回按候选 ID 批量读取对应版本，召回计划说明未版本化向量的跳过原因。普通召回和 `NoTouching` 都走只读路径。早期通过临时 Go workspace 验证，默认召回在 Forget 后无命中，失效前的证据仍可回溯。该行为已纳入发布版本的探针测试。 [G03 发布依赖复验](#g03-发布依赖复验)

### G02 离线分区映射与导入

离线命令接受一份由操作者确认归属的冻结快照。将 `memory_dir` 复制到快照里，保留 Markdown 时间戳，然后暂停对该副本的修改。个人目录以现有 `PersonalManager` 的路径规则解析，会话目录使用已保存的 canonical 会话 ID，owner 与 tenant 取自既有会话绑定。桌面使用同一 owner 下 `GET /v1/work-contexts/{id}` 返回的详情 JSON。清单和所有相对路径位于同一个快照根目录内。此入口仅供本机离线执行，清单中的归属是导入依据。应按同一快照时间核对源文件、桌面事实和会话绑定。

```json
{
  "workspace_id": "workspace-a",
  "frozen_at": "2026-11-22T12:00:00Z",
  "memory_root": "memory",
  "partitions": [
    {"kind": "legacy"},
    {"kind": "personal", "tenant_id": "tenant-a", "owner_id": "alice"},
    {"kind": "session", "tenant_id": "tenant-a", "owner_id": "alice", "id": "web-chat"},
    {"kind": "desktop", "tenant_id": "tenant-a", "owner_id": "alice", "id": "desktop-1", "facts_file": "desktop-1.json"},
    {"kind": "personal", "tenant_id": "tenant-b", "owner_id": "alice", "excluded": true}
  ]
}
```

| 源 | 目标与状态 |
| --- | --- |
| 工作区根目录 | 独立 `global` 库保留来源证据。待归属旧资料不进入召回。 |
| tenant 与 owner 的个人目录 | 独立 `user` 库。已提升的桌面来源按同一 tenant、owner、桌面下的 fact ID、版本及适用范围复核。 |
| 已确认 owner 的会话目录 | 独立 `agent` 库。相同 legacy 会话目录只接受一份归属。 |
| 工作桌面 | 独立 `project` 库。确认且有效的 fact 写入词法索引，来源保留原 fact 版本、审阅与适用范围字段。 |
| 待审、失效、归档或仅手动使用的内容 | 已落库的旧记录保留来源证据，待审 Markdown 候选、抑制和审计文件仅对账计数与摘要，原件留在冻结副本。已删除正文不从旧审计快照重新导入。 |
| 显式排除的分区 | 生成本地对账数据，跳过目标库。 |

清单的 dry-run 输出源路径和摘要、分区状态计数、缺失、冲突及 `mapping_hash`。导入目录须在冻结快照树之外，父目录须已存在。每次导入需要传入已核对的 hash，改变快照内容会改变 hash。有缺失或冲突时，导入在创建目标之前停止。

```sh
GOWORK=off go run -mod=readonly -tags=gmem_probe ./cmd/godex-memory-migrate -manifest "$snapshot_dir/manifest.json"
GOWORK=off go run -mod=readonly -tags=gmem_probe ./cmd/godex-memory-migrate -manifest "$snapshot_dir/manifest.json" -import-dir "$offline_dir" -expect-hash "$mapping_hash"
```

每个分区在临时 SQLite 内用一个事务写入来源 episode、记忆、词法索引及导入回执。校验关闭后的主库可读回回执，再原子发布到 `$offline_dir/$mapping_hash/`。重跑同一清单时复用已发布的库；已有其他文件会阻止覆盖。进程被强制终止遗留的 `.partition-*` 是私有暂存目录，可在所有导入进程退出后移除。回退移除独立离线目标目录，旧读写仍走原有入口。

目标 ID 由分区和原 ID 派生，同正文不同来源保持独立。G02 只投影冻结点的已知版本为 gmem v1；原桌面版本写入来源记录，Markdown 审计历史由原始冻结档案保留。影子读取以固定 `AsOf` 解释有效期，桌面适用范围继续由 GoDex 校验。正式切写、历史回放和反向投影在后续试点验证。

```sh
GOWORK=off go test -mod=readonly -tags=gmem_probe ./internal/services/memorymigration -run 'TestMigration|TestImportPartition' -v -count=1
```

合成快照测试覆盖旧 Markdown、中文、同正文不同来源、待审、过期、已清理、敏感分区、跨分区不命中及旧读兼容。第二分区故障后恢复，三次重跑的报告和数据库摘要相同。取消、哈希不符和坏记录均验证了发布边界。

### G03 离线影子召回评估

`memory-recall-eval -gmem-shadow` 在临时目录用 G02 的同一导入器构建个人、会话、桌面快照。会话使用独立旧目录、检索和 gmem 库。同一轮配对评测向现有召回和 gmem 词法召回传入相同查询，按原证据 ID 对比分数。影子路径固定 `AsOf`，校验返回项对应的原 ID、来源、桌面版本、适用范围、状态和有效期。报告记录每条查询结果及来源证据。

```sh
GOWORK=off go run -mod=readonly -tags=gmem_probe ./examples/memory-recall-eval -gmem-shadow -label g03-pinned
GOWORK=off go run -mod=readonly -tags=gmem_probe ./examples/memory-recall-eval -gmem-shadow -corpus examples/memory-recall-eval/testdata/entity-corpus.json -label g03-alias
GOWORK=off go test -mod=readonly -tags=gmem_probe ./examples/memory-recall-eval ./internal/services/memorymigration -run 'TestShadow|TestMigration|TestImportPartition' -count=1
```

下表是经临时 Go workspace 链接的 `7be8d2c` 与现有路径在同一进程中的一次配对结果。主语料沿用 G01 的 48 条记录、40 条查询及 SHA-256，表中每个入口统计相同的 20 条 holdout 查询。精确率以实际返回项为分母。

| 入口 | 路径 | Recall@5 | 精确率 | MRR | 无答案准确率 | p95 / ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 桌面 | 现有 | 1.0000 | 0.9412 | 0.9688 | 1.00 | 0.602 |
| 桌面 | gmem | 0.9375 | 0.2830 | 0.9375 | 0.75 | 0.711 |
| 个人 | 现有 | 1.0000 | 0.9412 | 1.0000 | 1.00 | 2.274 |
| 个人 | gmem | 0.9375 | 0.2830 | 0.9375 | 0.75 | 0.769 |
| 会话 | 现有 | 1.0000 | 0.9412 | 1.0000 | 1.00 | 2.441 |
| 会话 | gmem | 0.9375 | 0.2830 | 0.9375 | 0.75 | 0.814 |

冻结集的越权或失效命中、证据错误和模型调用均为 0。每个实际查询过的影子 SQLite 文件在关库后逐字节相同，源清单摘要及桌面 Dream 状态、水位未发生变化。另一会话的专属标记在原会话为 0 命中，在自己的分区为 1 命中。连续修订测试核对新旧快照、稳定 ID 和到期边界。

本次 gmem 分区各为 364 KiB。个人和会话旧 sidecar 分别为 124 KiB、140 KiB，Markdown 文件另计。桌面旧库约 4.59 MiB，含 WAL、两个桌面及其他工作桌面数据。p95 包含返回项的来源读取，统计不含快照构建和开库时间。

词法差异可复现。冻结集的 PostgreSQL VACUUM 无答案查询返回了两条无关结果，`apply_memory_verification` 原子回写查询漏掉目标条目。gmem 分词会把下划线标识符拆开，并把正文的 CamelCase 标识符保留为一个词。现有测试目录 `entity-corpus.json` 的 10 条查询中，桌面 Recall@5 从 1.0000 降到 0.5714。只存在于目录的 `memory_registry`、`find_references` 和“记忆台账”在 G02 正文投影中缺少对应词条。当前候选采用 gmem 的 bigram OR 匹配和 BM25，没有现有的桌面目录展开。

`quality_passed` 按入口和切分记录门槛。冻结 holdout 要求 Recall@5 与无答案准确率为 1、精确率至少为 16/17，MRR 至少维持 G01 的桌面 31/32、个人 1；会话使用个人阈值。另要求隔离、来源和状态检查通过。公开固定版本与本地修复均未达到冻结集质量门槛。G03 此轮完成离线评测，G04 切写仍需候选排名、无答案判断与目录证据投影通过复验。

### G03 召回改进复验

gmem 本地 `bc8c667` 在词法通道验证候选的查询证据，再按候选预算返回。普通词片段需要足够的不同词证据和同查询相对相关性，显式标识符要求对应的整体匹配。查询侧兼容旧索引中的 CamelCase 和 snake_case 两种写法，同时保留完整路径与标点边界。两种标识符的词片段、大小写转换和扩展都在词法通道内处理，继续使用现有 FTS 数据格式。

G02 映射 v2 将标题和审阅过的别名放入词法文档，原正文和版本仍由 G02 的记忆及来源 episode 保留。桌面详情 JSON 可附带同一个冻结副本内的 `memory_entities` 数组，数据由该 owner 的实体目录导出。只有当前 fact 版本和适用范围核对通过的别名进入索引，歧义名称按同一桌面分区排除。episode 保留实际索引的别名、实体 ID 与版本。新增索引字段进入映射摘要，v2 产物按新的 hash 单独发布。

在相同的冻结主语料上，用 G01 临时 workspace 链接 gmem `bc8c667` 后，个人、会话和桌面各 20 条 holdout 查询都满足冻结门槛。隔离命中、证据错误和模型调用均为 0。以下数值是本次本机对照，旧值来自上一节的本地 gmem 基线。

| 指标 | `7be8d2c` + 投影 v1 | `bc8c667` + 投影 v2 |
| --- | ---: | ---: |
| 主语料 holdout Recall@5 | 93.75% | 100% |
| 主语料 holdout 精确率 | 28.30% | 94.12% |
| 主语料 holdout MRR | 0.9375 | 1.0000 |
| 主语料 holdout 无答案准确率 | 75% | 100% |
| 桌面别名集 Recall@5 | 57.14% | 92.86% |
| 桌面别名集精确率 | 71.43% | 100% |

主语料全量 Recall@5 为 98.44%，开发集的 macOS OCR 查询仍缺一条补充证据。别名集的四个目录别名均恢复召回，歧义和外桌面别名仍为空。剩余漏召回是有来源的一跳子模块。多轮语料三项准确性指标均为 100%。意图语料 Recall@5 和无答案准确率均为 100%，桌面精确率为 68.18%，说明同主题的不同任务意图与近重复证据仍需区分。下一轮按同适用范围和源版本投影目录关系，并在截断前对查询意图及近重复结果做配对验证。

```sh
g03_workspace=$(mktemp -d)
GOWORK="$g03_workspace/go.work" go work init "$PWD" "$PWD/../gmem"
GOWORK="$g03_workspace/go.work" go run -tags=gmem_probe ./examples/memory-recall-eval -gmem-shadow
GOWORK="$g03_workspace/go.work" go run -tags=gmem_probe ./examples/memory-recall-eval -gmem-shadow -corpus examples/memory-recall-eval/testdata/entity-corpus.json
```

线上依赖以公开版本固定。本地 gmem 修改通过临时 workspace 交叉复验。

### G03 一跳关系与意图排序

G02 映射 v3 的桌面快照可附带 `memory_entity_relations`，内容来自同一 owner、桌面的实体关系目录。导入时只接受活动的 `part_of` 关系，两端实体和关系证明均需匹配冻结时当前有效的事实、版本及适用范围。验证后的目录与事实保存在同一个 gmem 分区，经分区标识、scope、内容摘要和冻结时间校验后读出。原始目录和关系记录留在冻结快照。

`memory-recall-eval -gmem-shadow` 并行呈现三条评测路径。原始 gmem 排名继续记录为 `<入口>/gmem`，`<入口>/gmem-ranked` 用同一批词法候选和同分区的一跳证明记录，复用 GoDex 的目录、意图与去重排序。词法候选和补读的证明各最多 20 条，最终上限 5。只从本次查询明确匹配且无歧义的实体展开一跳，补读项也需满足相关性筛选。结果解释保留命中的关系 ID、事实 ID 和事实版本。去重保留适用范围、事实类型、否定和参数不同的证据。

| 数据集 | 指标 | 原始 gmem | 一跳补召回与重排 |
| --- | --- | ---: | ---: |
| 冻结 holdout，三个入口 | Recall@5 | 100% | 100% |
| 冻结 holdout，三个入口 | 精确率 | 94.12% | 100% |
| 桌面别名集，10 条查询 | Recall@5 | 92.86% | 100% |
| 意图集，每个入口 12 条查询 | 精确率 | 68.18% | 100% |
| 多轮集，每个入口 20 条查询 | Recall@5、精确率 | 100% | 100% |

同进程使用本地 gmem `bc8c667` 测得上述结果，无答案准确率保持 100%，越权或失效命中、证据错误和模型调用为 0。桌面冻结 holdout 的 p95 在单次本机样本中为 0.727 ms 与 0.811 ms。另一组用未出现在既有语料中的模块名验证了失效、跨适用范围、旧证明版本、禁止二跳和冻结时间边界。

开发集的 macOS OCR 查询仍缺一条补充证据。已有标注集的成绩用于回归，扩大在线试点时用独立反馈验证泛化。

```sh
GOWORK=off go test -mod=readonly -tags=gmem_probe ./examples/memory-recall-eval ./internal/services/memorymigration -run 'TestShadow|TestCatalog|TestAliases' -count=1
```

### G03 单桌面在线影子召回

以 `gmem_probe` 构建试点进程，通过启动环境选择一个已有桌面的 tenant、owner 和 ID。入口沿用已绑定桌面的实时会话与现有记忆策略。普通构建默认关闭。清除启动变量并重启即可停用。

```sh
GODEX_GMEM_SHADOW_DESKTOP='{"tenant_id":"tenant-id","owner_id":"user-id","desktop_id":"desktop-id"}' \
  go run -tags=gmem_probe ./cmd/godex serve
```

两路使用同一次正式召回已授权、已过滤状态与时效的事实快照。影子在后台把事实投影到临时内存 SQLite，从 gmem 词法候选和同桌面一跳证据中用 GoDex 排出前五条。模型继续收到正式路径的结果。影子预算为每个服务同一时刻一个样本、100 条事实、256 KiB 事实数据和两秒 SQLite 操作期限。服务忙或超预算时跳过样本。日志记录各路命中数、重合数、排序是否一致和耗时，正文、查询和事实 ID 留在内存。

本机用临时 Go workspace 链接 gmem `bc8c667`，使用独立 `godex serve` 进程、临时数据库及可控 SSE 上游。默认启动无采样。启用后，经真实 HTTP 会话和模型请求采样单一桌面，两路各返回一条且重合。同用户的另一桌面未采样，两个模型请求各自收到原平台的同桌面事实，试点前后源事实相同。单样本正式召回 0.37 ms，影子内存投影 11.63 ms，影子召回 2.24 ms。自动化覆盖已绑定会话、无效配置、候选过滤、到期边界和预算。

本轮词法索引使用事实标题与正文，实体目录用于同桌面一跳证明及排序。离线 v3 的已审阅别名投影仍由冻结评测检查。重合率用于发现两路差异，质量门槛仍以标注语料及独立反馈验收。

### G03 发布依赖复验

gmem 的 `v0.1.0` 对应合入前的 `34d58e4`，`v0.1.1` 对应合入有效性筛选和词法排序修复后的 `bc8c667`。两个标签均在全新的模块缓存中通过公开 Go 代理及校验服务下载，并核对提交。GoDex 固定 `v0.1.1`。探针使用默认召回验证撤回后过滤，并以显式 `AsOf` 验证历史证据。 [gmem 标签](https://github.com/tim5wang/gmem/tags)

用 `GOWORK=off` 构建评测和 `godex serve`。主语料的冻结 holdout、桌面别名、意图和多轮语料的重排路径均达到各自门槛，所统计的 Recall@5、返回项精确率和无答案准确率均为 100%，越权命中和证据错误均为 0。临时进程经真实 HTTP 会话复验单桌面在线影子，双路各命中一条且重合。另一桌面无影子样本，源事实一致。

```sh
GOWORK=off go test -mod=readonly -tags=gmem_probe ./internal/services/backend ./internal/services/memorymigration ./examples/memory-recall-eval -count=1
```

### G04 桌面事实切写与反向投影演练

在私有临时目录对 `work-contexts.sqlite` 的一致性副本选择一个桌面。以下命令复用同一操作 UUID。先从 `prepare` 返回的 `projection.mapping_hash` 取得核对值，再提交切换。重启或命令响应丢失后可按操作 UUID 查询回执。

```sh
go build -tags=gmem_probe -o "$scratch_dir/godex-memory-migrate" ./cmd/godex-memory-migrate
trial=(-desktop-db "$scratch_dir/work-contexts.sqlite" -tenant "$tenant_id" -owner "$owner_id" \
  -desktop "$desktop_id" -operation "$operation_uuid" -trial-dir "$scratch_dir/trial")
"$scratch_dir/godex-memory-migrate" cutover prepare "${trial[@]}"
"$scratch_dir/godex-memory-migrate" cutover commit "${trial[@]}" -expect-hash "$mapping_hash"
"$scratch_dir/godex-memory-migrate" cutover status "${trial[@]}"
"$scratch_dir/godex-memory-migrate" cutover change "${trial[@]}" -change-file "$fact_change_file"
"$scratch_dir/godex-memory-migrate" cutover rollback "${trial[@]}"
```

`prepare` 在旧库事务内冻结指定分区并保存事实摘要。SQLite 触发器阻止该桌面的旧写入，包括其他连接和后台的事实更新。其他桌面继续写入和到期处理。备份保存冻结事实及来源版本，G02 在独立投影文件内落库。切换时核对冻结源、备份、映射和导入回执。仅已冻结的准备阶段可用 `cancel` 取消。

`change` 接收包含 `request_id`、`if_version` 和完整 `after` 事实字段的 JSON。新事实的 `if_version` 为 0，初始状态为 `candidate`。每次有效变更递增旧事实版本，确认需要来源与观察时间。试点将操作回执、版本、词法索引和日志在同一 gmem 事务提交。重复请求返回原回执。撤回和失效关闭对应 gmem 版本的召回窗口。

`rollback` 用源库写锁同步 gmem 写入与反向投影。它检查冻结摘要、变更顺序和 gmem 当前与历史版本，再在一个事务内写回事实并恢复旧写权威。无法对账的 gmem 记录会生成 `coordination-*.json`，此时冻结持续有效。冻结备份、gmem 文件和历史回执均可保留。

`TestDesktopCutoverRehearsal` 覆盖两个数据库连接、备份失败、切换前目标丢失、切换和写入及回退响应丢失、失败写入的事务回滚、跨 owner 与租户隔离、两个会话的主绑定转移以及事实适用范围变更。另用独立迁移命令进程在临时副本重跑准备、切换、审阅和回退，确认冻结期间来自另一连接的旧写入被拒绝，回退后新事实可读。

### G04 单桌面运行时演练

用相同的 `gmem_probe` 构建 `godex`，在隔离实例的 `StateDir/work-contexts.sqlite` 对一个桌面执行上节的 `prepare`。为该实例设置 `GODEX_GMEM_FACT_CUTOVER`。此值为 JSON，字段 `tenant_id`、`owner_id`、`desktop_id`、`operation_id` 和 `trial_dir` 必须对应同一次准备操作。试点目录使用私有权限的绝对路径。准备完成至提交前仍可读冻结的事实。提交后，正常 HTTP 和 `work_context` 工具使用共享的事实读写入口。写入按源库回执在锁内重新确认范围与切换状态，事实和 gmem 日志同事务提交。自动召回按已确认状态与有效截止时间筛选，从 gmem 回执读取并沿用 GoDex 排序。已提交的分区在目标丢失或未配置时返回错误。

已提交状态执行 `cutover export` 并传相同的 `trial` 参数，可把当前事实及可定位的历史状态导出为 `DesktopSnapshot`。按上节执行 `rollback` 后，下一次读取恢复 SQLite 权威。操作日志和 gmem 文件供对账与保留。

`TestWorkContextHTTPFactCutover` 验证 HTTP 创建、确认、候选注意事项、召回、重启和回退。测试核对 export 与读取的版本，故意移走投影后确认读写都报错，并验证 owner、租户及另一桌面隔离。另以独立 `godex serve` 与迁移命令进程在空目录完成带认证的创建、审阅、召回、导出、重启和回退，重启及回退后的事实版本一致。

候选可以引用本桌面中范围、主语和谓词一致的旧事实。确认候选时，gmem 同事务写入新确认版本和旧事实的替代版本，两个回执共用 `batch_id` 和 `effective_at`。同一生效时间保证按时点召回时两条事实在同一秒完成替换。并发提交同一旧版本时只有一次成功。回执可通过 `cutover audit` 以原试点参数导出，回退后仍可用冻结备份对账。测试覆盖跨桌面拒绝、批次中第二项失败时撤销第一项、召回、重启及回退后再次导出。独立的认证 HTTP 与迁移进程也通过了替代、审计和回退验证。

单桌面的自动采集和 `remember` 使用同一个写入口。观察事实、去重键和采集结果在 gmem 同事务提交，SQLite 保管任务租约和输入证据。若提交后 SQLite 未收到完成状态，过期租约恢复时使用原回执，即使这是最后一次尝试也无需重跑模型。回退在源库事务中恢复去重键和采集结果。`TestDesktopCutoverCaptureRecovery` 在 gmem 提交后注入完成状态写入失败，分别核对重启恢复和直接回退。

批量核实使用同一事实快照验证范围、原始工具证据和期望版本。gmem 同事务提交所有版本与核实审计。`cutover audit` 可见采集结果及核实证据，回退将两者恢复到原查询入口。隔离测试用同批确认和替代验证连续版本，并注入旧版本确认整批不提交。

Dream 从 gmem 获取桌面当前事实及增量变更，SQLite 保管扫描水位、租约和原始模型输入。版本校验、事实变更和 Dream 回执在同一 gmem 事务完成，SQLite 据此更新任务、问题列表和摘要。测试在 Dream 完成、撤销和人工冲突决议后分别注入 SQLite 确认丢失，核对重试、回退和原有证据。回退保留未处理的新增证据，已处理的证据和 Dream 派生修改无需重复处理。撤销恢复已核实事实时保留其 ID 和核实时间，必要时用新 gmem ID 开始投影。回归测试核对 gmem 秒级历史召回的可见边界。到期扫描重复执行只会标记一次。

已核实事实可从原 HTTP 入口提案到个人收件箱。gmem 保存来源事实版本与候选指纹的关联。同一提案重试沿用指纹，接受候选时仍检查来源版本及有效性。审计保留关联，回退恢复最后一次关联。HTTP 验证覆盖提案、重试、通过本地测试 Provider 完成 Dream 以及回退后导出回执。独立的 `godex serve` 和迁移命令进程在空目录中通过带认证的提案、重试、重启、召回、回退和审计。

隔离桌面保留冻结备份、gmem 回执及旧事件时间线。对真实桌面执行切换前，需要确认试点范围和回退保留期。

本轮用固定的 G01 语料与改动前的 `829b157b` 配对复验。个人、会话、桌面三个入口的冻结 holdout 均过门槛，重排路径的 Recall@5、返回项精确率和无答案准确率均为 1.00，越权命中和证据错误为 0。与改动前相比，召回质量指标相同，开发集和全量集仍低于现有对照门槛。

```sh
go test -tags=gmem_probe ./internal/services/memorymigration ./internal/runtime/httpapi \
  -run '^Test(DesktopCutover(CaptureRecovery|DreamRecovery|Rehearsal)|WorkContextHTTPFactCutover)$' -count=1
```

### G05 个人与会话长期记忆运行时演练

本地开发使用 `make dev`，快速 Web 构建使用 `make dev-fast`。两个目标都构建 gmem 版本，检查监听端口空闲，迁移有数据的本地记忆，然后在终端前台启动 GoDex。停止旧进程或按 Ctrl+C 结束上一次开发服务后再启动。新的桌面直接初始化 gmem，空的个人或会话记忆分区在第一次持久化写入时迁移。

批量迁移复用每个桌面和长期记忆分区的回退机制。工作桌面的备份、投影及操作回执位于 `StateDir/gmem-dev`。已经切换的分区在下一次执行时复用回执。候选、抑制和审计文件仍保留。对实际数据启用时先保留停机快照，体验期间需要回退时用迁移命令反向投影，保留切换后的新增和修改。

使用带 `gmem_probe` 的服务器及迁移工具，在隔离目录操作。个人分区按租户和用户解析。会话还要核对持久化清单的会话 ID 和 owner node。JSON 会话存储使用 `-sessions-dir`，SQLite 会话存储使用 `-sessions-db`。迁移工具只读会话身份。

```sh
go build -tags=gmem_probe -o "$scratch_dir/godex-memory-migrate" ./cmd/godex-memory-migrate
personal=(-memory-dir "$memory_dir" -tenant "$tenant_id" -owner "$owner_id" -operation "$personal_uuid")
session=(-memory-dir "$memory_dir" -tenant "$tenant_id" -owner "$owner_id" -operation "$session_uuid"
  -session "$session_id" -owner-node "$owner_node_id" -sessions-dir "$sessions_dir")
"$scratch_dir/godex-memory-migrate" durable cutover "${personal[@]}"
"$scratch_dir/godex-memory-migrate" durable cutover "${session[@]}"
"$scratch_dir/godex-memory-migrate" durable rollback "${session[@]}"
"$scratch_dir/godex-memory-migrate" durable rollback "${personal[@]}"
```

切换锁住选定分区的正文写入，核对旧索引与 Markdown，验证 gmem 投影摘要一致后才启用。服务与工具通过原入口读写，正文和目录在 gmem 同事务保存。GoDex 沿用现有的召回排序、有效期、归档及来源校验。候选收件箱、抑制记录和业务审计继续使用所在分区的现有文件。正文提交与业务审计追加分属两次写入。

回退根据 gmem 中的现行版本恢复原 ID、Markdown 文件名和内容，再恢复旧写入。目标文件丢失会报错。反向投影被打断时，正文继续从 gmem 读取，重试完成前暂停正文写入。操作 UUID 对应保留的 gmem 库与回退回执。切换期间须让接触该目录的进程使用认识写入锁的版本。回退前会校验冻结源的摘要，以识别旧版本或人工直接改动产生的分歧。

隔离测试使用 JSON 和 SQLite 会话清单从 SessionRef 重开会话，验证跨租户、错误 owner node 和个人与会话写入隔离。测试还覆盖桌面证据进入个人记忆、归档、到期、审计恢复、目标丢失和回退中断。冻结 G01 语料的 40 个查询在个人与会话两类运行时切换前后逐条比较，召回结果、分数和来源一致。独立的 `godex serve` 与迁移命令进程通过带认证的个人记忆读写、在线切换、重启和重复回退。

## N01 跨节点会话与回放

客户端从 `POST /sessions` 的 `ref` 取 `session_id` 与 `owner_node_id`。节点选择沿用 `/control/nodes/{node}/proxy`。节点公布 `session_ref_replay` 后，已打开会话的 `/sessions/{id}/turns/{turnID}` 和 `/sessions/{id}/events` 支持传 `owner_node_id`，由会话所在节点核对该值与持久化的租户和用户归属。重启后可通过 `POST /sessions` 的 `ref` 重新打开。省略 `owner_node_id` 的客户端继续通过已有 locator 或 Wear 路由访问。

HTTP 客户端以 `Accept: text/event-stream` 请求事件，并用最后处理的 `id:` 作为重连的 `Last-Event-ID`。CenterBridge 使用配置的桥接凭据请求中心。指定 `turn_id` 时，历史和实时事件都限定在该轮。无效游标返回 400，已离开回放窗口的游标返回 409，客户端可读 turn 记录再订阅。Relay 中断后，已建立的 SSE 流正常结束，未建立时返回 503。客户端主动退出也会释放新版 Relay 两端的订阅。Web 聊天在 EOF 或请求失败时自动重连，继续使用活跃轮回放和快照对账。

本地用两个独立的 `godex serve` 进程、临时数据目录和假 Provider 验证。相同 turn ID 同时出现在 Web HTTP 路由和配对后的 Wear HTTP 详情。中心重启期间 owner 节点完成该轮，Relay 重连后 HTTP 客户端从原游标续读到完成事件，Wear 读取同一份交付。实测两个租户账号隔离、受限节点凭据访问中心自身会话返回 401、owner 节点离线返回 503。扫描中心临时状态和日志文件，未发现试验消息或回复正文。此轮客户端场景使用 HTTP 请求模拟 Web 与 Wear。

`TestSessionRelayReplaysAfterReconnect` 另覆盖 CenterBridge 两跳续读、同租户另一用户在 host 被拒绝、错误 owner node、无效和过期游标、无游标旧入口及断线后的订阅释放。`TestSessionRefAndReplaySurviveReload` 覆盖通过持久化引用恢复及回放，`TestReplayEventsTurnIDFilter` 验证实时事件过滤。Chromium 的 `clean SSE close` 用例模拟流结束，验证聊天自动重连、重建当前轮的流式文本并重新读取快照。

## N02a 独立 Provider 直连试点

Provider 节点配置本地上游 profile 和密钥。用现有的 `POST /api/usage/models` 发布公开模型别名，再通过 `POST /api/usage/keys` 签发限定该别名的 `gdx_` 凭据。两个接口使用 Provider 节点的管理员凭据。会话节点通过环境变量读取签发的模型网关凭据，并显式选择以下模型配置。

```yaml
api:
  default_model: node_gateway.chat
  providers:
    node_gateway:
      type: godex_gateway
      base_url: https://provider.example.com
      api_key_env: GODEX_REMOTE_MODEL_KEY
      models:
        chat:
          model: published-chat-alias
          max_tokens: 4096
```

`base_url` 指向 Provider 节点，调用使用现有的 `/v1/messages`。Web 设置也可选择 GoDex Provider gateway，模型发现只返回凭据获准访问的已启用别名。网络访问使用 HTTPS，本机试验可使用回环 IP 的 HTTP。Provider 按真实模型网关凭据、模型白名单和预算授权。会话节点与 Provider 日志通过同一个调用 ID 关联，Provider 记录网关凭据的 ID。调用上下文取消会沿 HTTP 传到 Provider。会话节点把远端错误作为该次尝试的终态，回退时由操作者切回原本地模型配置。缓存采用 Provider 自身的行为，回传实测缓存用量。

独立启动中心、会话 owner 和 Provider 三个 GoDex 进程。中心沿 N01 Relay 向 owner 提交 turn，owner 直连 Provider，再由 Provider 调用本地假上游。中心在模型完成前收到增量。两端用量分别为输入 22、输出 3 和缓存读取 8 token。取消传到假上游，模拟错误和 Provider 离线均终止该轮。三条已送达尝试的 ID 在两端一致。检查中心与 owner 的临时文件和日志，未发现上游密钥。

`TestProviderGatewayPlacementStreamsAndEnforcesScope` 复验白名单、用量、缓存降级、取消和上游错误摘要。记账与凭据配置共用单个 SQLite 连接，写入在进程内排队。`TestGatewayCallerDoesNotRepeatOrMoveAnAttempt` 覆盖重定向、截断和离线，`TestGatewayProfileKeepsItsCredentialsAndEndpointScoped` 验证配置隔离。

## N02a Provider Relay 节点放置

Provider 和会话节点加入同一个中心。Provider 发布 `provider_relay` 节点能力，沿用模型别名与受限 `gdx_` 凭据。将会话节点 `godex_gateway` profile 的 `base_url` 配置为 `https://center.example.com/api/control/nodes/<provider-id>/provider`，前缀须与会话节点的 `control.center_url` 一致。节点 ID 在每次调用时从中心 registry 解析。节点信任设置与流量额度沿用 Relay 现有策略。

用户经中心进入会话节点并提交实时 HTTP turn。中心在转发模型请求前重新验证该用户的登录凭据、租户节点权限与 Provider 能力。跨租户的代读权限不授权模型调用。中心转发模型凭据、调用 ID 和认证后的用户与租户身份。Provider 验证本地 Relay 信任、模型白名单和预算。原登录凭据仅在会话节点的实时 turn 内存中使用，turn 完成或取消时关闭授权。队列、重启恢复和后台 Agent 的远端模型调用仍需专属授权。

本机三进程验证中心同时通过 Relay 连接独立会话节点与 Provider。真实登录的租户用户在模型完成前收到流式增量，两端用量一致。取消和 Provider 中途断开都关闭假上游，未再派发该模型尝试。另验证另一租户、节点改归其他租户、退出登录、目标缺少能力和节点离线的拒绝结果。调用 ID 在三端日志可关联，Provider 记录的是中心认证的用户与租户。

`TestProviderRelayRechecksActorAndTarget` 验证节点与凭据检查。`TestProviderRelayDropsCallerSecretsAndClosesOnDisconnect` 覆盖转发白名单、身份伪造及实际中继断开。`TestGatewayCallerBindsRelayCredentialToCenter` 验证目标中心绑定及 turn 结束后的授权关闭。回退时把 `base_url` 切回 Provider 直连地址，或切换回本地 profile。

## N02b 工具 Relay 节点放置

会话节点和工具节点加入同一中心。会话节点配置 `control.tool_node_id`，工具节点管理员配置 `control.tool_export_dir` 并重启，使 registry 收到 `workspace_list_relay` 能力。导出必须是工具节点工作区内真实存在的相对子目录，路径的每一级都检查符号链接和打开后的目录身份。工具只读一层，最多返回 100 个条目的名称和类型。清空目标节点配置即可撤下能力。清空导出配置可停用执行和回执访问，节点上的 SQLite 回执可保留。

经中心转发的已认证实时 HTTP turn 可以用 `tool_exchange` 启用 `remote_workspace` bundle。启用操作沿用会话的审批策略。中心对每次调用和查询验证登录状态与 registry 能力。租户节点仅允许当前 owner 访问导出，未绑定租户的节点沿用单机管理员授权。工具节点复核 Relay 信任和用户身份。Relay 转发执行 ID 和已认证身份，登录凭据留在会话节点的实时 turn 与中心之间。

`remote_workspace_list` 用空参数执行一次，传 `receipt_id` 查询原始结果。遇到响应中断，工具返回 ID 供查询。工具节点按节点、租户、用户和导出保存回执，同一 ID 的重复提交返回已有尝试。已接收的只读尝试可以在连接断开后完成。新尝试用同一条 SQLite 记录获取租约，提交条件同时检查租约令牌和有效期。查询返回 `missing`、`running`、`expired`、`complete` 或 `failed`。过期且无结果的尝试，可由授权调用方在专用 HTTP 路由用同一 ID 重新提交，Agent 的回执查询只做读取。

本机四进程使用中心、会话 owner、Provider、工具四个 GoDex 实例和可控的 Anthropic SSE 上游。已登录的租户用户通过中心发起 turn。模型先启用 bundle，再经 `toolruntime` 执行目录清单和回执查询。临时会话节点在审批配置中预先允许了 `tool_exchange`。断线演练锁住工具节点的 SQLite 写入，在请求到达后断开调用连接，释放锁后观察到回执持久化。重启工具节点并变更目录，GET 与同 ID POST 仍返回第一次清单。验证跨租户、节点易主、退出登录、通用代理、能力缺失、非法参数和节点离线均无法取得导出结果。N02a 三进程演练复验流式、用量、取消和 Provider 断线。

`TestWorkspaceToolRelayRequiresCurrentNodeOwner` 覆盖同租户共享与所有权检查。`TestWorkspaceReceiptReplayAndScope` 和 `TestWorkspaceReceiptConcurrentClaimAndFencing` 覆盖工作区隔离、重复请求、租约过期及迟到提交。`TestRemoteWorkspaceToolLooksUpInterruptedReceipt` 验证响应丢失后按 ID 查询。试点回执保存在工具节点 `state/remote-tools/workspace-list.db`，保留期留给后续生产化设计。
