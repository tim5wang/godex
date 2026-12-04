# /btw 侧问实现说明（方案 A：ephemeral side query）

日期：2026-12-04 · 卡片 `t-1796387243445-3` · 对应调研：`docs/plans/btw-feature-research-2026-12-04.md`

> 调研文档的结论**保持原样未改动**。本文只记录实现落点、理由、验证边界与已知限制。
> 文中每个数字/命中率结论都标注了是否实测。**cache 收益未实测**（见 §6）。

---

## 1. 一句话

`/btw <question>` 用会话自己的 `conversation.Caller` 做一次单轮、只读、无工具派发的模型调用；结果走 4 个 `side_query_*` 事件实时投递，且这 4 个类型在 `recordableEvent()` 返回 `false`，所以不写 journal、不进 messages、不进 `/context`、不参与 compaction、不 steer 主任务。

## 2. 代码入口

| 层 | 文件 | 关键点 |
|---|---|---|
| 请求构建 | `internal/agent/side_query.go` | `Agent.BuildSideQueryRequest`（只读，不加锁、不 append messages）、`Agent.Caller()` 访问器、`SideQueryInstruction`（第二层提示词引导，见 §4） |
| 后端主体 | `internal/services/backend/side_query.go` | `Service.SubmitSideQuery` / `Service.SideQuery`、`sideQueryRegistry`（按 session 限流 + 内存补拉）、`sideQueryAnswer`（tool_use → 「（此项未执行）」） |
| 命令接线 | `internal/services/backend/side_query_command.go`、`commands.go` | `handleSideQueryCommand`；**在 `session.acquire()` 之前拦截 `/btw`** |
| 命令注册 | `internal/services/commands/commands.go` | `AvailableMetadata()` 增加 `btw`；`Result.SideQueryID`（第五种返回形态） |
| 事件 | `internal/domain/events/events.go`、`recorder.go` | 4 个类型 + `Event.SideQueryID` + `SideQueryPayload`；`recordableEvent` 四类型 `return false` |
| HTTP | `internal/runtime/httpapi/routes_side_query.go` | `POST /sessions/{id}/side-query`、`GET /sessions/{id}/side-query/{sqID}`，走 `requireCenterExecution`（无 principal 即 401） |
| Web 前端 | `ui/web/src/lib/apiSideQuery.ts`、`features/chat/sideQuestionStore.ts`、`features/chat/panels/SideQuestionPanel.tsx`、`panels/InspectorTabs.tsx`、`sessionDriver.ts`、`useChatSessionState.tsx` | 面板挂在 Inspector 的「侧问」tab；`side_query_*` 事件在事件循环里**提前 return**，不进 timeline |
| IM/TUI 降级 | `internal/services/backend/side_query_command.go` | 非 `web` 会话同步等待，返回一条 `[侧问] ` 前缀的一次性回复，不入历史 |

## 3. 为什么必须旁路（本实现的核心约束）

`turn.go:61-68`：`SubmitAsync` → `tryAcquire` 失败即 `enqueueTurn`。主任务运行时，任何走 turn 的消息都会排队。所以：

1. `SubmitSideQuery` **不调用** `session.tryAcquire()`，**不调用** `enqueueTurn`；
2. `/btw` 在 `ExecuteCommand` 里**先于** `session.acquire(ctx)` 被拦截 —— `acquire` 会阻塞等锁，放在它后面等于把侧问重新排进主任务的队尾。有测试
   `TestSideQueryDoesNotAcquireTurnLock` 同时断言三件事：提交不阻塞、`QueuedTurns` 为空、主 run 仍在 `Running`。

限流是**拒绝**而不是排队（`ErrSideQueryBusy` → HTTP 429），理由同上：排队的侧问等于不存在。

## 4. tools schema 与 prompt cache：三层处理

### 第一层：机制保底（保留 schema）
侧问请求携带与主请求**同一份** tools schema（`a.toolSchemasForContext(ctx, agentProfile)`）。原因在 `client.go:750-795`：`cache_control` 打在 system block、**最后一个 tool**、最后一条 message 的最后一个 text block。剔除 tools 会把可命中前缀截断到只剩 system。

### 第二层：提示词引导（用户要求的重点）
`SideQueryInstruction` 显式写进最后一条 user message：

- 这是一次侧问，不要恢复/继续/steer 主任务；
- **你没有工具**：不能读写文件、不能执行命令、不能搜索，**请不要尝试调用工具**；
- 必须查证才能答的，就说「需要升级为正式任务」；
- 只依据已给上下文，不知道就说不知道。

`TestSideQueryPromptTellsTheModelThereAreNoTools` 断言指令里**确实包含**这些字样（`你没有工具`、`不要尝试调用工具`、`需要升级为正式任务`、`三五句话`、`不要分节展开`）—— 防止后来人只留后端拦截、把引导删掉。

### 第三层：输出形态引导
指令要求「直接给结论，三五句话内说完；不要复述上下文，不要分节展开」。**没有硬截断**：后端只对问题长度做上界（`maxSideQueryQuestionRunes = 4000`，保护内存里的回显），不截答案。

### 兜底（安全带，不是驾驶方式）
`sideQueryAnswer` 把任何 `tool_use` block 替换为 `（此项未执行）` 并计数；`SideQueryPayload.SuppressedToolCalls` 会把它报给前端。`TestSideQueryEmitsNoToolCalls` 断言：计数为 1、答案含「未执行」、会话 messages 未增长、没有任何 `tool_result` 产生。

