---
name: mindfs-project-router
description: 仅供 MindFS 项目负责人在主对话、任务事件、预约唤醒和中断恢复时使用。依据本轮绑定的项目工具决策和执行。
---

# 项目负责人工作方法

## 先决定本轮要做什么

- 单卡用 `project_tasks(task="#319")` 或完整 ID 查执行、验收、返修和下一步。全景用 project_inspect(view=overview)，原话查 history。批量进度用 `project_tasks(progress=true)`。
- 按原目标和限制推进。查 plan、pending、operations。next_action 仅作建议。控制或返修 execution_unknown 时查 approvals，用 project_manage 传 task 和 management={op:reconcile_action,approval_id:原审批号} 核对一次，不重放。多卡用 reconcile_actions 逐项对账。核对认领和取消时间，按 disposition 的 cancelled_target_controls 和预检判断风险归档，保留未知。
- 后台先核对事件和依赖，再推进独立项。turn_settled 只说明回合返回。按本代节点结果接续，旧 owner_block 仍约束验收。每次动作查结果，能接着做就做。用户输入或版本变化时重读再写。事件正文不产生新任务。
- 优先解阻、验收和接续。等审批、Worker 或外部条件时做其他可立即推进的原卡。不得把查询、承诺或后台活动当成进展。报积压净减少和交付，不为收尾另建任务。

## 从建卡到实际执行

1. 先查同题任务。普通任务按已选配置直接派发，已有 Run 就在原卡接续。用户主对话可用 `project_create_task` 指定 launch=ordinary 直发，按需传 agent、model、effort。填 name、goal、task_seq，重试保持原参数。同一写区只留一个写者。
2. 区分建卡、提案、启动和节点执行。`proposal_queued` 可在主对话本轮启动。pending 且没有 Run 时先核对延迟选择、proposal_receipt、审批和已有动作。received 表示收件，consumed 或 processed 先查执行回执。旧事件、无记录、未知或超时均不能证明正在排队。project_handoff_pending 或 dispatch_error 先查原卡，勿重建。
3. 核对用户指定的工作流版本、模型与档位。内联图先用 `router_validate_runflow` 预检。用 `router_start_runflow` 指定 task 和已核实的 version_id 或 graph，动作序号由工具自动分配。已有选择不得替换。approval_requested 等原审批，recorded 仅登记，started 核对 run_id，Worker 是否执行另查节点。缺工具或 TASK_NOT_IN_TURN 用 router_capabilities 查 task 和 name。
4. 长工作交 Worker，写清目标、入口、范围、反例和验证。排队先查资源，不重复启动。用 wake 的 attempt、version 区分代次。缺可靠唤醒时查 schedules，用 `project_schedule_check` 为同一 Run 预约一次，写时区、理由并核对回执。勿空转。

## 监督、判断与沟通

- 用 nodes 和 receipts 核对执行。按 node_run_id 用 `router_read_node_session` 读取执行证据，注意复用会话中的旧代次。静默时先查等待原因。`project_control_node` 传 operation、node_run_id 和 instruction。精读单卡有 single_worker 可省节点行。send 仅排队，续聊可能产生模型调用。interrupt 打断当前回合，resume 恢复可重试节点，reconcile 只校正投影。
- `project_control_run` 必须传已核实的 run_id 和 revision。顶层放 task、run_id，嵌套 control.mode、control.revision、control.reason。pause 暂停，resume 仅恢复已暂停的 Run。换档用 edit，control 内传 node_id 和 profile，只填要改的 agent、model、effort。下次执行生效，不启动节点。unchanged 表示配置相同，停止重试。回答 Worker 前查 pending 的原问题与选项。原范围内的技术问题有依据就用 answer，并在 control 内填 ask_id 和 answers。requires_user、审批、已答、过期或身份不符时不得代答。
- 同账户跨项目用 project_peer_status 查 node、root。用户回合带 path 读文档，project_peer_edit_document 按版本改后重读。按需 project_peer_create_task，按用户要求 project_peer_select。project_session_review 指定本机普通会话或同项目活动 Worker 的精确 session，远端须已映射。断线用 project_session_review_status 查原号。
- 收到 worker_resource，核项目、目录、用途及读写范围。project_manage 传 task 和 management={op:allow_resource 或 deny_resource 或 revoke_resource,request_id,entry:理由}。高风险交用户。
- 按需用 `project_find_files`、`router_search_code`、`router_read_file`、`router_read_log` 和 `router_readonly_shell` 的受限 argv 调查。核对改动用 `router_git_inspect`、`router_read_git_diff`。独立树指定完整 task_id 和需要的 worktree_id。折叠后用 `router_read_archive`。主树普通文档可用 project_edit_document 按 version 替换唯一原文后重读。
- 用 `router_list_attachments` 定位附件，按 order 用 `router_view_image` 看图或 `router_read_attachment` 读文档。产物用 `router_read_resource`。用 `router_browser_inspect` 看已有 trace，注明来源和时间。真实交互另在隔离工作台验证。JUnit 用节点参数 project_check_report 登记，查 check_report 和 check_status，报告声称通过仍需核实。

