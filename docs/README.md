# GoDex 文档索引（docs/）

> 本索引帮助快速定位每份文档的用途、状态与相互关系。
> 修订日志：2026-08-12 首次建立索引；统一文档状态头与修订日志约定，标注被合并/被取代的旧文档。
> 2026-08-28：补充 taskboard-plugin-design.md 条目（taskboard 插件已交付 M1/M2/M2.5）。
> 2026-08-31：补齐全部顶层文档索引；加入功能实现矩阵、全模块审查与自动 `docs-check`。
> 2026-09-03：文档整理（对标 DSH）：新增「读者速查」分层导航、新增 E. 文档组织区与整理方案（documentation-organization-plan.md）、补收 agent-template-agent-implementation-design.md 并规范化其状态头。
> 2026-09-30：新增当前技术债审计与分阶段优化方案。
> 2026-09-30：新增 VitePress 文档站，按「入门 / 开发 / 参考 / 部署」组织当前权威内容；本页继续作为完整状态索引。

## 状态约定

| 状态 | 含义 | 使用建议 |
|------|------|---------|
| **Active** | 当前权威文档，以它为准 | 实现、评审、排期以此为据 |
| **Implemented** | 已落地的当前契约或实现记录，通常与 Active 组合 | 以代码/help/测试为事实源，文档解释边界 |
| **Partial** | 主链已落地但仍有明确缺口 | 先查文首实现矩阵，不把剩余设计当承诺 |
| **Draft / Plan** | 设计草案或实施计划，尚未落地或部分落地 | 阅读了解方向，实施前需确认 |
| **Superseded** | 已被其他文档合并/取代，仅保留追溯 | 不要作为当前依据 |
| **Historical** | 历史记录（修复、验证、issue），内容可能过时 | 仅作参考 |
| **Analysis** | 实测或研究资料，不定义产品契约 | 结论需回到代码、help、测试或功能矩阵验证 |

## 读者速查（Quick Start by Role）

> 推荐使用 [VitePress 文档站首页](./index.md) 浏览；运行 `make docs-dev` 可在本地预览。下表保留 Markdown 直达入口。

| 读者 | 入口文档 | 说明 |
|------|---------|------|
| 终端用户 | [快速开始](./guide/getting-started.md) → [user-guide.md](./user-guide.md) → [extension-runtime-user-guide.md](./extension-runtime-user-guide.md) | 安装配置、日常使用与扩展运行时 |
| 开发者 | [开发指南](./develop/index.md) → [feature-implementation-matrix.md](./feature-implementation-matrix.md) → [架构参考](./reference/index.md) | 先查功能事实，再看架构与实现边界 |
| 部署运维 | [运维入口](./operations/index.md) → [self-deploy.md](./self-deploy.md) → [node-onboarding.md](./node-onboarding.md) | 自部署、节点接入与控制面 |
| 平台超管 | [admin-console-guide.md](./admin-console-guide.md) | 多租户控制台操作手册：租户管理、加入码、配额强制、代看授权、计量对账 |
| 历史查阅 | [release-notes-v1.4.0.md](./release-notes-v1.4.0.md)、[tools_issues.md](./tools_issues.md)、下方 Superseded / Historical 区 | 发布记录、工具排障经验 |

> 文档整理方案（对标 DSH 的借鉴点、读者分层、每篇处理方式）见 [documentation-organization-plan.md](./documentation-organization-plan.md)。

---

## A. 当前权威（Active）

