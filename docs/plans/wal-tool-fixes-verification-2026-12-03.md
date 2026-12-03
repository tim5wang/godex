# WAL 与四项工具修复：重启后效果验证

日期：2026-12-03（Asia/Shanghai）
重启时刻（新二进制生效）：**2026-12-03T19:05:17**
采样窗口：19:16:04 → 19:46:05（约 30 分钟，3 个会话）
数据快照时刻：**19:46:33**（本文所有数字均取自该快照，原始输出见 `.godex/tmp/final_measure_snapshot.txt` / `caliber_snapshot.txt` / `readfile_header_snapshot.txt`）
数据源：`~/.godex/state/session-store.sqlite`（只读只查，未改任何生产代码）

上游资产：
- `docs/plans/tool-call-baseline-2026-12-03.md`（基线数字）
- `docs/plans/local-overhead-handoff-2026-12-03.md`（慢尾六假设排除记录）

---

## 0. 一句话结论

| 问题 | 判定 | 依据强度 |
| --- | --- | --- |
| WAL 是否消除本地开销慢尾 | **数据已验证：本窗口无 ≥5s 慢样本**（p90 441ms vs 基线 5833ms，n=83），但**样本仅覆盖 30 分钟 / 3 个会话**，不足以判定"已修复" | 中：量足（n=83）但覆盖面窄 |
| 提示词并发引导是否提高并行率 | **样本已达标（n=84）且单工具占比降至 67.9%**，但**本任务本身是刻意探索型负载**，不能外推到日常使用 | 弱：负载不代表常态 |
| read_file 路径头修复 | **数据已验证生效**：重启后 33/33 条成功读取都带 `path (lines a-b of n):` | 强 |
| heredoc 扫描修复 | **数据已验证生效**：含 `c&0xE0` 的 heredoc 被接受 | 强 |
| 后台报错指引修复 | **数据已验证生效**：真实 `&` 报错指向 `background` 工具 | 强 |

**最重要的发现不是"指标变好了"，而是原有测量资产本身有三处口径/数据源 bug，会系统性歪曲任何前后对比。** 见 §1。

---

## 1. 先修口径：为什么旧脚本得出 1.39 与 2.02

### 1.1 第三个数字：原版 compare 脚本的样本恒为 0

三个脚本对"一次模型响应的工具数"给了三个互不相容的结果。用同一份数据复现（`.godex/tmp/caliber_probe.py`）：

| 脚本 | 样本数 | 均值 | 中位 | 最大 | 单工具占比 |
| --- | --- | --- | --- | --- | --- |
| `tools_per_response.py`（基线报告 1.39） | 2308 | **1.39** | 1 | 127 | 81.5% |
| `post_restart_parallel.py`（旧并行统计 2.02） | 2373 | **2.02** | 1 | 265 | 79.4% |
| `post_restart_compare.py` 原版 | **0** | — | — | — | — |
| **规范口径（本次采用）** | 2715 | **1.16** | 1 | 127 | 69.0% |

原版 compare 脚本恒 0 样本是第一个 bug：它在 `model_request_completed` 处把计数器**清零却不结算**，只在 `assistant_message_completed` / `turn_completed` 处结算。而工具恰好在边界之后、下一个边界之前发出——下一个边界先把它们清掉了，永远凑不出样本。

### 1.2 1.39 与 2.02 的真实差异：是否结算"无归属的尾巴"

两个脚本的边界定义和 flush 代码几乎一致，真正的差别只有一处：

- `tools_per_response.py`：会话从未出现 `model_request_completed` 时，末尾残留的工具**被丢弃**。
- `post_restart_parallel.py`：**无条件结算**。

于是 **77 个从未写 `model_request_completed` 事件的历史会话**里的 **1578 次工具调用**，在 B 口径下被压成 77 个巨型样本（最大 265 个工具/样本），把均值从 1.39 抬到 2.02。差值精确等于 1578（见 `caliber_probe.py` 输出：`A 合计 3211 / B 合计 4789，差 +1578`）。

