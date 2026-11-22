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

Wear 行记录服务端行为，Web 行使用 Chromium 和模拟接口，IM 行使用本地组装或模拟客户端。R02 计划中的 IM 首段 300 字符约束属于后续验收。 [任务拆解](./godex-architecture-governance-backlog.md)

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
