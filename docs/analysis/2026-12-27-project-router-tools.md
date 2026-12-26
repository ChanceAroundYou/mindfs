# 项目负责人实际工具与验收矩阵

2026-12-27。本表记录项目主对话、旧 Task Router 和适配器三层。按运行时输入核对时先调用 `router_capabilities({})`。返回清单来自本轮注入审批工具之后的最终绑定，当前工具的受理条件仍由服务在调用时重查。模型端没有成功建会话时无法从会话内自查，需要查看适配器错误。

## 入口与证据

主账户工作台的有效读取委托常驻 14 项读操作，Codex 另有 1 项视觉工具。空闲、可承接任务的用户消息再加建卡。有效接管后用原卡的五个动作替换建卡，符合条件时另有节点会话。其他普通会话与旧的只读接入不从这里获得控制权。

下表中「任务」指旧 Task Router 的静态注册表，实际回合还受 turn gates 限制。项目的事件回合按主对话契约处理。双端实调指真实客户端连接隔离的模拟模型服务调用指定工具并取得业务返回，双端入参指在该客户端模型请求中见到工具定义。Go 代表服务级验证，不推断已经完成线上模型调用。

| 项目工具 | 任务 | 主对话何时可用 | Codex / Claude 证据 | 调用与限制 |
|---|---|---|---|---|
| `router_capabilities` | 无 | 读取授权 | 双端入参，Go 实调 | 注册、实际绑定、不可用原因、提案通道、当轮请求与下轮配置。指定 name 查 Schema。无法确认供应商最终路由 |
| `project_tasks` | 无 | 读取授权 | 双端实调 | 精确 ID 或编号，含归档。列表按 offset 翻页。旧字段仅兼容解码 |
| `project_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 本根只读视图，审批额外核对主账户。按事件及执行行取证 |
| `router_list_attachments` | 无 | 读取授权 | 双端入参，Go 实调 | 按当前项目主对话的已消费或已答复消息查引用，排除已停止消息 |
| `router_read_attachment` | 无 | 读取授权 | 双端入参，Go 实调 | UTF-8、DOCX 正文及带文本层的 PDF，按字符分页 |
| `router_view_image` | 无 | Codex 读取授权 | 实际 Codex 客户端向模拟服务返回 input_image | 用户图片、工作树截图和 Playwright 录屏帧。Claude SDK 当前不支持图片工具结果 |
| `router_read_resource` | 同名不同操作 | 读取授权 | 双端入参，Go 实调 | 项目侧按相对路径读报告，旧 Task Router 的 scope、task 和 worktree 操作不会转接 |
| `router_browser_inspect` | 无 | 读取授权 | 双端入参，真实 Playwright 录制包离线验证 | 只读录制的 DOM 片段、控制台警告和错误、页面异常及帧号 |
| `project_find_files` | 无 | 读取授权 | 双端入参，Go 实调 | 目录和文件名查询 |
| `router_search_code` | 无 | 读取授权 | 双端入参，Go 实调 | 字面量和文件名 glob，返回行号、上下文、截断与后续 offset。单文件 1 MiB，每次最多 2 万项、64 MiB。scan_incomplete 时缩小目录 |
| `router_git_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 默认查分支、HEAD、脏文件与统计。history 或 commit 二选一，不接受任意选项 |
| `router_read_file` | 有 | 读取授权 | 双端实调 | 文件范围，拒绝敏感路径和链接 |
| `router_read_log`、`router_read_git_diff` | 有 | 读取授权 | 双端入参 | 既有日志尾部与单文件差异能力 |
| `router_validate_runflow` | 无 | 读取授权 | 双端入参，Go 实调 | 预检内联图的结构与节点参数，不申请审批或启动执行 |
| `project_create_task` | 无 | 原始工作台用户消息、空闲和审批账户 | Codex 实调，Claude 名称校验 | 建卡回执与 Worker 执行是不同证据，移交失败保留原卡 |
| `router_start_runflow` | 有 | 当前接管登记与审批通道 | Go 原卡审批集成 | 原审批通过后再核对 Run，拒绝跨任务和旧回合 |
| `router_read_node_session` | 有 | 有效接管、读取委托和会话读取端口 | Go 执行行校验 | 仅当前 Run 的执行行和已关联会话。查询文本、最近已完成工具类型与状态。无工具参数，不声称正在执行 |
| `project_record_acceptance`、`project_request_repair`、`project_complete_task`、`project_archive_task` | 无同名 | 有效接管与审批通道 | Go 原卡审批集成，双端名称校验 | 各自核验任务阶段、Run、执行代次和证据。可绑定不代表本阶段可以执行 |

