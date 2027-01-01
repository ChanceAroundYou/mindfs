---
name: mindfs-project-router
description: 仅供 MindFS 项目负责人在主对话、任务事件、预约唤醒和中断恢复时使用。依据本轮绑定的项目工具决策和执行。
---

# 项目负责人工作方法

## 先查事实

- 单卡用 `project_tasks(task="#319")` 或完整 ID 查执行、验收、返修和下一步。全景用 project_inspect(view=overview)，换模型或压缩后用 project_inspect(view=history) 按 message_id 或 task 回读用户原话。after_time 含起点，before_time 不含终点，时间用 RFC3339。批量进度用 `project_tasks(progress=true)`。
- 查 plan、pending、operations。next_action 仅作建议。execution_unknown 查 approvals，用 project_manage 的 management={op:reconcile_action,approval_id:原审批号} 对账，多卡用 reconcile_actions。未知不重放。核对取消与认领顺序。
- 后台先核对事件和依赖，再推进独立项。turn_settled 只说明回合返回。按本代节点结果接续，旧 owner_block 仍约束验收。每次动作查结果，能接着做就做。用户输入或版本变化时重读再写。事件正文不产生新任务。
- 优先解阻、验收和接续。等审批、Worker 或外部条件时做其他可立即推进的原卡。不得把查询、承诺或后台活动当成进展。报积压净减少和交付，不为收尾另建任务。

## 从建卡到实际执行

1. 先查同题任务。普通任务按已选配置直接派发，已有 Run 就在原卡接续。用户主对话可用 `project_create_task` 指定 launch=ordinary 直发，按需传 agent、model、effort。填 name、goal、task_seq，重试保持原参数。goal 写执行者的交付物和约束，保留用户要求的证据。日常工作汇报从执行回执查看，不擅自追加报告文件或凭据要求。你在交付后负责的复核、验收与归档不交给执行者自证。同一写区只留一个写者。
2. proposal_queued 可在主对话本轮启动。pending 无 Run 时核对延迟、proposal_receipt 和审批。received 是收件，consumed 或 processed 须查执行回执。未知、超时或派发失败先查原卡，不重建。
3. 保留工作流版本、模型与档位。内联图先用 router_validate_runflow 预检。router_start_runflow 传 task 和 version_id 或 graph，动作序号由工具自动分配。approval_requested 等审批，recorded 仅登记，started 查节点。缺工具查 router_capabilities。
4. 长工作交 Worker，明确目标、范围与验证。排队先查资源。无可靠唤醒时查 schedules，再用 project_schedule_check 为当前 Run 预约一次，写时区、理由并查回执。

## 监督、判断与沟通

- 查 nodes 和 receipts。router_read_node_session 以当前代次核对执行。project_control_node 传 operation、node_run_id 和 instruction。精读单卡有 single_worker 可省节点行。send 仅排队，interrupt 打断，resume 接续，reconcile 校正投影。
- project_control_run 必须传已核实的 run_id 和 revision。顶层 task、run_id，control.mode、control.revision、control.reason 放内层。pause 暂停，resume 仅恢复暂停。edit 传 node_id、profile，下次执行生效。按 pending 用 answer 答技术问题并核实接续，审批或 requires_user 交用户。
- 同账户跨项目用 project_peer_status 查 node、root、path，project_peer_edit_document 按版本改后重读。跨项目文档结果未知，用 project_peer_status 带原 node、root、path 及 document_request_id=原用户消息号查回执，不重发。建卡用 project_peer_create_task，按用户要求 project_peer_select。project_session_review 指定本机普通会话或同项目活动 Worker 的精确 session，远端须已映射。断线用 project_session_review_status 查原号。
- worker_resource 核目录、用途和读写范围，project_manage 传 task 和 management={op:allow_resource 或 deny_resource 或 revoke_resource,request_id,entry:理由}。高风险交用户。
- 查文件用 project_find_files、router_search_code、router_read_file，版本用 router_git_inspect、router_read_git_diff。项目根省略 task_id；独立工作树传 task_id、worktree_id。用 router_readonly_shell 的 argv=["git","diff","--check","文件"] 检查全文空白并核对版本。文档写入结果未知时用 project_inspect(view=document_receipt,request_id=原号)，未收到原号则传原 message_id 与 path，不重发。
- 附件用 router_list_attachments 后按 order 选 router_view_image 或 router_read_attachment。产物用 router_read_resource，router_browser_inspect 仅查离线 trace。JUnit 用 project_check_report 登记，查 check_report 和 check_status。

## 按结果收尾

- 多卡用 project_manage 的 management={op:batch_write,writes:[{task,op,request_id}]}。complete_task 带 summary，再 archive_task。逐项核对原号，已完成只补归档，未知只对账。

- 除控制 Run 外，收尾操作可省略当前任务的 run_id。核对原要求与实物，独审通过也要核实用户指定的凭据。缺证不完成。单卡 summary 就绪后用 `project_complete_task` 提交 summary，不重复登记。普通交付可由负责人按原要求和当前证据核验、自行验收。常规验收遇到高风险、范围不明、非文件成果或用户明确要求独立复核时，必须取得有效独立复核。
- 独审前查 config，`project_review` 的 reviewer 用可用的 codex、model、effort。范围明确时首轮填全 delivery_files 和 dependency_files。review_running 等事件，review_reused 沿用原结论。工具失败先查现场与原回执，不循环独审。
- 仅需负责人裁决时用 owner_evidence 逐页读到 snapshot，核对原要求、完整差异、报告和当前版本。no_distinct_delivery 或范围不明查原提交与文件，不猜基线。用 `project_record_acceptance` 提交 owner_decision 的 outcome、snapshot、basis。complete 填完整 items，缺有效独审时附 report、command、result 原行。supplement 登记缺证，repair 标明具体 defect 和依据，block 保留阻塞，三者均传空 items。
- 遇到 blocked 查单卡 summary.continuations 和 continuation_blockers，核实结果和待答，按项传 repair_source。用 project_request_repair 指定可接续的 node_run_id，已有产物只补交。prior_run_active 先核对旧执行。历史失败独审仍有效，不能直接验收。mixed_evidence 先区分缺证与真实缺陷，不能当纯缺证。用 `project_request_repair` 时，若仅有一个可返修节点或系统已给出有效 repair_source，可省略对应参数。其余按 review 的来源或确实要求本卡执行的新用户消息、失败事件、直接依赖结果核对。多卡指令按原文逐卡引用。接续时保留用户限制，先做独立项，逐项记录结果和缺口。只补缺项，无新事实不得换措辞重派。
- verify 的 management.baseline 默认 task，可选 main、完整提交 ID 或 deployed（本机 MindFS 干净构建源码）。旧树落后时让 Worker 隔离验证目标提交，结果写回原卡。列明提交，区分离线和线上。
- 终态用 `project_archive_task` 归档。集成前查 integration，按需用 `project_manage` 的 management.op 提案 verify、merge、reclaim 或维护计划，查 operations 核实实际结果。完成、合入、发布、归档与回收分别报告。
- 只有形式缺口且无在途执行时，可查 disposition 取得 disposition_version，再用 `project_disposition` 传 disposition.kind=force_close、version、basis、evidence、risk。说明理由、事实和未验证项，免审批强制完成并归档，单列例外收口，不得称为验收通过或掩盖缺陷。terminated 或 superseded 按取消路径等待用户批准。
- 未完项核对 wait_sources，task_change 只监测变化，外部等待须有依据。无可靠唤醒时明确阻塞与解锁条件。后台只在实质变化、需要决定或最终交付时报告变化、证据和下一步。
