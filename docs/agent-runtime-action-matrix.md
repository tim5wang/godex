# 用户入口与 Agent 授权动作

> 状态：Active / Implemented（M1 B05d）
> 范围：桌面、看板、模板、附件交付、MCP、Skill 和会话设置。

「按需」表示工具描述经 `task_capabilities` 发现，选中后才投影动作 schema。「已有」表示经既有工具目录和执行路径提供。「待接入」标记后续可委托的动作。「人工」表示由当前用户或操作员操作，原因列在表内。Web 和终端请求按实际身份和资源执行，模型输入里的身份、绑定或授权字段不能发放权限。表内测试文件路径均以仓库根目录为准。

## 桌面与看板

| 用户操作与入口 | Agent 动作及限制 | 回归 |
| --- | --- | --- |
| 创建桌面并可选关联原会话，`POST /v1/work-contexts`，草稿经 `/v1/work-context-drafts/{id}` 查看或确认 | **按需**。未绑定的工作桌面模板会话可准备草稿。**人工**确认，核对当前 owner、节点、绑定状态并保存回执。 | `internal/services/backend/work_desktop_drafts_test.go` · `internal/runtime/httpapi/routes_work_desktop_drafts_test.go` |
| 查看、编辑架构，发布草稿与补偿，`/v1/work-contexts/{id}/architecture` | **按需** `desktop_architecture_read`、`desktop_architecture_preview`。lead 可预览，绑定的成员可读。正式写入须匹配预览、目标版本和当前授权，用户可从 Web 确认或撤回。 | `internal/services/backend/turn_capabilities_test.go` · `internal/core/workcontext/architecture_operations_test.go` |
| 修改目标、计划、检查点、资源、事实与关联，`registerWorkContextRoutes` | **已有**。绑定会话通过 `work_context` 查看状态、写检查点、维护获准的资源并提出知识变更。**待接入** D1，逐项迁移可委托的细粒度操作。**人工**重设主会话、解除绑定及确认知识提升，涉及后续访问范围或正式事实。 | `internal/runtime/httpapi/routes_work_contexts_test.go` · `internal/services/backend/work_context_collaboration_test.go` · `ui/web/e2e/work-desktop.spec.ts` |
| 创建委派卡，`POST /v1/work-contexts/{id}/delegations` | **已有** `work_context delegate`。仅主会话执行，卡片关联当前桌面。**待接入** D2，给创建委派及受限更新添加可发现的动作。 | `internal/services/backend/work_context_collaboration_test.go` |
| 查看已委派卡、预览和运行，`GET /v1/taskboard/cards/{id}`，`POST /v1/taskboard/cards/{id}/execute` | **按需** `desktop_card_read`、`desktop_delegation_preview`、`desktop_delegation_start`。只允许 lead 操作当前桌面的卡，同轮预览约束卡、模板和工作目录版本。 | `internal/services/backend/desktop_taskboard_actions_test.go` |
| 看板验收、项目管理和全盘维护，`PATCH /v1/taskboard/cards/{id}`、`/v1/taskboard/projects`、`/v1/taskboard/reconcile` | **人工**验收、强制完成及项目配置，分别代表验收责任和工作区边界变更。**已有**独立 PJM 有全盘职责，桌面会话只可使用绑定卡片的工具，不能运行全盘 reconcile。 | `internal/plugins/taskboard/ledger_test.go` · `internal/plugins/taskboard/tools_scope_test.go` |

## 模板与交付

| 用户操作与入口 | Agent 动作及限制 | 回归 |
| --- | --- | --- |
| 查看、新建或编辑模板，`/agents` 与 `/agent-templates` | **按需** `inspect_agent_template`、`prepare_agent_template_draft`。在已授权的本机桌面主会话中可检查版本并提案。校验已登记的模型、内核、工具及已安装的 Skill。已存在模板的内核和工作区由原配置限定。 | `internal/services/backend/template_drafts_test.go` · `internal/core/templates/drafts_test.go` |
| 查看字段差异、发布草稿和删除模板，`/agent-template-drafts/{id}`、`/agent-template-drafts/{id}/approve`、`DELETE /agent-templates/{id}` | **人工**。提案所有者须以当前操作员权限确认，保持发布与注册表删除的责任边界。发布按基准版本比较，重复确认重放原回执。内置和 package 模板只读。 | `internal/runtime/httpapi/routes_template_drafts_test.go`（含真实 Web Token 确认）· `ui/web/e2e/turn-capabilities.spec.ts` |
| 上传、下载附件，`POST /sessions/{id}/attachments`、`GET /sessions/{id}/attachments/{attachmentID}` | **已有** `attach_file` 交付有读取权限的现有文件，下载依据当前会话访问权限。**待接入** D3，统一有类型的交付引用并按需加载对应工具。**人工**确认外发目标及范围，当前会话权限不能外推。 | `internal/runtime/httpapi/httpapi_test.go` · `internal/tools/file_test.go` · `internal/agent/tool_sandbox_test.go` |
| 使用交互式卡片查看输出或提交表单 | **已有** `ui_card` 支持现有组件类型。**待接入** D3，将组件、参数 schema、提交和授权绑定到同一交付及版本。 | `internal/tools/ui_card_test.go` |