| 文档 | 内容 | 备注 |
|------|------|------|
| [godex-optimization-roadmap.md](./godex-optimization-roadmap.md) | **优化路线图（统一版）**，含 P0-P6 分期定义、Phase 0-6 任务与完成状态 | **P0-P6 分期以本文档为准**；合并自 qm-roadmap / longtask-analysis / roadmap-high-roi / roadmap-runtime-hardening / architecture-v2-spec / agent-role-and-bundle-design |
| [architecture-v2-spec.md](./architecture-v2-spec.md) | GoDex 2.0 架构 SPEC（中文） | 含英文版 [architecture-v2-spec.en.md](./architecture-v2-spec.en.md) |
| [user-guide.md](./user-guide.md) | 用户指南：安装运行、配置、Provider、CLI、Web UI、工具、Memory、命令、HTTP API、自动化、安全、故障排查 | README 的补充细节；2026-08-15 全量重写对齐实现 |
| [desktop-shell.md](./desktop-shell.md) | Tauri 桌面壳的自托管结构与原生能力实现记录 | Active / Implemented；具体行为以当前源码为准 |
| [node-center-bridge-design.md](./node-center-bridge-design.md) | Node Center Bridge 架构、relay 与节点代理设计 | Implemented（2026-09-07）；协议事实以代码和测试为准 |
| [code-review-2026-08-15.md](./code-review-2026-08-15.md) | 代码与设计 Review 记录：文档↔实现不一致、代码侧发现、设计观察 | 2026-08-15 |
| [code-and-docs-review-2026-08-31.md](./code-and-docs-review-2026-08-31.md) | 全模块代码/架构/文档审查，含工具证据、测试基线与优先级 | 2026-08-31 |
| [technical-debt-audit-2026-09-30.md](./technical-debt-audit-2026-09-30.md) | 当前代码与文档技术债、验证结果及分阶段优化方案 | 复核基线为 HEAD `80e43f9` 加当时工作树；随后提交至 `e30bc36` |
| [feature-implementation-matrix.md](./feature-implementation-matrix.md) | 功能—实现—入口—权威文档单一索引 | **判断功能是否已实现时先查本文** |
| [project-structure.md](./project-structure.md) | 项目目录结构与分层规范 | |
| [memory-design-principles.md](./memory-design-principles.md) | Memory 模块目标、边界、组成与约束 | |
| [workflow-runtime.md](./workflow-runtime.md) | durable workflow runtime（长任务/多 agent） | |
| [scope-isolation-design.md](./scope-isolation-design.md) | Scope 隔离模型设计（roadmap 6.2，M1-M5 已完成） | |
| [taskboard-plugin-design.md](./taskboard-plugin-design.md) | taskboard 插件设计与实现参照：核心看板、模板执行/PJM、协作与 reconcile 分文档演进 | baseline 已实现，剩余项查功能矩阵 |
| [taskboard-collaboration-design.md](./taskboard-collaboration-design.md) | research 传递与路径冲突四闸门 baseline；依赖拓扑/经验回流仍 Planned | Active / Partial（2026-08-31 核对） |
| [taskboard-reconcile-design.md](./taskboard-reconcile-design.md) | 手动 reconcile P0 已实现；自动调度、历史、dry-run/auto-recover 仍 Planned | Active / Partial（2026-08-31 核对） |
| [work-context-desktop-design.md](./work-context-desktop-design.md) | 聊天内工作桌面、持久工作主线、委派与记忆治理 | Implemented baseline；个人 SQLite、委派执行会话绑定、事件下钻与架构声明已落地，团队共享仍待评估 |
| [agent-role-and-bundle-design.md](./agent-role-and-bundle-design.md) | AgentTemplate 人才市场、对话/TaskBoard/Biz/PJM 多入口设计与实现映射 | M1–M3、M4 P1、M5 P1–P3 已落地 |
| [per-session-workspace-plan.md](./per-session-workspace-plan.md) | Per-Session 工作目录（已实施 2026-07-31） | |
| [self-knowledge-design.md](./self-knowledge-design.md) | 自我认知：功能点以 `// godex-feature:` 注释为单一事实源，go:generate 提取编译进二进制，`godex_docs` 工具 / `godex docs` CLI 自查 | Implemented（v1.4 落地，40 个功能点覆盖 README 全部核心特性） |
| [spec-of-chat-layout-optimize.md](./spec-of-chat-layout-optimize.md) | Web UI 聊天工作区升级 SPEC（M0/M1 已落地） | |
| [p0-p4-visualization-design.md](./p0-p4-visualization-design.md) | P0-P4 可视化设计（A1/A2/B1/B2/C1 完成，A3/B3/C2 待办） | |
| [node-onboarding.md](./node-onboarding.md) | 节点接入手册（2026-08-06） | |
| [admin-console-guide.md](./admin-console-guide.md) | **平台超管控制台使用手册**：租户管理、加入码、节点可见性与配额强制、代看授权、转发计量与对账；含十分钟上手、手把手验收路径与 curl 速查 | Active（2026-10-26；文档内命令均在真实实例上实测，可用 `scripts/smoke_admin_console.py` 复验） |
| [self-deploy.md](./self-deploy.md) | 自部署指南（mycloud） | |
| [vscode-acp.md](./vscode-acp.md) | VS Code ACP Client 集成指南 | |
| [agent-step-platform-design.md](./agent-step-platform-design.md) | Agent Step 产品边界与冻结决策 | Phase A/B/C 已实现 |
| [agent-step-platform-details.md](./agent-step-platform-details.md) | Agent Step Phase A HTTP/MCP/认证/输出契约 | 已实现，契约以 routes/tests 为准 |
| [agent-step-sdk.md](./agent-step-sdk.md) | Agent Step TypeScript SDK | Phase B 已实现 |
| [business-agents-console-design.md](./business-agents-console-design.md) | Business Agents 管理台设计与实现基线 | UI/API 已存在，后续项按文档标注 |
| [business-flow-runtime-design.md](./business-flow-runtime-design.md) | Business Agents 四层混合智能 Flow 运行时设计（固定编排→低成本决策→LLM 兜底→人工），Flow Spec v1、F0–F4 分期 | F0–F2 已落地（§13/§17），P2.1–P2.5 已落地（§18–§21），画布主体重构（FlowGram = bytedance/flowgram.ai 集成）+ Agent 辅助闭环设计已落地（§22） |
| [business-flow-canvas-guide.md](./business-flow-canvas-guide.md) | 业务编排画布操作、Flow Designer Agent 协作流程、Session/Lane 配置与运行观测指南 | Active / Partial；C/D 仍有媒体与多进程等端到端缺口 |
| [extension-runtime-user-guide.md](./extension-runtime-user-guide.md) | Package/MCP/ACP/WASM 使用与信任边界 | Active |
| [compaction-optimization-plan.md](./compaction-optimization-plan.md) | Compaction Phase 1-4 实施记录与验收 | 已落地 |
| [session-timeline-inspector.md](./session-timeline-inspector.md) | Timeline inspector 数据与 UI 契约 | 阶段 1/2 已实现 |
| [agent-template-agent-implementation-design.md](./agent-template-agent-implementation-design.md) | Agent 模板指定外部 agent 内核设计方案 | M1 已实施（2026-09-02），M2 已实施（2026-09-03），M3 待做 |