## 复现与对账

- 用 `project_tasks({"task":"task_d83d19ce2859f201"})` 或 `project_tasks({"task":"#295"})`。两个选择值不会在同一 Schema 出现。Codex Responses 显式发送 `strict:false`，保留服务端严格解码。真实客户端测试以独立数据库复刻同一编号，生产任务另用 CLI 只读回查。
- 用 `project_inspect({"view":"preflight"})` 查试点的归属、代次、冻结、未决认领、主对话绑定、试点资格和阻塞原因。可指定 task。读取授权和试点的截止时间分别显示，只有设置了期限才返回相应字段。预检不授权。
- 用 `router_list_attachments({})` 查询附件，按 `next_before` 传给 `before` 翻页。当前消息第一张图片可用 `router_view_image({"order":1})`，历史附件另带 `message_id`。工具从工作台用户原文中识别独立成行的上传引用，每条最多 32 个，兼容本根旧的绝对上传路径。消息保留引用，读取时使用当时磁盘上的文件，不保证文件未被替换。
- 上传正文用 `router_read_attachment({"order":1})`。报告用 `router_read_resource({"path":"reports/check.docx"})`，可以加 task_id 和 worktree_id。原文件上限 12 MiB。文本最多 2 MiB，按 4000 字符分页。PDF 依赖节点的 pdftotext，不做 OCR。图片限 PNG、JPEG、GIF 首帧，最多 1600 万像素，重编码为 JPEG，单图上限 3 MiB。图片像素无法自动脱敏。
- 查看测试记录可用 `router_browser_inspect({"path":"reports/trace.zip"})`。也可传 order 和可选 message_id 检查上传包。用 `router_view_image({"path":"reports/trace.zip","frame":1})` 查看截图。DOM 增量引用用 […] 标出，结果不包含网络记录和表单值，不连接浏览器或访问站点。

- 用 `project_inspect({"task":"#295","view":"events"})` 查任务历史。用 `routing` 查调度事件，`wake` 查当前项目实例主收件箱的 received、consumed、processed 时间，不读取普通聊天订阅。旧任务没有此种回执时不可据此判定未送达。查询不执行重投或自动接续。
- `pending` 是待处理审批和问题。另用 `approvals` 查原审批状态、决定和执行回执，`runs` 看版本与引擎绑定，`nodes` 看执行行和最近输出，`receipts` 查节点事件，`acceptance` 查验收证据，`worktrees` 查工作树。缺表或查询异常报不可用，空结果只代表对应视图无记录。分页是当前快照，跨页期间发生更新时按稳定 ID 去重。
- 用 `router_search_code({"query":"project_tasks","path":"server","glob":"*.go","limit":10,"context_lines":2})` 查注册与调用。文件、搜索、日志和 Git 读操作都可带 task_id 选择项目内的任务工作树，另可传已登记的 worktree_id。核验本根任务、目录实际位置、注册与分支，无法证明时拒绝。项目外工作树暂不开放。
- `registered` 包括旧注册表。单项原因包括 task_router_only、pilot_required、pilot_ineligible、approval_channel_missing、pilot_occupied、workspace_user_turn_required、transcript_port_missing、not_bound_this_turn、not_registered。未通过入口授权时不会向模型下发自查工具。

## 旧入口其余工具与缺口

逐项对照 [旧入口 35 项清单](../../server/internal/kanban/testdata/router_surface.json)。以下工具在旧 Task Router 已注册，在项目入口未直接绑定，两种适配器均不应当据此推断可调用。

`router_answer_ask`、`router_archive_task`、`router_ask_user`、`router_cancel_node`、`router_complete_task`、`router_edit_runflow`、`router_edit_workflow`、`router_finish_worktree`、`router_inspect_node`、`router_inspect_runflow`、`router_inspect_task`、`router_inspect_workflow`、`router_inspect_worktree`、`router_interrupt_node`、`router_list_workflows`、`router_manage_worktree`、`router_message_user`、`router_reconcile_node`、`router_request_approval`、`router_resume_node`、`router_save_as_workflow`、`router_schedule_check`、`router_send_to_node`、`router_set_node_session`、`router_stay_silent`、`router_stop_runflow`、`router_unarchive_task`、`router_update_node`、`router_update_task`。

P0 后续优先验证实际事件驱动接续，补充原动作未知结果对账、经授权的节点纠偏、问题答复和受控暂停恢复。P1 再做预定义检查执行器、跨任务依赖冲突与使用量。暂不开放任意命令、原始 SQL、跨根会话读取、自行批准或生产发布。