## MCP、Skill 与会话设置

| 用户操作与入口 | Agent 动作及限制 | 回归 |
| --- | --- | --- |
| 查看 MCP 状态，`GET /v1/mcp/status`、`/mcp list\|tools\|load` | **已有**。通过 `mcp` bundle 的已配置资源、prompt 和工具入口查询或调用，使用当轮有效工具权限。**待接入** D4，将获准服务的具体动作按需投影。 | `internal/services/commands/commands_mcp_test.go` · `internal/tools/mcp_test.go` |
| 登记、修改、测试或删除 MCP server，`/v1/mcp/servers` | **人工**。节点操作员控制命令、凭据和信任的远端；模型只使用已配置的能力。 | `internal/runtime/httpapi/center_local_gate_test.go` · `internal/runtime/httpapi/routes_mcp_test.go` |
| 查找、装载、展开、卸载或安装 Skill，`/skills`、`/sessions/{id}/skills`、`/skills …` | **已有** `skill` 的目录和按需读取、会话装载及现有安装路径，取决于工具可用性。**待接入** D4，将任务期选择与跨轮装载拆出。**人工**维护节点信任源、删除已安装 Skill。 | `internal/tools/skill_test.go` · `internal/services/commands/commands_test.go` · `internal/agent/runtime_test.go` |
| 发起、恢复、取消、订阅回合，`/sessions`、`/sessions/{id}/events`、TUI | **按需**。Agent 只选择和释放本轮能力。**人工**可从 Web 或 `/capabilities` 查看、撤销，由会话权限和当前运行状态决定是否允许。 | `internal/runtime/httpapi/session_entry_test.go` · `internal/runtime/httpapi/routes_turn_capabilities_test.go` · `internal/services/backend/turn_capabilities_process_test.go` |
| 修改会话模型或外部内核设置，`/model`、`POST /sessions/{id}/model`、`acp-model`、`acp-reasoning-effort` | **待接入** D5，提出任务级配置建议并展示影响。**人工**确认会话默认或可信配置变更，避免模型扩大自身权限、预算和数据目的地。 | `internal/services/commands/commands_test.go` · `internal/acp/server/agent_test.go` |
| 修改主机默认、Provider 凭据、权限策略或身份配置，`/config` | **人工**。设置影响全节点的执行、凭据和其他会话。 | `internal/runtime/httpapi/config_admin_gate_test.go` |

## 后续可委托动作

| 任务 | 实施边界与验收 | 依赖 |
| --- | --- | --- |
| D1 桌面计划和资源维护 | 从已有 `work_context` 动作提取基于当前绑定的计划、检查点和资源操作。验证跨桌面拒绝、并发 revision 冲突和单动作撤销。 | B03、B04 |
| D2 委派创建、卡片更新与执行观察 | 根据现有看板动作拆出草稿创建、获准字段变更、执行状态和证据读取。验证重复提交只生成一个卡片，worker 不可回写人工验收结论。 | C03 |
| D3 附件及结构化交付 | 对已授权文件、图表、表单投影最小 schema，提交按会话、交付 ID 和 revision 验证。验证 Web 刷新、重放与降级。 | C01、C02 |
| D4 MCP 与 Skill 任务内选择 | 从已配置服务和已安装 Skill 发现，用后释放临时 schema 或上下文。验证拒绝隐藏服务和跨任务残留，保留已有 slash 命令。 | B03、R01 |
| D5 会话运行时配置草稿 | 提议已登记的模型、内核、Skill 或工具子集，由宿主校验和用户确认。验证并发编辑、重启、撤销恢复以及不扩大原有授权。 | B05c、B06 |

新增动作时在同一个变更中登记 schema 来源、可信身份、资源范围、写入与重放规则、涉及的测试，并同步维护本表和相关的多租户授权面。 [多租户授权矩阵](./multi-tenant-authorization-matrix.md)
