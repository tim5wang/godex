# 重启后待验证：本地开销慢尾（handoff）

日期：2026-12-03
上游报告：`docs/plans/tool-call-baseline-2026-12-03.md`

## 已完成（无需重做）

模型/工具基线的全部只读测量已完成，结论已写入上游报告。核心数字：

- 模型请求平均 **8.8s**（p50 5.9s / p90 16.7s），TTFT 平均 3.6s
- 本地开销平均 **1,964ms**，p50 258ms，**p90 5,822ms**
- 30 天累计本地开销 11.3 小时，其中 **58.7% 来自 ≥5s 的慢样本（仅占样本 13.3%）**
- Top 10% 重会话占 **72.8% 调用 / 72.7% 模型等待**
- 81.7% 的模型响应只请求 1 个工具（以 `model_request_completed` 为边界）
- 上下文 20K–700K 延迟持平（11–13s），压缩省成本不省时间
- bash 已 90% 链式，合并空间小

## 慢尾排查：已排除的假设

| 假设 | 检验 | 结果 |
| --- | --- | --- |
| 工具输出体积大导致持久化慢 | 慢/快窗口比较前置输出字节 | **排除**（中位数 0.9x，慢窗口输出反而更小） |
| 请求重试 / 退避 | 窗口内是否有多于 1 次 model_request | **排除**（0%） |
| 上游报错或告警触发 | 窗口内 error/warning 事件 | **排除**（0%） |
| 内部阶段差异 | `runner_phase_changed` 分布 | **排除**（慢/快都是 context_sanitized → model_request → tools_completed，3 个事件） |
| 并发争用（多会话同时活跃） | 慢/快窗口的并发会话数 | **排除**（1.2 vs 1.4，无差异） |
| 模型侧变慢 | 慢窗口之后的 TTFT | **排除**（3.1s vs 3.8s，慢窗口后的请求反而更快） |

## 剩余假设（需重启后验证）

**SQLite 回滚日志模式下的写锁 I/O 等待。**

依据：

1. 当前 `session-store.sqlite` 的 `PRAGMA journal_mode` = **`delete`**（回滚日志），不是 WAL，且无 `-wal`/`-shm` 文件
2. 库体量 **712 MB**，182,376 页，空闲页仅 2,288（碎片不是主因，但单次写需 fsync + 排他锁）
3. 代码 `internal/sessionstore/sqlite.go` 已设置 `busy_timeout` + `journal_mode(WAL)`，修复提交 `2896826a`（17:59:04）
4. **运行中的二进制构建于 15:05，早于该提交 2 小时 54 分** → 修复未部署
5. 慢尾在 39 个会话中聚集（Top 8 全是 taskboard 会话，写事件最密集），且不随 payload 大小变化 —— 符合「写事务排队」而非「数据量」特征

**这是相关性推断，不是已验证结论。** 上面六条都排除后，它是最符合证据的解释，但缺少直接证据（如 SQLite 层耗时打点）。

## 重启后按此顺序验证

### 第 1 步：确认 WAL 已生效（1 分钟）

```bash
sqlite3 ~/.godex/state/session-store.sqlite "PRAGMA journal_mode;"   # 期望 wal
ls ~/.godex/state/session-store.sqlite-wal                            # 期望存在
ps -axo pid,lstart,command | grep '[g]odex serve'                     # 确认新进程
```

若仍是 `delete`：说明二进制未重建或运行的是旧进程，先别下结论。

### 第 2 步：采集重启后的对照样本

前提：重启后正常使用一段时间（建议至少积累 20+ 次工具往返）。

```bash
python3 .godex/tmp/local_overhead_fixed.py    # 看 p50/p90/p99 与 30 天均值
python3 .godex/tmp/contention_test.py         # 看慢尾是否仍聚集
```

**判据**：只看重启后新增会话的 p90/p99；与基线对比：

| 指标 | 基线（重启前） |
| --- | --- |
| 本地开销 p50 | 258 ms |
| 本地开销 p90 | 5,822 ms |
| 慢样本（≥5s）占比 | 13.3% |
| 慢样本贡献的本地耗时 | 58.7% |

若 p90 显著下降且慢样本占比降低 → WAL 假设成立，慢尾问题基本解决。
若无变化 → 假设被推翻，下一步需要 SQLite 层打点（`persist` 前后计时）才能定位。

### 第 3 步（两条分支都适用）：减少往返次数

这是独立于慢尾的最大杠杆。Top 10% 会话占 72.7% 的模型等待，每次往返 8.8s。

候选方向（需用户授权后实施）：

- 一次响应多发并行只读调用（当前 81.7% 只发 1 个）
- 探索阶段合并 read/grep/find
- 评估 PTC（程序化工具调用）—— GoDex 当前无此能力

**验收方式**：同一批任务重跑，对比「模型往返次数」与「墙钟耗时」，基线已就绪。

## 环境约束（重要）

- 重启会同时中断：用户的长对话、当前会话、以及 PID 47794 的 `deep_eval_my500_c1` 评测任务
- **不要主动重启**，由用户决定时机
- 我自己的执行环境就运行在 PID 77242 内，重启即自我中断

## 复现脚本清单

```bash
python3 .godex/tmp/baseline_report.py        # 模型往返 + 工具轮次
python3 .godex/tmp/tools_per_response.py     # 并行度（以响应为边界，修正版）
python3 .godex/tmp/local_overhead_fixed.py   # 真实本地开销
python3 .godex/tmp/context_growth.py         # 上下文 vs 延迟
python3 .godex/tmp/final_analysis.py         # 分 channel + bash 链式比例
python3 .godex/tmp/session_weight.py         # 会话重度分布
python3 .godex/tmp/contention_test.py        # 慢尾聚集性
python3 .godex/tmp/retry_hypothesis.py       # 重试/错误假设
python3 .godex/tmp/phase_diff.py             # 内部阶段差异
python3 .godex/tmp/persistence_cost.py       # 输出体积假设
```

全部只读 SQLite，不发起模型调用。