这些工具既不属于任何"一次并行响应"，也不该进入"每次响应工具数"的统计分母。

### 1.3 第四个、更严重的 bug：数据源本身不完整

这是本次最重要的发现，它会污染**所有**历史测量（包括基线报告）。

| 数据源 | 性质 | 缺失方式 |
| --- | --- | --- |
| `sessions.timeline` | 内存 recorder 快照 | 上限 `MaxTimelineEvents = 1000`（`internal/services/backend/backend.go:51`）。长会话被 `assistant_thinking_delta` 挤满后，早期 tool/model 事件被滚动丢弃 |
| `sessions.event_journal` | 追加式 JSONL，不含 thinking delta | 每个 turn 结束时被 `RotateEventJournal` 置 NULL（`session_timeline.go:113` → `sqlite.go:219`），只保留最近一个 turn |

实测：**182 个会话的 timeline 正好卡在 1000 条**；journal 里 tool_call_finished 有 8998 条而 timeline 只有 3437 条，但 journal 里 `model_request_completed` 只有 51 条而 timeline 有 1294 条。**两边互补，单独读任何一个都会漏样本。**

本次任务自身就是受害者：本会话 timeline 只留下 8 次工具调用，journal 里有 68 次。

规范口径因此改为 **timeline ∪ event_journal**，镜像生产代码自己的 `sessionstore.MergeTimeline`（按 `EventKey` 去重后按时间排序，`internal/sessionstore/snapshot.go:41`）。已验证：198 个双源会话中，合并结果**遗漏 journal 事件 0 条**。

### 1.4 规范口径定义（`.godex/tmp/response_caliber.py`）

1. 边界 = `model_request_completed`
2. 一次响应的工具数 = 该边界之后、下一个边界之前（或会话末尾）的 `tool_call_started` 个数
3. **会话结尾必须结算最后一轮**
4. 首个边界之前的工具**无归属**，单列、不计入均值

全量结果（重启前后都按此口径）：

| 口径 | 样本 | 均值 | 单工具 |
| --- | --- | --- | --- |
| timeline 源，含 ≥1 工具的响应 | 2308 | 1.39 | 81.5% |
| merged 源，含 ≥1 工具的响应 | 2392 | 1.40 | 81.0% |

即：**基线报告 1.39 / 81.7% 在修正数据源后依然成立（1.39–1.40 / 81.0–81.5%）**，基线数字可以继续作为对照组。

---

## 2. 本地开销：重启后 vs 基线

定义：上一个 `tool_call_finished` → 本次 `model_request_completed.payload.started_at`（GoDex 自身工作耗时，不含 provider 延迟）。

| 数据源 | 期间 | n | p50 | p90 | p99 | ≥5s 慢样本 |
| --- | --- | --- | --- | --- | --- | --- |
| **基线（30 天）** | 重启前 | 2291 | **258ms** | **5833ms** | **13965ms** | **13.3%**（贡献 58.7% 本地耗时） |
| timeline | 重启前 | 2284 | 255ms | 5833ms | 13965ms | 13.3% |
| timeline | 重启后 | **19** | 432ms | 637ms | 1144ms | 0（0.0%） |
| merged | 重启前 | 2302 | 263ms | 5808ms | 13965ms | 13.2% |
| **merged** | **重启后** | **83** | **285ms** | **441ms** | **890ms** | **0（0.0%）** |

基线列用 timeline 源即可完美复现（p90 5833 完全一致），说明**基线数字本身没错**，只是没算 journal 里那部分样本。

### 判定

**数据已验证（范围内）**：在重启后这 30 分钟窗口里，83 个本地开销样本
- p90 从 5833ms 降到 **441ms（低约 13 倍）**
- p99 从 13965ms 降到 **890ms**
- **≥5s 慢样本 0 个**（基线 13.3%）

精确二项检验：P(观测到 0 个慢样本 | n=83, 基线 13.3%) ≈ **7.2e-06**。仅从数字看，慢尾在这个窗口内确实消失了。

**样本仍不足 / 不可外推的原因**（这一条必须与上面的数字并列，不能省略）：

