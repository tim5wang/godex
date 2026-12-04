# PTC（程序化工具调用）接入生产

状态：**已接入生产，默认关闭（opt-in）** · 卡片 `t-1796384072080-1`
基线实测报告：`docs/plans/ptc-poc-2026-12-03.md`（commit `a4dce831`，**结论未改动**）

---

## 0. 先读这一段：本次实现与既有实测结论的关系

`docs/plans/ptc-poc-2026-12-03.md` 的实测结论是**「不值得做通用 PTC」**，关键数据：

| 指标 | 实测值 |
| --- | --- |
| 只读 PTC 能省的**全部往返** | **2.11%**（命中它的序列内部能省 70.2%，但这批序列只占 3.00% 的模型响应） |
| 52% 天花板里 bash 占 | **18.68%**（其中 90% 已是 `&&` 链式，属模型行为问题，非基础设施缺口） |
| 52% 天花板里 taskboard 占 | **21.36%**（其中 **83% 是写操作**，不该进代码沙箱） |
| 只读工具本身占 | **2.3%** |

**该结论没有因为本次实现而改变，也不应被改写。** 本次接入是**用户明确知晓上述数据后仍决定要做**的结果，不是对该论证的推翻。本文档的第 6 节如实写明预期收益边界。

如果把这份文档读成「PTC 值得做」，那一定读错了：正确的读法是「PTC 已经可用、默认关闭、并且已知它的结构性收益上限约为 2%」。

---

## 1. 它是什么

模型写一段 JS，在一次宿主调用里多次调用只读工具，宿主只回一个聚合结果——把 N 次模型往返压成 1 次。

```
模型 → ptc({script})                       ← 1 次往返
        └─ goja 沙箱（每次全新运行时）
            ├─ tools.read_file({...})  ─┐
            ├─ tools.grep({...})        ├─ 全部走生产 ToolHandler
            └─ tools.ls({...})        ─┘
        ← {ok, result, calls, calls_total, ...}   ← 1 个聚合结果
```

## 2. 代码入口

| 位置 | 作用 |
| --- | --- |
| `internal/core/ptcpoc/engine.go` | **复用既有 POC 引擎**（goja）。未新写运行时。 |
| `internal/core/ptc/tool.go` | 生产工具 `ptc`：参数校验、超时上限、结果渲染、工具描述 |
| `internal/agent/tool_registration.go` | 注册进独立 bundle `ptc`，**无 `DefaultActive`** |
| `internal/toolruntime/runtime.go` | `ToolSpec.CallEligibility`（调用资格声明） |
| `internal/toolruntime/base.go` | `PrepareProgramReadOnlyResult`、`checkCallEligibility`、`ProgramEligible` |
| `internal/platform/tooling/definitions.go` | `Definition.ProgramCallable`（只读工具的定义侧声明） |

**为什么复用而不是重写**：`ptcpoc` 已经有 `Invoker` 接口、`readOnlyPreparer` 复用点、静态白名单、`PrepareReadOnlyResult` 生产路径、三级限幅、`CallLog`/`RunResult`、错误即值语义，以及 63.7s 全绿的测试（含 25 条真实历史序列回放）。重写这些只会引入新的漂移面。

对既有引擎的**改造（全部为增量，未改既有语义）**：

1. 包注释改写：从「measurement-only prototype，生产零引用」改为生产语义说明，并**显式保留**指向原实测文档的引用。
2. 新增 `text(...)` 输出入口（对应 OpenAI 的 `text(...)` emitter）：`RunResult.Emitted` 记录次数；有 emit 时 **join 后的文本取代 `return` 值**，无 emit 时行为与改造前完全一致（因此 25 条回放夹具的语义不变，回放测试仍全绿）。
3. emit 次数上限 `maxEmits = 32`，超限 abort（脚本 bug，不是数据条件）。
4. `callTool` 增加 `programReadOnlyPreparer` 优先分支；未实现时回落到既有 `readOnlyPreparer` → `Invoker`，旧测试用的 `notReadOnlyInvoker` 等替身行为不变。
5. 新增 `programReadOnlyPreparer` 接口（见 `engine.go`）。

## 3. 对齐 OpenAI 语义的三处补齐

### 3.1 每个工具的调用资格（direct / program / both）

`ToolSpec.CallEligibility`，零值 = `direct`（**默认不扩大任何既有工具的面**）。

| 值 | 模型可直接调用 | 脚本内可调用 |
| --- | --- | --- |
| `direct`（默认 / 零值 / 任何无法识别的字符串） | ✅ | ❌ |
| `program`（program-only） | ❌（且**不出现在模型侧 schema 列表**） | ✅ |
| `both` | ✅ | ✅ |