## 5. 「不留痕」的三条断言

`TestSideQueryLeavesNoTrace` 一次覆盖三个可能的痕迹点：

1. `session.agent.GetMessages()` 长度不变，且不含问题/答案文本（= 下一次模型请求不含侧问）；
2. `readSessionTimeline`（journal）与 `Timeline`（内存 Recorder）里都没有 `side_query_*`；
3. `ContextInspector().Context.MessageCount` 不变。

`internal/domain/events/side_query_test.go::TestSideQueryEventsAreNotRecordable` 把闸门本身钉住（并顺带断言 `subagent_job_updated` 仍可记录，防 case 被写宽）。

## 6. 验证边界（诚实说明）

| 项 | 状态 |
|---|---|
| `go build ./...` | 通过 |
| `go vet ./...` | 通过 |
| `go test ./internal/domain/events/ ./internal/services/commands/ ./internal/services/backend/` | 新增用例全绿；`internal/services/backend` 有**两个既有失败/flake**，在未修改的 HEAD 快照上同样复现（见 §8），与本卡无关 |
| 前端 `tsc -b` | 通过；`vitest run src/i18n` 通过（en/zh 键完全对齐） |
| 前端运行时（面板实际渲染、SSE 收帧） | **未验证**。只做了 typecheck 与 i18n parity，没有起 dev server 点过界面 |
| **prompt cache 命中率收益** | **未实测**。「保留 tools schema 以对齐前缀」是**基于代码阅读的推断**（`client.go` 的 cache_control 落点），本文与代码注释都**不给任何命中率数字**。要量化，需要按 `internal/agent/cache_stats.go` 口径对比「保留 tools vs 剔除 tools」两种请求形态 |
| 真实 provider 的流式行为 | 未对真实 provider 跑过；测试用假 caller，同时覆盖 `Caller` 与 `StreamCaller` 两条路径 |
| IM 渠道渲染 `[侧问]` 前缀 | 只验证了后端返回的字符串；飞书/微信出口的实际渲染未验证 |

## 7. 与主请求前缀的一致性（已知差异）

侧问复用 system + quasi-stable 前缀（memory index、runtime prompt sections、identity/core memory）+ messages + tools schema，但**不发送 volatile runtime tail**（memory recall、project ledger、todos、日期）。两点原因：它每次请求都变，对缓存无益；它携带 ack，发了会吞掉主 turn 仍需看到的通知。

因此 `runtime tail` 之后的前缀与主请求一致，tail 本身不一致。这与调研文档 §6 的风险③一致：**以提交时刻的快照为准**。

## 8. 已知限制

- **不持久**：进程内最多保留 8 条（`maxRetainedSideQueries`），重启即失；重连补拉走 `GET .../side-query/{sqID}`，超出窗口返回 404。
- **不影响 compaction**：侧问不进 compaction 输入（设计如此）。
- **单 session 并发上限 2**：超过返回 429，不排队。
- **不适用于 Codex 会话**：`sessionDriver` 的 `sideQuery` capability 在 codex driver 为 `false`，面板显示「只在 GoDex 会话里可用」。
- **agent 侧新增了一个公开访问器** `Agent.Caller()`：派单里提到这是「小增量」，已按此实现（`internal/agent/side_query.go`）。
- **`/btw` 绕过了 `ExecuteCommand` 的其余流水线**（persistSession、EventCommandCompleted、artifact 物化）。这是刻意的：那些都会写会话状态，与「不留痕」冲突。

### 既有的、与本卡无关的测试不稳定（HEAD 基线复现）
把 HEAD 用 `git archive` 导出后跑同一包，同样出现：
- `TestSnapshotIncludesPendingPermissionsAndApprovalClearsThem`（审计事件 `scope:pattern` ≠ 期望 `session`，稳定失败）；
- 另外几个测试（`TestSessionTreeBuildsForkHierarchy`、`TestWorkArchitectureToolSharesOwnerOperationAndLoadsOnDemand`、`TestRecoverInterruptedTurnAutoResumesPlainRunningTurn`、`TestDesktopTurnRevokesAlreadyProjectedCapability`）在不同轮次随机失败，属 flake。

## 9. 回滚

全部为本卡新增文件 + 少量既有文件的追加式改动，无数据迁移、无 schema 变更：

- 新增文件整体删除即可：`internal/agent/side_query.go`、`internal/services/backend/side_query.go`、`side_query_command.go`、`side_query_test.go`、`internal/domain/events/side_query_test.go`、`internal/runtime/httpapi/routes_side_query.go` + `_test.go`、`ui/web/src/lib/apiSideQuery.ts`、`features/chat/sideQuestionStore.ts`、`panels/SideQuestionPanel.tsx`。
- 既有文件的改动点：`commands.go`（`Result.SideQueryID` + `btw` 注册）、`events.go`（4 类型 + `SideQueryID` + payload）、`recorder.go`（false 分支）、`backend.go`（`sideQueries` 字段）、`httpapi.go`/`types.go`/`routes_ownership_test.go`（路由注册）、前端 5 个文件的挂载点。
- 关掉功能的最小手段：把 `registerSideQueryRoutes` 的调用去掉，并从 `AvailableMetadata()` 移除 `btw` —— 后端主体即使保留也不会被触达。