1. **时间跨度只有 30 分钟**，而基线覆盖 30 天。慢尾在基线下是"聚集在少数重会话、并在时间上聚集"的现象（Top 8 全是 taskboard 会话，占全部慢样本的大部分）。30 分钟内是否恰好没撞上重写负载，无法排除。
2. **只有 3 个会话**有过工具调用（其中 70/83 个样本来自本任务会话）。基线的慢尾集中在 taskboard 这类写事件密集会话；本窗口的写压力远低于基线分布。
3. **缺乏直接因果证据**：本窗口仍未在 SQLite 层打点（persist 前后计时）。"WAL 生效 → 慢尾消失"是相关性推断，不是机制证明。上游 handoff 已排除其余六个假设，但"排除法"不等于"证实"。

**因此：不能写"WAL 已修复慢尾"。** 可写的是：*30 分钟窗口内慢尾未复现，方向与假设一致，需要 24 小时以上的常态使用再复核。*

### 环境前提（已验证）

```bash
sqlite3 ~/.godex/state/session-store.sqlite "PRAGMA journal_mode;"   # → wal
ls -la ~/.godex/state/session-store.sqlite-wal                       # → 16150432 bytes 存在
ps -axo pid,lstart,command | grep '[g]odex serve'                    # → PID 21882, Thu Dec 3 19:05:17 2026
```

WAL **确实已生效**（journal_mode = wal，-wal 文件存在，进程启动时间与重启时刻一致）。这是本次唯一无需推断的部署事实。

---

## 3. 并行率：重启后 vs 基线

"可用响应" = 携带 ≥1 个工具的响应（基线 81.7% / 1.39 即此口径）。

| 数据源 | 期间 | 响应数 | 单工具占比 | 多工具占比 | 均值 | 中位 | 最大 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **基线** | 30 天 | 2306 | **81.7%** | 18.3% | **1.39** | 1 | 127 |
| timeline | 重启后 | 20 | 85.0% | 15.0% | 1.15 | 1 | 2 |
| **merged** | **重启后** | **84** | **67.9%** | **32.1%** | **1.64** | 1 | 4 |

读类工具（read_file/grep/find/ls/glob/lsp）占比：

| 期间 | 工具调用 | 读类 | 占比 |
| --- | --- | --- | --- |
| **基线** | — | — | **12.8%** |
| 重启前（timeline） | 3121 | 243 | 7.8% |
| 重启前（merged） | 3144 | 247 | 7.9% |
| **重启后（merged）** | 138 | 61 | **44.2%** |

另：重启后**含 ≥2 个只读工具的响应有 17 个**（基线见 §5 说明）。

### 判定

**数据已验证（范围内）**：样本量 84 已越过 50 的阈值。
- 单工具占比 81.7% → **67.9%**
- 均值 1.39 → **1.64**
- 读类工具占比 12.8%（历史 7.8–7.9%）→ **44.2%**

精确二项检验：P(单工具 ≤ 57/84 | 基线 p=81.7%) ≈ **1.6e-03**。

**样本仍不足 / 不可外推的原因**：

1. **这是最关键的保留条件**：本计数的 84 个响应里，绝大多数来自**本任务自己的会话**（一个被明确要求"多文件阅读 + grep 检索 + 目录列举、≥50 次工具调用"的探索型任务）。这个负载**按设计就是**读类工具密集、天然可并行。用它论证"提示词引导提高了日常并行率"，等于用被测样本自证。
2. 另外 2 个会话（web-cc0ce166a0c463c3 / web-dc810c6bf8ee4aaf）共只有 12 次工具调用，样本太小，无法代表真实 web 使用。
3. 缺**对照**：没有让另一批"非刻意并行"的常规任务跑同一窗口。基线 81.7% 是 30 天自然使用，与本次刻意探索型任务**不同分布**，两者的差不能直接归因于提示词改动。

**因此：不能写"提示词并发引导把并行率从 81.7% 提到 67.9%"**，只能写：*在一个刻意要求并行只读的会话里，观测到 67.9% 单工具、32.1% 多工具响应，说明"模型会在收到引导后真的并发只读工具"这一机制是通的（存在性证明），但幅度不可外推。*