## B. 演进设计与历史实施记录（含剩余 Planned 项）

| 文档 | 内容 | 备注 |
|------|------|------|
| [godex-architecture-governance.md](./godex-architecture-governance.md) | 会话级 Agent 治理、交付、多 Agent、gmem、跨节点和 Go 包的演进计划 | Partial（M0、M1 已实施） |
| [godex-architecture-governance-backlog.md](./godex-architecture-governance-backlog.md) | 架构治理的任务依赖、代码范围、验收和回退 | Partial（M0、M1 已实施） |
| [godex-refactor-baseline.md](./godex-refactor-baseline.md) | 上下文、渠道交付、前端体积、发布产物和启动的可复测记录 | Analysis（A03） |
| [conversation-runtime-orchestration.md](./conversation-runtime-orchestration.md) | Agent 按任务自主组合能力的产品行为、权限、执行状态与验收场景 | Partial（M1 已实施，M2 延伸交付和委派） |
| [agent-runtime-action-matrix.md](./agent-runtime-action-matrix.md) | 用户入口与 Agent 动作、人工权限、回归测试及后续可委托任务 | Active / Implemented（M1 B05d） |
| [research_of_dsh_for_godex_optimize.md](./research_of_dsh_for_godex_optimize.md) | DSH/Cordis → pluginrt/toolruntime/WASM/ACP 演进记录 | 阶段 0/A/B 与 P1–P4 已落地，C 为 MVP/演进 |
| [p3-foundations-design.md](./p3-foundations-design.md) | Flow 画布、执行可观测性、节点库与运行时上下文的前置设计 | Draft；落地情况以功能矩阵与源码为准 |
| [work-context-attention-economics.md](./work-context-attention-economics.md) | 工作桌面的注意力经济学：三种实践（桌面/看板/Agent Team）的成本坐标系、现有实现的杠杆缺口（收件箱不完整/缺杠杆排序/无动词/无配额）、L1-L5 增强方案与分期门禁 | Partial（2026-11-07）；§3 为代码实证基线，AE1（收件箱完整化+合批+杠杆排序）已实施见 §6.1，AE2–AE5 已实施见 §6.4–§6.6 |
| [work-context-adoption-candidates.md](./work-context-adoption-candidates.md) | 工作桌面「借鉴候选」评估：7 条 + 安全面 2 条的逐条代码实证核对与建议（含两处与候选描述不符的纠正） | Analysis（2026-11-11）；不改代码，只交付评估结论 |
| [node-mesh-design.md](./node-mesh-design.md) | Node Mesh v2 实现与剩余路线 | Phase 1–3 已完成，Phase 4/5 Partial |
| [remote-sandbox-design.md](./remote-sandbox-design.md) | A 会话 + B 工具执行的远程沙箱设计 | Draft（待确认后实施） |
| [multi-tenant-commercialization-design.md](./multi-tenant-commercialization-design.md) | 商业化多租户设计（SaaS 中继 · 订阅制）：身份/租户模型、节点归属与可见性、NodeAccess 重构、只转发边界、两档订阅、账号面（§3.7）；含 5 处阻断项实证 | Active / Partial（P0–P3 主体已落地；未完成项见 §8 状态表与 §9）；§1 为可复现现状 |
| [multi-tenant-authorization-matrix.md](./multi-tenant-authorization-matrix.md) | 多租户越权面与测试矩阵：六类「到某节点」面 + 策略层 + 中心/平台面 + 数据面的闸门与对应回归测试；新增面时的维护约定 | Active / Implemented（2026-10-28 核对） |
| [nk-per-node-migration-plan.md](./nk-per-node-migration-plan.md) | `nk_` 改 per-node 的迁移与重下发方案：现状实测（全局单凭据解锁哪些面）、双认零中断迁移、节点自助重下发、验收与回滚；§7 三项决策已批准 | Implemented / Partial（P1+P2 已落地；P4 清空全局值待部署后执行） |
| [p0-principal-migration-inventory.md](./p0-principal-migration-inventory.md) | P0 鉴权迁移入口清点：268 处路由 × 8 鉴权族、逐入口改为 Principal 后的行为、迁移顺序；附带 3 个安全发现（terminal 无鉴权、DELETE 谎报成功、fail-open） | Historical（P0 已完工，本文件为当时的启工清点）；§4.1 为实测复现 |
| [big-file-split-plan.md](./big-file-split-plan.md) | 四个大文件拆分的历史方案与当前结果 | Go 三项完成，ChatPage Partial |
| [cache-optimization-plan.md](./cache-optimization-plan.md) | Cache & Tool 优化实施记录 | 1.1–2.3 完成，adaptive TTL Planned |
| [tui-bubbletea-design.md](./tui-bubbletea-design.md) | 统一多入口架构设计记录 | Historical / Implemented |
| [voice-plugin-extensibility-design.md](./voice-plugin-extensibility-design.md) | turn middleware + plugin UI/config + voice L2 | 基础 ui_card/voice 已实现，插件化部分 Planned |
| [plugin-system-evolution-plan.md](./plugin-system-evolution-plan.md) | 插件 routes/services/schedule/UI 演进 | P-A/P-C/P-D 已实现，P-B Partial |
| [prd-asl-engine.md](./prd-asl-engine.md) | Agent 流程固化语言/引擎调研 PRD | Draft，待评审；不包含实现承诺 |
| [prd-browser-use-inside.md](./prd-browser-use-inside.md) | Agent 浏览器实时画面内嵌方案调研 | Draft，待评审 |
| [prd-desktop-app-wrap.md](./prd-desktop-app-wrap.md) | 桌面版与 App 版 WebView 容器调研 | Draft，待评审 |
| [prd-desktop-pet-android-watch.md](./prd-desktop-pet-android-watch.md) | 桌宠与 Android Wear OS 客户端调研 | Draft，待评审；手表部分已被 prd-wearos-watch-client.md 取代 |
| [prd-wearos-watch-client.md](./prd-wearos-watch-client.md) | Wear OS 手表客户端（腕上遥控器）调研 + 设计：同类应用拆解、绑定/多端互操作、低功耗约束、分期验收；UI 设计稿见 [docs/public/mockups/wearos/](./public/mockups/wearos/README.md) | Draft，待评审；含 15 张圆屏 HTML/SVG 设计稿 |
| [prd-xiaomi-watch5-compat.md](./prd-xiaomi-watch5-compat.md) | 小米 Watch 5 兼容性分析：国行 HyperOS 3 与海外 Wear OS 6 均为 Android 底子（统一按 Wear OS 栈开发）、无 GMS 影响（FCM 作废/侧载分发）、操作手势对照、15 稿逐条判定 | Draft，待评审；结论优先读 §1 |
| [wearos-watch-implementation-plan.md](./wearos-watch-implementation-plan.md) | 手表客户端实施方案 + 交付记录：门禁结论、后端 W1–W10 契约、App 架构、手机桥接推送、分期与验收、已实现/待完善清单；含 6 屏截图 | Implemented；仅剩门禁 0.6（常驻活动真机渲染），其余有结论 |
| [wearos-center-proxy-multi-node.md](./wearos-center-proxy-multi-node.md) | 手表端「中心代理」多节点遥控：调研 + 实施记录（与 Android/PC 端远程方式一致）；含 503 根因修复 | Implemented（2026-10-25，真机验证） |
| [wearos-watchface-capability.md](./wearos-watchface-capability.md) | 真机表盘能力探测：小米 MIWEAR 表盘槽位形态、第三方不可行结论、实际交付的三张「面」 | Analysis（实测记录；结论已回写实施方案） |

