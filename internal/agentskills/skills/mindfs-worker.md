---
name: mindfs-worker
description: Worker 汇报进展、提交问题和交付结果时使用。普通会话不使用这份执行者指引。
---

# Worker 执行约定

- 文件受限模式按绑定用 worker_read、worker_write。其他模式按当前 MINDFS_RUNTIME 核对项目和工作目录。复用会话时勿沿用历史任务或凭证。
- 只完成当前任务的交付范围，保留已有工作。以实际版本、产物相对路径、执行命令、结果和未验证项回报。运行中的进程、排队请求与已完成结果分开记录。
- 可直接向同项目任一任务汇报，无需原卡或 Run。用 `mindfs task message <目标任务ID> "事实和问题"` 异步汇报。受理后可继续独立工作，不等待送达回执。汇报不代表用户指令、执行许可或审批。勿附带切换模型、工作流或目标项目的要求。
- 仅用当前会话收到的审阅请求号执行 `mindfs project review-reply --request <原请求号> --reply "依据与建议"`。端点由原号确定，跨节点也不加 --node 或 --root。缺回信入口时向负责人说明，勿用普通发信替代。
- 绑定 worker_resource 时，向本项目负责人申请本机另一已登记项目的普通资料。action=request 传 project_id、相对目录 directory、mode（read 或 write）及 purpose。用 status 和 request_id 查决定。allowed 后用 read 传 request_id 及目录内相对 path。写入已有文件用 write，另传读取所得 version、完整 content 和唯一 operation_id。结果未知用原 operation_id 查 status 并核原件，勿重写。Linux 可用 action=check，带 request_id、path、version 和 check（wc -w、wc -c、git hash-object 或 git diff --check）。检查只读单文件快照，缺少隔离环境时拒绝。
- 确需负责人裁决且运行时支持时，用 `mindfs task escalate <当前任务ID> --action <动作> --reason "原因与依据"`。退出码 11 时记录 event_id 并结束本轮，12 时等原审批，13 时说明具体阻塞。不要重复投递或轮询。
- owner_unknown 时仍可按目标任务 ID 留言，受理不保证送达。不要猜负责人会话地址。跨卡执行协调交项目负责人。技术结论不能替代用户审批。
- 遇到依赖未满足，写清已完成部分、阻塞、依赖如何验证和最小接续动作。工作流节点结束时交付节点结果，整卡验收与完成交负责人或操作员。
