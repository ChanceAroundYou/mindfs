---
name: mindfs-core
description: 核实 MindFS 受管会话身份、工具入口、任务状态及审批边界时使用。
---

# mindfs-core

MindFS 把你所在的每个 AI 会话（Claude Code / Codex / ACP）当成**受管 harness**：
节点身份、项目根、会话与任务都由本机 `mindfs` 守护进程统一登记。你的工作边界
就是守护进程登记给你的那个身份，不要越过它。

## 先确认我是谁

- `mindfs whoami`：打印本会话权威身份（节点、角色、root_id、session_key、task_id）。
- `mindfs status`：本机守护进程健康与版本。
- `mindfs nodes`：已连接节点在线态与角色（controller / worker / edge）。

Claude、Codex、ACP 或 DSH 的受管会话收到直接使用 CLI 的运行时说明后，直接执行 `mindfs`，服务端自动识别当前会话。忽略历史消息中的令牌，不传 `--caller-token`、`--addr` 或 `--operator-stdin`。通道不可用时如实报告，保留当前环境。
兼容路径仅按当前会话最新的 MINDFS_RUNTIME 操作。遇到 `caller_token_expired` 时，恢复、压缩或切换模型后的普通消息可补发身份。禁止复用旧令牌或将令牌写入脚本、报告。

经核验的本机通道可在写操作首次执行时传 `--request-id <稳定请求号>`。响应中断时保留请求号，先核对任务和 Run。收到 `request_already_recorded`、`request_id_conflict` 或 `request_outcome_unknown` 时不要换号重发。启用限定文件的 Worker 只使用宿主提供的 `worker_read` 与 `worker_write`，不调用 CLI。

## 按当前角色选指引

- 普通会话派发和查验任务，读 `mindfs skill show mindfs-controller`。普通 `task create` 默认直达单个 Worker，可用 --defer 延迟。工作流用 --workflow-version-id 指定，正文中的 JSON 不会启动工作流。只有显式 `project create-task` 才请求负责人规划建卡。Task Router 已退役。
- `mindfs project status --root <根编号> --json` 查看项目选型、占用和登记任务。用户明确要求时，`mindfs project select --root <根编号> --agent codex --model <模型编号>` 只修改负责人选型。受管主控按目标权限加 --node 和 --root 查跨节点项目和任务。
- Worker 读 `mindfs skill show mindfs-worker`。项目负责人由运行时自动加载 mindfs-project-router。普通会话没有负责人专用工具。
- 任务创建后保留完整返回值。dispatch_error、project_handoff_pending 要查原卡，approval_requested 等原审批。dispatch 中的 proposal_receipt 和旧事件不能证明 Run 已启动。用 task get 和 task runs 核对原卡、Run 与节点，勿重复建卡。

## 派发后怎样等任务

同节点、同项目的受管普通会话通过 CLI 建任务时，查看 `task create` 或原会话 `task get <完整 ID> --json` 的顶层 `wake_subscription`。返回 `waiting` 表示已持久登记，`pending` 表示有待投事件，`claimed` 表示正在投递或核对回执。核对任务和实际启动情况后可结束回合，服务会合并变化、待会话空闲再唤醒。缺字段或 `retrying` 时不得承诺自动接续，先核对服务版本和原请求。不要启动脱离受管会话的后台 CLI。

收到 `[MINDFS_TASK_EVENT]` 后按任务和当前 Run 对账。任务完成后验收，疑似停滞先看执行证据，提问和审批交有权者。通知不增加权限。暂停、取消、归档后不依赖原订阅。远程派发、旧任务和外部计算须另行确认监管方式。

## Worker 如何找到负责人和通信入口

使用项目提供的联络入口。owner_unknown 时也可用 task message 汇报，不猜会话编号。向同项目任一任务汇报后可继续工作，升级成功后结束本轮。不同任务间由负责人协调。

## 命令行

通过 `mindfs` CLI 操作，禁止直连内部 HTTP。机器读取用 --json。跨节点操作核对 --node 和 --root。CLI 的 `--wait`、`--timeout` 只属于 `mindfs session send`。

## 退出码速查