### 一个正向的机制性结论（弱但可靠）

重启后出现的多工具响应里，实际被扫描到的形态是 `['read_file','read_file','read_file','grep']` 这类**同类只读并发**，与 `ParallelReadOnly` 的 host 声明（`internal/platform/tooling/definitions.go:55,158,206,236` → read_file/grep/find/ls）和 `MaxParallelTools: 4`（`internal/agent/runtime.go:925`）一致，最大观测到 4 个，未超过上限。这说明**【引导文案 → 模型实际并发 → 框架并行执行】这条链路是通的**，而不仅是文案改了。

---

## 4. 四项工具修复的实测验证

### 4.1 read_file 路径头 —— 已验证生效（强证据）

代码：`internal/tools/file.go:128` `readFileText()`，格式 `"%s (lines %d-%d of %d):\n%s"`。

从**重启后真实落库的工具输出**里解析（`.godex/tmp/readfile_header_check.py`）：

```
重启后 read_file 调用: 成功 33，失败（错误输出，不计入分母）1
  带头部 'path (lines a-b of n):' : 33 (100.0%)
  退化分支 'path:'（TotalLines==0）: 0
  无路径头（异常）: 0
```

真实样例（3 条，均为本会话重启后产生）：

```
docs/plans/tool-call-baseline-2026-12-03.md (lines 1-153 of 153):
docs/plans/local-overhead-handoff-2026-12-03.md (lines 1-110 of 110):
.godex/tmp/post_restart_compare.py (lines 1-122 of 122):
```

唯一 1 条"无头"是 `read_file internal/util/...` 的报错 JSON（`{"code":"tool_error",...}`），不是文件正文，已从分母剔除。

**意义**：这条修复是为并发读服务的——`ToolResult.OutputString` 只返回 Text，结构化元数据到不了模型，一旦并发读多个文件，模型原本无法区分谁是谁。现在 100% 带路径头。

### 4.2 heredoc 扫描 —— 已验证生效（强证据）

代码：`internal/platform/tooling/shell_policy.go:617–718`（`pendingHeredocs` + `skipHeredocBodies`）。

真实探测（本会话实际执行）：用 heredoc 写入含 `c&0xE0` 的 Go 源码

```bash
cat > .godex/tmp/heredoc_probe.go <<'EOF'
package main

func f(c byte) bool { return c&0xE0 == 0xC0 }
EOF
```

结果：**命令被接受并成功落盘 60 字节**。修复前 `&` 会被当作后台作业，整条命令被拒。

### 4.3 后台报错指引 —— 已验证生效（强证据）

代码：`internal/platform/tooling/shell_policy.go:693`。

真实探测（本会话实际执行 `sleep 1 & echo "..."`），实际返回：

```
background execution is not allowed in bash; use the `background` tool for long-running
commands: action=run command="..." (add idle_timeout for services that stay up), then
action=check for status and output. Enable the background bundle with tool_exchange first
if it is not active
```

三要素齐全：拒绝原因 + 具体可行的替代工具与参数 + 需要先启用 bundle 的前提。

### 4.4 提示词并发引导 —— 机制已通，幅度不可外推

代码：`internal/agent/context.go:448`（`conciseDefaultResponsePrompt` 里的 "Batch independent reads…"）+ `internal/agent/system_prompt_dynamic.go:347`。

见 §3。存在性已验证（模型确实并发发只读工具、且并发形态与 `ParallelReadOnly` 白名单吻合），但**提升幅度**受 §3 列出的负载偏差限制。

---

## 5. 验收项对照