## C. 已合并 / 被取代（Superseded）

> 这些文档的规划内容已合并进 `godex-optimization-roadmap.md`，或已被修订版取代。**保留仅作追溯，勿作当前依据。**

| 文档 | 被谁取代/合并 |
|------|--------------|
| [qm-roadmap.md](./qm-roadmap.md) | 已合并入 godex-optimization-roadmap |
| [longtask-analysis.md](./longtask-analysis.md) | 已合并入 godex-optimization-roadmap |
| [roadmap-high-roi.md](./roadmap-high-roi.md) | 已合并入 godex-optimization-roadmap |
| [roadmap-runtime-hardening.md](./roadmap-runtime-hardening.md) | 已合并入 godex-optimization-roadmap |
| [agent-template-board-design.md](./agent-template-board-design.md) | 草稿已吸收进 [agent-role-and-bundle-design.md](./agent-role-and-bundle-design.md)（agent 模板板块主设计文档） |
| [capability-enhancement-v1.md](./capability-enhancement-v1.md) | 已被 v2 修订取代 |
| [capability-enhancement-v2.md](./capability-enhancement-v2.md) | 产品化规划 v2（另一条规划线，非 P0-P6 分期来源） |
| [workflow-integration-plan.md](./workflow-integration-plan.md) | 被 Agent Step + Business Agents 接入路径取代 |
| [workflows-board-design.md](./workflows-board-design.md) | Workflows 页面已删除，只保留 UiCardView |

