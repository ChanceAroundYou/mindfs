# 项目负责人实际工具与验收矩阵

2026-12-27。本文回答三个问题：本轮实际能调用什么、每个写入动作由谁决定、结果怎么查和怎么恢复。产品口径见[策略放行与人工确认](../project-router.md#策略放行与人工确认)，实施进度与验收记录见[接管计划](../plans/2026-12-23-task-lifecycle.md#接管与退役验收)。

**证据分级。** 「双端实调」指真实客户端连接隔离的模拟模型服务调用指定工具并取得业务返回；「双端入参」指在该客户端模型请求中见到工具定义；「Go 实调」指服务级验证，不推断已完成线上模型调用；「测试断言」指本基线代码中的隔离用例；「历史联测」指接管计划里记录的此前运行结果，本轮未重跑。**下表历史测试的基线是本地 main `88de86ca` 的源码与隔离测试，不代表线上部署状态。** 部署与线上现场按接管计划单列核实。

**接口状态（2026-12-28）**：下方调用样本和运行时字段记录已发布旧版基线；G-WUV 的新 UI/API 形状是本地候选，尚未部署。候选工作台 JSON 以 `managed_tasks?: { task_id: string; review?: { run_id: string; state: string } }[]` 取代 `pilots`，不再包含 `occupied`、`pilot_task` 或读取续期字段。真实卡片列表仍按任务自身的 `project_managed`、节点、根目录和归档状态筛选。候选 `project_inspect` 移除 `preflight` 视图，`router_capabilities` 移除 `pilot_task` / `eligible`，目标条目使用 `task_id` / `available_for_task: boolean`。这项改名和删除均不代表现网已切换。

### G-WUV 本地工具变化

| 入口 | 使用与验收 |
|---|---|
| `project_tasks`、`project_inspect` | 在筛选与翻页前核对项目范围。用 `receipts` 查询节点事件的 Run 与序号，用 `owner_evidence` 逐页核对任务工作树 |
| `project_create_task` | 任务、首条留言、项目绑定在同一事务落库。按原消息和 `task_seq` 重试可复用原卡和已投递提案 |
| `project_request_repair`、`project_control_node` | 再次返修、恢复或排队续聊需核对 `repair_source`。支持原用户消息、直接前置结果与结构化反例，见[来源校验](../project-router.md#项目任务的验收返修和归档) |
| `router_start_runflow` | 已有工作流时核查新的本卡指令或前一阶段有效验收，换图和普通项目闲聊不能触发重复执行 |

12 月 28 日增量核对以 home 的 `f1f6a808` 为准。#310 的原节点已收到负责人答复。#312 在依赖解除且没有待答问题后，经显式接续进入原 Run 第 3 代。二者均有实际执行记录。原节点接续与交付复核分别核对。

按运行时输入核对时先调用 `router_capabilities({})`。返回清单来自本轮注入审批工具之后的最终绑定，当前工具的受理条件仍由服务在调用时重查。模型端没有成功建会话时无法从会话内自查，需要查看适配器错误。

## 已发布旧版工具能力：approval_policy 实测基线

`router_capabilities` 每项返回 `registered`、`bound`、`available`、`reason`、`approval_required` 和 `approval_policy`。这条分界是机器可读的，不靠模型或文档推断：

| 字段 | 取值 | 含义 |
|---|---|---|
| 动作工具 `approval_policy` | `owner_routine_auto; high_risk_requires_approval; timed_delegation_requires_approval` | 常规动作由负责人策略放行；高风险动作和限时委托仍需人工审批 |
| `project_review` 追加 | `direct_reply_requires_approval` | 纯回复复核的范围确认必须由用户作出 |
| 目标级 `approval_policy` | `owner_policy` / `timed_delegation` / `unavailable` | 当前卡落在长期负责人、限时委托还是不可用 |
| `approval_required` | 布尔 | 只在该动作确实落在人工侧时为真 |

两条容易误读的事实：

- **长期负责人绑定不要求人工审批组件在线。** 绑定有效即可执行日常动作；到期时间只属于限时委托或执行租约。
- **限时委托必须有审批通道且未过期。** 到期即失效，续期由用户作出；旧批准不能延长到原期限之外，也不能转给新负责人。

`reason` 单项取值是本表旧版实测字段：`task_router_only`、`pilot_required`、`pilot_ineligible`、`approval_channel_missing`、`workspace_user_turn_required`、`transcript_port_missing`、`not_bound_this_turn`、`not_registered`、`adapter_image_result_unsupported`。其中 `pilot_required`、`pilot_ineligible` 属于待退役的逐卡试点原因；候选目标资格统一由 `available_for_task` 表示。未通过入口授权时不会向模型下发自查工具。`decision_version_changed` 由外部上下文先改动计划引起，**只把写入与可变更工具标为不可用**，读取与观察仍然可用；在新回合核对变化后再继续写入。

## 读取与查证工具

下表中「任务」指旧 Task Router 的静态注册表，实际回合还受 turn gates 限制。项目的事件回合按主对话契约处理。

| 项目工具 | 任务 | 主对话何时可用 | Codex / Claude 证据 | 调用与限制 |
|---|---|---|---|---|
| `router_capabilities` | 无 | 读取授权 | 双端入参，Go 实调 | 注册、实际绑定、不可用原因、`approval_policy`、提案通道、当轮请求与下轮配置。指定 name 查 Schema。无法确认供应商最终路由 |
| `project_tasks` | 无 | 读取授权 | 双端实调 | 精确 ID 或编号，含归档。列表按 offset 翻页。旧字段仅兼容解码 |
| `project_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 本根只读视图，审批额外核对主账户。按事件及执行行取证 |
| `router_list_attachments` | 无 | 读取授权 | 双端入参，Go 实调 | 按当前项目主对话的已消费或已答复消息查引用，排除已停止消息 |
| `router_read_attachment` | 无 | 读取授权 | 双端入参，Go 实调 | UTF-8、DOCX 正文及带文本层的 PDF，按字符分页 |
| `router_view_image` | 无 | 当前项目读取权限 | Codex 客户端向模拟服务返回 input_image，Claude Code 实际 CLI 向模拟模型服务返回可解码的原生 JPEG，上传附件另经 SDK 验证 | 用户图片、工作树截图和 Playwright 录屏帧。沿用项目读取范围与图片大小限制。适配器不支持图片结果时返回 `adapter_image_result_unsupported` |
| `router_read_resource` | 同名不同操作 | 读取授权 | 双端入参，Go 实调 | 项目侧按相对路径读报告，旧 Task Router 的 scope、task 和 worktree 操作不会转接 |
| `router_browser_inspect` | 无 | 读取授权 | 双端入参，真实 Playwright 录制包离线验证 | 只读录制的 DOM 片段、控制台警告和错误、页面异常及帧号 |
| `project_find_files` | 无 | 读取授权 | 双端入参，Go 实调 | 目录和文件名查询 |
| `router_search_code` | 无 | 读取授权 | 双端入参，Go 实调 | 字面量和文件名 glob，返回行号、上下文、截断与后续 offset。单文件 1 MiB，每次最多 2 万项、64 MiB。scan_incomplete 时缩小目录 |
| `router_git_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 默认查分支、HEAD、脏文件与统计。history 或 commit 二选一，不接受任意选项 |
| `router_read_archive` | 无 | 本项目主对话的当轮读取授权、Live Compact 已开启 | Codex 与 Claude 客户端连接本地模拟上游，验证折叠、分段回读和统计 | 只接受当轮折叠卡的 `archive_id`。可选 `offset` 和 `max_bytes` 以 UTF-8 字节计，每次最多 16 KiB，按 `next_offset` 续读。回合结束后编号失效 |
| `router_read_file` | 有 | 读取授权 | 双端实调 | 文件范围，拒绝敏感路径和链接 |
| `router_read_log`、`router_read_git_diff` | 有 | 读取授权 | 双端入参 | 既有日志尾部与单文件差异能力 |
| `router_validate_runflow` | 无 | 读取授权 | 双端入参，Go 实调 | 预检内联图的结构与节点参数，不申请审批或启动执行 |
| `project_peer_status` | 无 | 主控项目主对话的有效读取回合 | 回合、收据与目标端校验测试 | 只读查询已连接节点项目，重新核对两端绑定及来源权限 |
| `project_peer_select`、`project_peer_create_task` | 无 | 主控项目主对话的用户工作台回合 | 双端模拟中继、目标选型、幂等建卡及回合失效测试 | 目标项目重新核验绑定和停止状态，不改变目标端权限 |
| `project_create_task` | 无 | 原始工作台用户消息、有效绑定和审批账户 | Codex 实调，Claude 名称校验 | 建卡回执与 Worker 执行是不同证据；旧版移交失败处理只作历史 |
| `router_read_node_session` | 有 | 当前项目任务范围、读取委托和会话读取端口 | Go 执行行校验 | 仅当前 Run 的执行行和已关联会话。查询文本、最近已完成工具类型与状态。无工具参数，不声称正在执行 |

## 写入动作：谁决定、记在哪、怎么恢复

**常规动作不经过用户审批队列。** 服务把策略决定与执行认领一次写入同一账本，署名是控制器而非虚构的用户批准。因此下面这些动作的可用条件不是「有一张待批卡」，而是绑定有效、目标属于本轮、执行前提仍成立。

| 动作 | 适用授权 | 决策者 | 记录 | 回执 | 恢复路径 |
|---|---|---|---|---|---|
| `router_start_runflow`（常规图） | 长期负责人绑定或有效限时委托；图内只含 agent / notify / human_gate / condition，嵌套 loop 递归同样判定 | 负责人策略 | `pending_asks` 行 `decided_by=controller`、`decision_note=project-owner-policy-v1`、`execution_claimed_by` 同一标识、`expires_at` 为空 | `started` + `action_id` + `run_id` | 重复请求按原动作号返回同一 Run；结果未知先查原卡与节点执行代次，不换号重发 |
| `project_record_acceptance`、`project_request_repair`、`project_complete_task`、`project_archive_task` | 同上；另需任务阶段、当前 Run 与执行代次匹配 | 负责人策略 | 同上；回执与业务写入同事务提交 | `processed` + 原 `action_id` | 同一回合重复调用返回原动作号；中断后按原认领和持久回执对账，缺证保持未知 |
| `project_schedule_check`、`project_control_node`、`project_control_run`（pause / resume / answer） | 同上；`edit` 只在图常规时放行 | 负责人策略 | 同上 | 原动作号与状态 | 代次或版本变化后旧动作失效，重新核对再提交 |
| `project_review`（限定 `delivery_files` / `dependency_files`，或整份提交） | 同上；复核者按批准时冻结的配置 | 负责人策略 | 同上；复核结论另存 `review` 视图 | `review_running` / `review_reused` / `review_failed` / `review_unknown` | 核对旧回执后，负责人可在授权内按当前版本直接发起新的只读复核。已有复核运行时等待原结果。后台不自动重投 |
| `project_review`（`direct_reply=true`） | 有效绑定 | **用户** | 原审批卡，`decided_by` 为空直到用户决定；执行后只认用户决定 | `approval_requested` | 用户批准后由服务重查身份、绑定、代次和申请内容；重复回调只核对原结果 |
| 无 Run 历史对话交付（省略 `run_id`，`direct_files`） | 有效绑定；核对历史原文与已完成回复 | **用户** | 原审批卡 + `evidence_ref` | `approval_requested` | 新增要求、内容变化或出现 Run 都使旧审批失效 |
| 限时委托下的任何动作 | 未过期的限时委托 + 审批通道在线 | **用户** | 原审批卡与到期时间 | `approval_requested` 或原结果 | 到期即失效；续期由用户作出，不能沿用旧批准 |
| 图内含非常规步骤或嵌套步骤超出常规集合 | 需要审批通道 | **用户** | 无审批通道时不落任何认领记录 | `approval_requested`，或拒绝执行 | 缺通道即拒绝，不静默降级为直连执行 |
| R02 七类（删数据、停服、花钱、对外发消息、改产品方向、建或轮换密钥、改权限）及合入、发布、拆工作区、永久删除 | 用户当次批准 | **用户** | 原审批卡 | `approval_requested` | 批准只应用一次，不能延长到原期限之外 |

**记录怎么读。** `project_inspect` 的 `approvals` 视图返回 `decided_by`、`decided_at`、`executed_at`、`execution_unknown_at` 与从执行结果取出的 `action_id`、`result_run_id`，用于区分用户决定与控制器策略记录。策略标识 `project-owner-policy-v1` 写在 `decision_note`，该视图不返回此列，需要时另查账本。CLI 发起的写入另在本机 `cli-receipts.db` 登记作用域、动作摘要和请求号，只记 HTTP 结果，不存正文与令牌。**控制器署名的记录不得展示或汇报成用户批准。**

## 复现与对账

- 用 `project_tasks({"task":"task_d83d19ce2859f201"})` 或 `project_tasks({"task":"#295"})`。两个选择值不会在同一 Schema 出现。Codex Responses 显式发送 `strict:false`，保留服务端严格解码。真实客户端测试以独立数据库复刻同一编号，生产任务另用 CLI 只读回查。
- **旧版历史用法**：`project_inspect({"view":"preflight"})` 曾返回归属、代次、冻结、未决认领、主对话绑定和阻塞原因。G-WUV 候选不再提供该逐卡视图；任务事实从 `project_tasks`、`events`、`runs`、`nodes`、`receipts`、`acceptance` 等现有视图核对。候选尚未发布，旧版运行时行为以部署版本为准。
- 用 `router_list_attachments({})` 查询附件，按 `next_before` 传给 `before` 翻页。当前消息第一张图片可用 `router_view_image({"order":1})`，历史附件另带 `message_id`。工具从工作台用户原文中识别独立成行的上传引用，每条最多 32 个，兼容本根旧的绝对上传路径。消息保留引用，读取时使用当时磁盘上的文件，不保证文件未被替换。
- 上传正文用 `router_read_attachment({"order":1})`。报告用 `router_read_resource({"path":"reports/check.docx"})`，可以加 task_id 和 worktree_id。原文件上限 12 MiB。文本最多 2 MiB，按 4000 字符分页。PDF 依赖节点的 pdftotext，不做 OCR。图片限 PNG、JPEG、GIF 首帧，最多 1600 万像素，重编码为 JPEG，单图上限 3 MiB。图片像素无法自动脱敏。
- 查看测试记录可用 `router_browser_inspect({"path":"reports/trace.zip"})`。也可传 order 和可选 message_id 检查上传包。用 `router_view_image({"path":"reports/trace.zip","frame":1})` 查看截图。DOM 增量引用用 […] 标出，结果不包含网络记录和表单值，不连接浏览器或访问站点。
- 用 `project_inspect({"task":"#295","view":"events"})` 查任务历史。用 `routing` 查调度事件，`wake` 查当前项目实例主收件箱的 received、consumed、processed 时间，不读取普通聊天订阅。旧任务没有此种回执时不可据此判定未送达。查询不执行重投或自动接续。
- `pending` 是待处理审批和问题。另用 `approvals` 查原审批状态、决定和执行回执，`runs` 看版本与引擎绑定，`nodes` 看执行行和最近输出，`receipts` 查节点事件，`acceptance` 查验收证据，`worktrees` 查工作树。缺表或查询异常报不可用，空结果只代表对应视图无记录。分页是当前快照，跨页期间发生更新时按稳定 ID 去重。
- 用 `router_search_code({"query":"project_tasks","path":"server","glob":"*.go","limit":10,"context_lines":2})` 查注册与调用。文件、搜索、日志和 Git 读操作都可带 task_id 选择项目内的任务工作树，另可传已登记的 worktree_id。核验本根任务、目录实际位置、注册与分支，无法证明时拒绝。项目外工作树暂不开放。

用 `mindfs task runs <id>` 查看节点执行行。审批中、未确认启动、执行中与结果未知在工作台分别展示。队列消息号不能充当 Run 收据。

主账户启动时检查已批准且未领取的项目动作。仅在账户、有效期、绑定、代次、原审批快照和执行前提仍匹配时续接。也可由原账户用相同决定和备注重试，执行仍须原子领取。已领取、未知或结算的操作不能通过该入口重放。服务启动先将中断的 `executing` 标为未知，再以原决定、认领和持久回执对账复核发起与任务完成。无凭据的操作继续保留未知。**旧版历史字段**：`router_capabilities.pilot_task` 反映本轮绑定的任务，`targets` 中的 `eligible` 表示逐卡试点资格。候选目标项使用 `task_id` 和 `available_for_task`，不再暴露这两个试点字段；候选尚未上线，查询时先按真实 `router_capabilities` 响应处理。

工作流可在 agent 节点 `params.project_check_report` 登记相对路径。以 `project_inspect({"view":"check_report","task":"#296","run_id":"…","node_id":"…"})` 查看已批准原图对应、已完成且会话唯一的节点报告，并持久化观测记录。限 1 MiB 内的 JUnit XML，需核对已提交的 Git 版本。用相同参数改为 `check_status` 查快照是否已失效。报告内容属于外部输入，`reported_pass` 只描述 Worker 报告，不能代替独立复核。Git 项目中的原根交付和独立工作树都必须绑定通过复核的提交。

旧入口工具及运行时留言移交机制是旧版兼容行为。候选契约按当前项目身份解析任务范围，留言与 Worker 事件仍按原消息、任务和收据对账；旧版服务尚未随本地候选退役。

## 旧入口 35 项与缺口

[工具清单](../../server/internal/kanban/testdata/router_surface.json) 覆盖旧入口 35 项工具及项目主对话专用的 `router_read_archive`。以下工具在旧 Task Router 已注册，在项目入口未直接绑定，两种适配器均不应当据此推断可调用。

`router_answer_ask`、`router_archive_task`、`router_ask_user`、`router_cancel_node`、`router_complete_task`、`router_edit_runflow`、`router_edit_workflow`、`router_finish_worktree`、`router_inspect_node`、`router_inspect_runflow`、`router_inspect_task`、`router_inspect_workflow`、`router_inspect_worktree`、`router_interrupt_node`、`router_list_workflows`、`router_manage_worktree`、`router_message_user`、`router_reconcile_node`、`router_request_approval`、`router_resume_node`、`router_save_as_workflow`、`router_schedule_check`、`router_send_to_node`、`router_set_node_session`、`router_stay_silent`、`router_stop_runflow`、`router_unarchive_task`、`router_update_node`、`router_update_task`。

## 验收证据与边界

**本基线已执行的隔离用例**（本地 main `88de86ca`，`server/internal/kanban`，`-count=1 -p=1`，14 项顶层用例全部通过）：

| 用例 | 钉住的行为 |
|---|---|
| `TestProjectOwnerPolicyStartsOriginalRun` | 常规启动直接执行；用例装 DB 触发器，常规动作一旦进审批队列（状态非 executing、无认领令牌或有到期时间）即中止。有无人工审批通道两种配置均通过 |
| `TestProjectOwnerPolicyCloseoutLifecycle` | 无审批通道时验收登记 → 完成 → 归档一轮跑通，重复调用返回原动作号 |
| `TestProjectOwnerMultiStartSameTurn` | 同一轮启动两张卡，得到两个不同 Run |
| `TestProjectOwnerClaimConcurrentReplay` | 八个并发认领只得一个，全部控制器署名 |
| `TestProjectOwnerClaimPreservesUserCard` | 已有待批和已拒的用户卡不被转换，ID 与状态不变 |
| `TestOwnerPolicyDoesNotConvertLegacyApprovals` | 限时委托不升级为常规；未知节点类型不算常规；R02 类动作不在常规集合 |
| `TestProjectOwnerNonroutineWithoutApprovalChannel` | 嵌套非常规步骤无通道时拒绝执行，`pending_asks` 零行 |
| `TestProjectOwnerReplyReviewNeedsUser` | `direct_reply` 复核生成原审批卡，`decided_by` 为空且无认领令牌 |
| `TestProjectActionGrantCurrent` | 无期限绑定长期有效；到期时间过期即失效 |
| `TestProjectOwnerLegacyRevisionPreservesOldApprovals` | 过期旧批准不被复活；撤权和其他主体均被拒 |
| `TestProjectOwnerRejectsUndatedLegacyPilot` | 无期限的旧试点登记不获得负责人身份，注入的身份被拒 |

复核范围、复用与中断对账另有 `TestProjectReviewScopeAndReuse`、`TestProjectReviewReads`、`TestProjectCompletionItems`、`TestProjectInterruptedCompletionReconciliation` 和 `TestProjectDirectCloseoutWithoutRun`；本轮只读取用例存在性，未重跑。

**仍未验证的部分。** 真实设备断线重连、真实隔夜运行、真实浏览器与模型请求、`#296` 原卡收尾、跨节点实际搬迁和线上部署版本，都不由上表证明，按接管计划单列。计划里记录的此前联测数字属于历史联测，本轮未复现。