实现要点：
- 执行侧双向强制：`checkCallEligibility` 同时拒绝「program-only 被直接调用」和「direct-only 被脚本调用」，两条路径都有测试。
- 展示侧：`schemasFromNames` 过滤掉 program-only 工具（`ActiveSchemas` 不再列出），这样模型不会看到只能被拒的 schema。
- 声明侧：`tooling.Definition.ProgramCallable` → `SpecFromDefinition` 映射为 `both`。只读四件套（`read_file`/`grep`/`find`/`ls`）已标 `ProgramCallable: true`。
- `glob` **故意不标**：它在白名单里，但没有 `ParallelReadOnly` 声明（原报告的 §2.3 已把它记为漂移）。本次不擅自给它加只读声明——加声明属独立决策，不在本卡范围。表现是：`glob` 不在模型侧描述的可用清单里，调用时返回 `{ok:false, error:"...not declared callable from a program"}` 这个**值**，脚本可读、不会 abort（正是原报告实测的 3 次行为）。

### 3.2 `text(...)` 输出入口

对应 OpenAI 的 emitter：程序自己决定模型看到多少。

```js
const rs = ["a.go","b.go","c.go"].map(p => tools.read_file({path: p}));
text("files:", rs.filter(r => r.ok).length, "of", rs.length);
text("first_error:", (rs.find(r => !r.ok) || {}).error || "none");
// 中间的全部文件内容都不进模型上下文
```

- 有 emit → `result` = 各次 `text()` 按换行 join 的字符串，`return` 值被忽略。
- 无 emit → `result` = `return` 值（向后兼容）。
- emit 结果同样走 `clampResult`（96 KiB）+ 截断标记。

### 3.3 隔离性声明

写在**代码注释**（`internal/core/ptc/tool.go` 包注释 + `ptcpoc/engine.go` 包注释）与**工具描述**两处，并有测试钉住描述里必须出现 `no state` / `network` / `filesystem` / `subprocesses` / `Only read-only` / `VALUE, not an exception` / `text(`。

运行期实际保证：

| 能力 | 状态 |
| --- | --- |
| 网络 | **无**。goja 无 socket/`fetch`/`XMLHttpRequest` 绑定 |
| 文件系统 | **无**。只有通过宿主工具（且必须只读）才能触达文件 |
| 子进程 | **无**。无 `process`/`require`/`child_process` |
| 包安装 | **无**。无模块解析器 |
| `console` | 有，但只是**调试日志**（上限 50 条，回传在 `logs` 字段，不进模型上下文） |
| 跨执行状态 | **无**。每次 `Run` 新建 `goja.New()`；`TestRunsDoNotShareState` 钉住 |
| top-level await | **无**（goja 同步执行，无事件循环）。与 OpenAI 的差异，已在描述中明说 |

`TestSandboxExposesNoEscapeHatch` 直接断言 `require`/`process`/`fetch`/`XMLHttpRequest`/`Deno`/`setTimeout`/`import` 全部 `undefined`。

## 4. 安全红线（逐条对应）

| 红线 | 落地方式 | 测试 |
| --- | --- | --- |
| 写工具一律不可从脚本内调用 | 三重：静态白名单 `ReadOnlyTools` **不含**任何写工具；`PrepareProgramReadOnlyResult` 要求 `ParallelReadOnly`；`checkCallEligibility` 要求 program 资格 | `TestWriteToolsAreNotReachable`、`TestAllowlistStillBlocksWriteToolsEvenIfDeclaredProgramEligible`、`TestWriteToolsAreNotReachableFromTheScript`、`TestPTCRunOnlySeesDeclaredReadOnlyTools` |
| 不给沙箱加网络/子进程/文件系统 | 引擎无任何相关绑定；无新增依赖 | `TestSandboxExposesNoEscapeHatch` |
| 不绕开 `PrepareReadOnlyResult` | 脚本内每次调用都走 `ToolHandler.PrepareProgramReadOnlyResult`，内部与 `PrepareReadOnlyResult` 同一条 `prepareProgramResult` 链（活跃注册 → schema 校验 → before/after 拦截器 → 真实工具体） | `TestProgramEligibilityIsEnforcedSeparatelyFromReadOnly`（工具体被断言「绝不执行」） |
| 默认关闭，未激活时模型看不到 | 独立 bundle `ptc`，无 `DefaultActive`；未激活时 `Handle` 报 `ErrToolInactive`，且 `ActiveSchemas` 不含它 | `TestPTCBundleIsRegisteredButOffByDefault` |

**注意**：`ptc` 自身 `CallEligibility = direct`，且不在 `ReadOnlyTools` 里，所以**不能 PTC 套 PTC**（否则预算与攻击面相乘）。`TestPTCIsNotScriptCallable` 钉住。

## 5. 输出限幅与错误语义（沿用既有策略）

| 项 | 值 |
| --- | --- |
| 单次工具调用 | 32 KiB（`DefaultMaxCallBytes`） |
| 单次 run 工具输出总量 | 128 KiB（`DefaultMaxTotalBytes`） |
| 回传模型 | 96 KiB（`DefaultMaxResultBytes`） |
| 截断标记 | `…[truncated N bytes]`，**必带**，按 rune 边界切 |
| 单 run 超时 | 30s（模型可用 `timeout_seconds` 覆盖，上限 120s） |
| 单调用超时 | 15s；指定 `timeout_seconds` 时取该值 |
| 调用预算 | 50 次 `MaxCalls` |
| emit 预算 | 32 次 |

