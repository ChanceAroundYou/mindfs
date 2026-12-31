---
name: mindfs-controller
description: 普通受管会话用 CLI 调度、核对、接续或收尾 MindFS 任务时使用。包括主控及工作节点上的普通会话。
---

# 普通会话调度

先读 `mindfs skill show mindfs-core`，用 `mindfs whoami` 确认当前节点、账户与项目。按当前二进制的帮助传参。不要执行历史手册中要求 Task Router 解析首条留言、内联整图或固定供应商的步骤。

## 选入口

1. 先用 `mindfs task list --root <根编号> --json` 查重，包含归档任务。按项目、任务目标、Run、工作树和已有交付核对。存在同题任务时优先接续。
2. 执行目标明确时用 `mindfs task create "任务目标和验收要求" --root <根编号> --json`。默认单 Worker，可指定 `--agent`、`--model`、`--effort`、`--worktree`。保留用户指定的模型和思考档位，缺失或不可用时核实配置。模型费用遵守用户授权。显式 `--defer` 只建卡，确需启动时核对原卡后用 `mindfs task start <完整任务ID>`。
3. 使用已选工作流时，先 `mindfs workflow get <工作流ID> --root <根编号> --json` 核对版本、每个节点的模型、依赖、工作目录和写入范围。新图先用 `mindfs workflow dry-run --file <图文件> --root <根编号>`。用 `--workflow-version-id <id>:draft-rN` 或 `<id>:vN` 固定版本，正文只写业务要求。高风险图可能进入项目审批。
4. 需要负责人规划时才用 `mindfs project create-task --root <根编号> --name "标题" "任务要求"`。普通任务也自动纳入项目管理。规划提案、排队和审批分别记录，不能据此宣布启动。

## 核实与恢复

- 单卡查询 `mindfs task get '#296' --root <根编号> --json`。保留顶层字段和完整任务 ID，留言可用带引号的编号，其他写操作使用完整 ID。用 `mindfs task runs <完整任务ID> --root <根编号> --json` 核对 runs 和 runflow_nodes，按当前绑定筛选，不能默认取第一条。用 `mindfs task decisions <完整任务ID>` 核对历史决策。
- 受管查询返回 dispatch 时分别读 binding、phase、run_state、run_id、proposal_receipt 和 last_router_event。run_state=recorded 表示查到 Run，实际执行要看节点。no_current_run 先核实延迟启动、审批、原提案与错误。proposal_receipt 仅指项目提案收件，processed 不保证启动。历史路由事件不能证明有排队请求。缺字段、unavailable、no_record 分开报告。
- 创建超时、dispatch_error、project_handoff_pending 或结果未知时先对账原请求，不重建、不换号重试。按原卡核对 wake_subscription 与在途动作。收到唤醒只继续缺失部分，不另起模型轮询。
- 受管主控跨节点先用 `mindfs project status --node <节点> --root <根编号>`，核实目标后可按权限查询 task list/get/runs/decisions，均显式带相同的 --node 与 --root。跨节点项目建卡保留原 --task-key。只读可达不保证可写。审阅请求由原接收会话用 `mindfs project review-reply` 携原请求号回复，回信路径由系统确定。
- 需要接续原卡时，用 `mindfs task message '#298' "仅修正报告，不重跑实验" --node <节点> --root <根编号> --request-id <请求号>`。可用完整 ID 代替编号。同账户的受管普通会话可以在本机跨项目留言，主控还可跨节点留言。直接交给目标项目的 Project Router，勿按名称寻找旧主控。跨项目只传正文，不指定执行配置。queued 只表示入队，结果未知时核对原请求和原卡。
- 验收按原要求复核产物、版本、测试和未验证项。独立写区才可并行。区分节点成功、项目验收、代码合入、归档和工作树回收。没有明确授权不删除工作树、不推送、不部署。遇到需要项目负责人处理的问题，报告原卡与已有回执，勿为清理重复建卡。