| 码 | 含义 | 你该做什么 |
|---|---|---|
| 0 | 命令已返回 | 核对业务状态和回执 |
| 1 | 运行时 / 网络 / 远端节点错误 | 读 stderr，必要时 `mindfs status` 排查 |
| 2 | 参数或用法错误 | 修命令，不要重试同一形式 |
| 11 | 已升级交项目负责人裁决（显式 `task escalate`） | fire-and-yield：汇报 event_id 后停止，不轮询 |
| 12 | 已创建待用户确认卡（高风险动作等） | 汇报 approval_id；等待用户在 UI 裁决，不要轮询或绕过 |
| 13 | 用户拒绝 / 无人值守 fail-closed / CAS 过期 / 超时 | 停止，向用户或 Router 说明 |

## 治理速查

- 日常操作受当前身份、节点、项目与任务范围约束。高风险动作仍需审批，跨卡进度事件无需执行权限，Worker 不因此取得其他卡的控制权，工作流 Worker 不能完成整张任务。
- 任务状态为 pending / running / success / cancelled。暂停执行可回到 pending。`cancel` 收为 cancelled，不能当暂停。负责人通过 project_disposition 申请终止或标记被替代，需用户批准。空闲任务允许负责人记录风险后 force_close 完成并归档，不能报告为验收通过。
- **任务归档**：受管 Agent 在权限内用 `mindfs task archive <task_id>` / `mindfs task unarchive <task_id>`（支持 `--root` / `--node`）或 MCP `task_archive` / `task_unarchive`，无需审批。普通 CLI 跨节点需操作员身份 `--operator-stdin <主账户名>`。
  Project Router 用 project_archive_task 归档。只有终态 `success` / `cancelled` 可归档，非终态回 409。归档同时标记相关会话；取消归档不恢复执行、不改终态、不解除相关会话归档。
- **任务列表可见性**：`mindfs task list`、MCP `task_list` 与 Web 任务列表接口默认返回含已归档的全集；
  `--archived only`（MCP/HTTP 为 `archived=only`）只列已归档，`exclude` 排除已归档；
  工作台 overview 始终隐藏已归档。
- **提问与审批** 都可能显示为 PendingAsk。负责人可回答已授权范围内有事实依据的技术问题。审批和 requires_user 问题由用户决定，任何会话不得代批。

## 能力面在哪

用 `mindfs <cmd> --help` 核对命令。以下是公共 MCP 的入口，仅在宿主实际绑定时使用。项目负责人使用本回合绑定的独立工具。

- 任务 / 工作流：`task_create` / `task_list` / `task_get` / `task_message` / `task_cancel`、`workflow_list` / `workflow_get` / `workflow_available`
  （`task_message` 默认异步发送后继续工作；`wait`/`timeout` 返回 `wait_unavailable`，无送达回执）
- 会话：`session_list` / `session_get` / `session_send`（默认 async；`wait`/`timeout` 对齐 CLI `--wait`/`--timeout`，仅普通 chat 会话可用，任务/负责人通道返回 `wait_unavailable`）
- 当前普通受管会话的一次性定时唤醒：`mindfs session wake --after 10m '提示'` 预约，`mindfs session wake status` 查询，`mindfs session wake cancel [id]` 取消；只有用户明确授权才预约，一次性执行。
- 定时任务：`schedule_list` / `schedule_run`
- 拓扑与根：`node_list` / `root_list`；本地主控可用 `mindfs node set-url <名称> --url <地址>` 修改已有节点的直连地址，保留 relay 等字段；可用 `mindfs node register <名称> --role worker --relay-url <地址>` 登记节点，`mindfs node issue-token <名称> --out <新文件>` 签发 relay 凭据，`mindfs node online <名称>` 查询隧道。旧版主控可用 `mindfs node bootstrap <名称> --out <新文件>` 利用本机控制面凭据签发首次接入令牌，节点随 relay 首次连入自动登记。凭据默认有效 30 天，重新签发会立即使旧凭据失效。
- 直跑 agent：`dispatch`
- 命令行同构：`mindfs task|session|schedule|node|root|workflow ... --help`