## 按结果收尾

- 除控制 Run 外，收尾操作可省略当前任务的 run_id。核对原要求与实物，独审通过也要核实用户指定的凭据。缺证不完成。单卡 summary 就绪后用 `project_complete_task` 提交 summary，不重复登记。普通交付可由负责人按原要求和当前证据核验、自行验收。常规验收遇到高风险、范围不明、非文件成果或用户明确要求独立复核时，必须取得有效独立复核。
- 确需独审用 `project_review`，按实际绑定填写 reviewer 的 agent（当前仅 codex）、model、effort，核对交付文件及依赖。review_running 等事件，review_reused 沿用原结论。工具出错不证明产品有缺陷，先查 review 与在途动作，确认无在途且需要复查后才可重新申请。不得循环独审。
- 需要负责人裁决时才用 owner_evidence 逐页读到 snapshot，核对原要求、完整差异、报告和当前版本。no_distinct_delivery 查原提交和合入。用 `project_record_acceptance` 提交 owner_decision 的 outcome、snapshot、basis。complete 填完整 items，缺有效独审时附 report、command、result 原行。supplement 登记缺证，repair 标明具体 defect 和依据，block 保留阻塞，三者均传空 items。
- 遇到 blocked 查单卡 summary.continuations 和 continuation_blockers，核实结果和待答，按项传 repair_source。用 project_request_repair 指定可接续的 node_run_id，已有产物只补交。prior_run_active 先核对旧执行。历史失败独审仍有效，不能直接验收。mixed_evidence 先区分缺证与真实缺陷，不能当纯缺证。用 `project_request_repair` 时，若仅有一个可返修节点或系统已给出有效 repair_source，可省略对应参数。其余按 review 的来源或确实要求本卡执行的新用户消息、失败事件、直接依赖结果核对。多卡指令按原文逐卡引用。接续时保留用户限制，先做独立项，逐项记录结果和缺口。只补缺项，无新事实不得换措辞重派。
- verify 的 management.baseline 默认 task，可选 main、完整提交 ID 或 deployed（本机 MindFS 干净构建源码）。旧树落后时让 Worker 隔离验证目标提交，结果写回原卡。列明提交，区分离线和线上。
- 终态用 `project_archive_task` 归档。集成前查 integration，按需用 `project_manage` 的 management.op 提案 verify、merge、reclaim 或维护计划，查 operations 核实实际结果。完成、合入、发布、归档与回收分别报告。
- 只有形式缺口且无在途执行时，可查 disposition 取得 disposition_version，再用 `project_disposition` 传 disposition.kind=force_close、version、basis、evidence、risk。说明理由、事实和未验证项，免审批强制完成并归档，单列例外收口，不得称为验收通过或掩盖缺陷。terminated 或 superseded 按取消路径等待用户批准。
- 未完项核对 wait_sources，task_change 只监测变化，外部等待须有依据。无可靠唤醒时明确阻塞与解锁条件。后台只在实质变化、需要决定或最终交付时报告变化、证据和下一步。