## D. 历史记录（Historical）

| 文档 | 内容 | 备注 |
|------|------|------|
| [p0-p6-e2e-validation.md](./p0-p6-e2e-validation.md) | 旧迭代的端到端验证清单 | **旧迭代遗留，P0-P6 定义以 roadmap 为准，勿以此文档为准** |
| [mobile-webview-compatibility.md](./mobile-webview-compatibility.md) | iOS/Android WebView 静态兼容性清单与实机验证项 | Analysis；实机结果待补 |
| [ui-ux-p0-p6-e2e-cases.md](./ui-ux-p0-p6-e2e-cases.md) | UI UX 优化测试用例（覆盖 Phase 0-6，基于 roadmap 分期） | Active（2026-08-12 按 roadmap Phase 0-6 重写） |
| [tui-hang-fix-2026-05-27.md](./tui-hang-fix-2026-05-27.md) | TUI 卡死问题排查修复记录 | |
| [issues.md](./issues.md) | issue 清单（多数已解决） | |
| [responses-protocol-plan.md](./responses-protocol-plan.md) | Responses 协议实施前方案；功能已落地 | Historical |
| [workflows-integration-guide.md](./workflows-integration-guide.md) | 旧 Workflows 第三方接入说明 | Historical |
| [release-notes-v1.3.0.md](./release-notes-v1.3.0.md) | v1.3.0 release record | Historical |
| [release-notes-v1.4.0.md](./release-notes-v1.4.0.md) | v1.4.0 release record | Historical |
| [release-notes-v1.5.0.md](./release-notes-v1.5.0.md) | v1.5.0 release record | Historical（已发布；tag `v1.5.0` 已推送） |
| [release-notes-v1.6.0.md](./release-notes-v1.6.0.md) | v1.6.0 release record | Historical（已发布；tag `v1.6.0` 已推送） |
| [codex-cache.md](./codex-cache.md) | Codex/Responses 端点缓存行为分析 | Analysis |
| [cache-hitrate-analysis.md](./cache-hitrate-analysis.md) | Cache hit-rate 实测分析 | Analysis（独立任务产物） |
| [tools_issues.md](./tools_issues.md) | 工具失败与规避经验日志 | Historical / Operational Log |

---

## E. 文档组织（Documentation Governance）

| 文档 | 内容 | 备注 |
|------|------|------|
| [documentation-organization-plan.md](./documentation-organization-plan.md) | 文档整理方案：DSH 对标、读者分层、分类目录与每篇处理方式 | 2026-09-03 建立，已落地部分见文内 |

---

## 常用速查

- **P0-P6 分期与完成状态** → `godex-optimization-roadmap.md`（唯一权威）
- **Web UI 可视化设计** → `p0-p4-visualization-design.md`
- **Memory 设计** → `memory-design-principles.md` + roadmap Phase 3
- **Scope 隔离** → `scope-isolation-design.md`（roadmap 6.2）
- **架构总览** → `architecture-v2-spec.md` + `project-structure.md`

## 文档维护规则

1. 新文档必须在开头注明：状态（Active/Draft/Superseded/Historical）、日期、一句话用途。
2. 内容被其他文档合并或取代时，在头部标注 `> 状态：Superseded（被 xxx 取代）`，不要静默删除。
3. 修改重要文档后，更新本索引的对应行。
4. 提交前执行 `make docs-check`；它会校验顶层索引覆盖、状态头和本地 Markdown 链接。