**错误是值，不是异常**：工具错误返回 `{ok:false, tool, error}`，脚本继续执行。只有 **调用预算超限 / emit 预算超限 / 脚本死循环超时 / context 取消** 才 abort（panic → recover → `RunResult.Error`），因为这些必须让模型看见，否则它会以为看到了全集。

截断也一样：一个被截断的结果绝不能被误认为完整结果，所以标记是强制而非可选。

## 6. 预期收益边界（必读，别高估）

| 项 | 值 | 来源 |
| --- | --- | --- |
| 只读链占全部模型响应 | **3.00%**（84/2796） | 原报告 §1.1 |
| 折成 PTC 后省下的往返 | **2.11%**（59/2796） | 原报告 §3.1 |
| 只读工具在 52% 天花板中的份额 | **2.32%** | 原报告 §4 |
| bash | 18.68%（90% 已链式） | 原报告 §4.1 |
| taskboard | 21.36%（83% 写操作） | 原报告 §4.2 |
| 无损模式下 payload 变化 | **+42.6%**（比原子式更大） | 原报告 §3.2 |
| 模型写脚本的额外成本 | **未测**（需模型在环 A/B） | 原报告 §9 |

**因此本次仍是 opt-in、默认关闭**：一个结构性上限约 2%、且在「模型想要与原子方式等量信息」时会让 payload 变大的能力，不应该默认加在每一个会话上。它的合理定位是**专家场景的省往返工具**：控制流可预测、结果能收敛成小结构、中间产物不需要模型逐条判断。

**何时该用 PTC（已写进工具描述）**：
- 用：可预测的控制流 + 多次只读查询，需要 gather/filter/count/summarize。
- 不用：单次调用足够；每个结果都要模型重新判断后再决定下一步；涉及审批 / 引用 / 原生产物保留。

这与 OpenAI 官方选择指南一致。

## 7. 启用方式

```text
tool_exchange  query: "程序化工具调用"        # 发现
tool_exchange  enable_bundles: ["ptc"]        # 激活（仅本会话）
tool_exchange  disable_bundles: ["ptc"]       # 停用
```

激活后模型侧才会出现 `ptc` 工具；描述里会列出本会话**实际可用**的脚本工具（由 `ProgramEligible` 按宿主声明计算，例如 `find, grep, ls, read_file`）。

## 8. 运行与验证（真实输出见任务卡）

```bash
go build ./...
go vet ./...
go test ./internal/core/ptcpoc/ ./internal/core/ptc/ ./internal/toolruntime/ ./internal/tools/ ./internal/agent/ -run 'PTC|Program|Eligib|Text|Emit|Sandbox|Tool|Clamp|Run|Host|Write|Allowlist'
```

## 9. 已知限制

1. **同步沙箱**：无 top-level await、无定时器。与 OpenAI 的 V8 + await 不一致，属 goja 限制；已在工具描述中明说。
2. **无 `image(...)` emitter**：只做了 `text(...)`。图片输出需要 artifact 通道，不在本卡范围。
3. `glob` 仍是「白名单有、声明缺」的状态，本次**没有**替它补 `ParallelReadOnly`（会改变直接调用的并行语义，属独立决策）。
4. 未做模型在环 A/B：真实模型写 PTC 脚本的成功率与 token 开销**未测**。
5. 未做多并发会话下的 goja GC/内存压力测试（既有测试只覆盖 8 并发正确性）。
6. 未新增 selfdocs feature 标记（避免与本卡无关的生成文件改动）。

## 10. 回滚

零数据迁移、零 schema 变更、零 CLI 语义变更。任一粒度都可回滚：

| 粒度 | 操作 | 影响 |
| --- | --- | --- |
| 关掉能力（推荐，无需改代码） | `tool_exchange disable_bundles: ["ptc"]`，或从模板里移除 `ptc` bundle | 模型看不到 `ptc`；既有工具行为不变 |
| 摘掉工具 | 移除 `internal/agent/tool_registration.go` 里那一处 `ptc.NewTool(handler)` 注册 | bundle `ptc` 变空（`UndeclaredBundles` 会跳过空 bundle） |
| 退回改造前 | 删除 `internal/core/ptc/`，回退 `ptcpoc` 的 5 处增量改造 | 引擎回到「只有测试可达」的状态，原实测文档仍然有效 |
| 完全移除 | 上述全部 + 删 `CallEligibility`/`PrepareProgramReadOnlyResult`/`ProgramEligible` | `CallEligibility` 零值即 `direct`，所以删掉执行侧强制也不会放宽任何既有工具 |

**关键回滚性质**：`CallEligibility` 的零值是 `direct`，因此**不声明就不会有任何行为变化**；本次对所有既有工具唯一的改动是给只读四件套加了 `ProgramCallable: true`，那也只是在 `ptc` 被激活后才有意义。