| 验收项 | 状态 | 证据 |
| --- | --- | --- |
| 修口径：统一两个脚本的"每次响应工具数"定义 | ✅ | 新建 `response_caliber.py` 作为唯一实现，两个脚本都改为 import 它；`caliber_probe.py` 复现 1.39 / 2.02 / 0 三种旧结果 |
| 报告中说明旧口径为何得出 1.39 与 2.02 | ✅ | §1.2（是否结算无归属尾巴）+ §1.3（数据源缺 1578 次工具 / 1000 事件上限）+ §1.1（0 样本 bug） |
| ≥50 次工具调用 | ✅ | 本会话重启后 **125** 次 `tool_call_finished`（merged 源） |
| 其中读类工具 ≥15 次 | ✅ | **61** 次（read_file 34 / grep 23 / ls 3 / find 1） |
| ≥3 个响应携带 ≥2 个只读工具 | ✅ | **17** 个响应（如 `['grep','read_file','read_file','ls']`） |
| 本地开销对比表 p50/p90/p99/慢样本 | ✅ | §2，双数据源 |
| 并行率对比 + 读类占比 | ✅ | §3 |
| read_file 路径头真实样例 | ✅ | §4.1，33/33 |
| 报告写入 docs/plans，分清"已验证"与"样本不足" | ✅ | 本文 §0 结论表 + 每节两段式判定 |
| 不改生产代码 | ✅ | 仅新增/修改 `.godex/tmp/*.py` 与本报告；生产 Go 代码零改动 |

---

## 6. 已知限制

1. **30 分钟 / 3 会话的窗口**，对"慢尾是否消除"这个按天聚集的现象而言太短。这是本报告最主要的不确定性。
2. **自指偏差**：并发行样本主要来自本任务会话，而本任务被明确要求做探索型并发操作，不能代表常态。
3. **无因果链证据**：未做 SQLite persist 层打点，WAL 与慢尾消失之间仍是相关性。
4. **timeline 源的样本偏少**（n=19/20），因为 1000 事件上限把本会话的大部分事件挤掉了；这也是为什么必须补 journal。
5. **合并源去重依赖 EventKey**（`session|turn|type|纳秒时间戳|payload`）。实测 tool_call payload 不含 `id`，所以去重完全靠时间戳+payload 一致性；若同一纳秒出现两条相同 payload 的事件会被误合并（未观测到，198 个会话漏 0 条，但理论存在）。
6. 未统计 Web UI 渲染、SSE 传输、浏览器端耗时。

## 7. 复现命令

```bash
python3 .godex/tmp/caliber_probe.py          # 复现 1.39 / 2.02 / 0 三种旧口径 + 双数据源对比
python3 .godex/tmp/final_measure.py          # 本地开销 + 并行率 + 二项显著性检验（报告全部表格）
python3 .godex/tmp/post_restart_compare.py   # 规范化后的前后对比
python3 .godex/tmp/post_restart_parallel.py  # 规范化后的并行率 + 读类占比
python3 .godex/tmp/readfile_header_check.py  # read_file 路径头验证 + 本会话采样进度
```

全部只读 SQLite，不发起模型调用，不改生产代码。

## 8. 回滚说明

本任务**未改动任何生产代码**，无需回滚。新增/修改的仅 `.godex/tmp/` 下的测量脚本与本报告：

- 新增：`response_caliber.py`、`caliber_probe.py`、`final_measure.py`、`readfile_header_check.py`、`.godex/tmp/heredoc_probe.go`（探测残留）
- 修改：`post_restart_compare.py`、`post_restart_parallel.py`（改为 import `response_caliber`，口径与数据源修正）

若需恢复旧行为，`post_restart_compare.py` / `post_restart_parallel.py` 的原始版本可从 git 历史或上游报告 §9 的命令对应关系重建（原版逻辑已在 §1.1 与 `caliber_probe.py` 的 C/A/B 分支中完整保留，可复现）。

## 9. 下一步建议（需用户决定）

1. **累积到 24 小时常态使用后重跑** `final_measure.py`，重点看 ≥5s 慢样本是否仍为 0。这是唯一能真正判定 WAL 效果的路径。
2. **为并行率建立无偏差对照**：跑一批非刻意并行的常规任务，与基线 81.7% 对比，而不是用本类探索任务。
3. 若要**证实**而非推断 WAL 作用，需要在 persist 前后加计时打点（生产代码改动，需单独授权）。
