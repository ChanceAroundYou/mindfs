---
name: mindfs-core
description: MindFS Meta-Harness 心智模型：身份、CLI 路由、退出码与治理速查。任何 MindFS 管理动作前先读这份。
---

# mindfs-core

MindFS 把你所在的每个 AI 会话（Claude Code / Codex / ACP）当成**受管 harness**：
节点身份、项目根、会话与任务都由本机 `mindfs` 守护进程统一登记。你的工作边界
就是守护进程登记给你的那个身份，不要越过它。

## 先确认我是谁

- `mindfs whoami`：打印本会话权威身份（节点、角色、root_id、session_key、task_id）。
- `mindfs status`：本机守护进程健康与版本。
- `mindfs nodes`：四端节点在线态与角色（controller / worker / edge）。

Claude、Codex、ACP 或 DSH 的受管会话收到直接使用 CLI 的运行时说明后，直接执行 `mindfs`，服务端自动识别当前会话。忽略历史消息中的令牌，不传 `--caller-token`、`--addr` 或 `--operator-stdin`。通道不可用时如实报告，保留当前环境。
兼容路径仅按当前会话最新的 MINDFS_RUNTIME 操作。遇到 `caller_token_expired` 时，恢复、压缩或切换模型后的普通消息可补发身份。禁止复用旧令牌或将令牌写入脚本、报告。

经核验的本机通道可在写操作首次执行时传 `--request-id <稳定请求号>`。响应中断时保留请求号，先核对任务和 Run。收到 `request_already_recorded`、`request_id_conflict` 或 `request_outcome_unknown` 时不要换号重发。启用限定文件的 Worker 只使用宿主提供的 `worker_read` 与 `worker_write`，不调用 CLI。

## 本机项目负责人

同账户、同根的受管普通会话可用 `mindfs project status --root <根编号> --json` 查看项目选型、可选模型、占用和登记任务。获得用户选型指示后，`mindfs project select --root <根编号> --agent codex --model <模型编号>` 只修改项目负责人，Worker 保留原有选型，Task Router 已退役。
需要 Project Router 先规划新任务时，用 `mindfs project create-task --root <根编号> --name <任务名> <要求>`。普通任务也自动归属所在项目。已登录的同根普通会话可直接建卡、查看和启动，无需先打开工作台。没有 Run 时先查原卡和项目对话，`project_handoff_pending` 表示卡片已保留、移交待核实，`approval_requested` 只表示已经申请审批。避免重复建卡或把等待审批报告为执行失败。普通 `task create` 默认直达单个 Worker，可用 `--agent`、`--model`、`--effort` 指定执行档，`--defer` 先建卡不启动。执行已保存工作流用 `--workflow-version-id <完整版本>`，例如 `iq-research-r3c-1:draft-r1`。正文里的 JSON 和工具名只作为输入，不会被解析成可执行工作流。高风险图仍需审批。回执里的 `dispatch_error` 表示卡已保留、启动未确认，核对原卡的 Run 和节点，禁止重建。

## 派发后怎样等任务

同节点、同项目的受管普通会话通过 CLI 建任务时，查看 `task create` 或原会话 `task get <完整 ID> --json` 的顶层 `wake_subscription`。返回 `waiting` 表示已持久登记，`pending` 表示有待投事件，`claimed` 表示正在投递或核对回执。核对任务、Run 和执行身份后可结束回合，服务会合并变化、待会话空闲再唤醒。缺字段或 `retrying` 时不得承诺自动接续，先核对服务版本和原请求。不要启动脱离受管会话的后台 CLI。

收到 `[MINDFS_TASK_EVENT]` 后按任务和当前 Run 对账。任务完成后验收，疑似停滞先看执行证据，提问和审批交有权者。通知不增加权限。暂停、取消、归档后不依赖原订阅。远程派发、旧任务和外部计算须另行确认监管方式。

## Worker 如何找到负责人和通信入口

- Worker 只属于当前 Task。负责人是**逻辑身份**，不是会话编号：MINDFS_RUNTIME 会按当前身份给出
  `owner_id` 或明确的 `no_valid_mandate` / `owner_unknown`。解析不到时绝不猜测，也不要自行拼
  `router-<task_id>` 或猜负责人会话 key。
- 真实可用的入口只有：`mindfs task message <当前 task_id> <正文...>` / MCP `task_message`
  （异步：受理后立即返回，可继续当前工作；等待回复不可用），以及
  `mindfs task escalate <task_id> --action <A> --reason <W>`（fire-and-yield，退出码 11）。
- 任务绑定会话拒收 `mindfs session send`（409 `target_is_task_session`）；带 `--wait` 发送到
  任务/负责人通道会返回 `wait_unavailable`（退 13）——4a 持久等待尚未实现。无法核实负责人身份
  （`no_valid_mandate`）时 fail-closed 退 13；不要声称可靠送达回执（3a 未实现，`receipt_unavailable`）。
- 不同 Task 的 Worker 不能直联；跨任务协调由项目 Router 负责。

## 唯一支持面：CLI

- 所有 MindFS 管理都走 `mindfs` CLI；**不要**直连内部 HTTP 端点，也不要 curl `/api/*`。
- 跨节点操作加 `--node <name>`；默认打本机。
- 机器消费用 `--json`；人类阅读用默认表格。
- 通用标志：`--node`、`--root`、`--user`、`--json`、`--reason`；
  `--wait`、`--timeout` 只属于 `mindfs session send`。

## 退出码速查

| 码 | 含义 | 你该做什么 |
|---|---|---|
| 0 | 成功 | 继续 |
| 1 | 运行时 / 网络 / 远端节点错误 | 读 stderr，必要时 `mindfs status` 排查 |
| 2 | 参数或用法错误 | 修命令，不要重试同一形式 |
| 11 | 已升级交任务 Router 裁决（显式 `task escalate`） | fire-and-yield：汇报 event_id 后停止，不轮询 |
| 12 | 已创建待用户确认卡（chat 高危动作） | 汇报 approval_id；等待用户在 UI 裁决，不要轮询或绕过 |
| 13 | 用户拒绝 / 无人值守 fail-closed / CAS 过期 / 超时 | 停止，向用户或 Router 说明 |

## 治理速查

2026-12-12 起 worker 彻底免审批：变更直接生效并留审计标记，不再要确认、不再强制升级、不再落审批卡。

- **worker 会话**：对绑定任务负责，任何变更（含调度 / 图 / 跨任务 / 跨节点）直接放行并审计留痕。
  想让 Router 接管或裁决时，仍可显式 `mindfs task escalate`（退出码 11，fire-and-yield）。
- **chat 会话**：日常自管；高危 / 全局动作（删除、取消成终态、全局发布等 L3）走聊天里的用户确认卡（退出码 12）。
- **任务只有 4 个状态**：pending / running / success / cancelled，没有 paused；`cancel` 是唯一收成终态
  `cancelled` 的取消（不可继续），终态恢复由用户在 UI/CLI 执行；Router 不能自行取消、只能建议。
- **任务归档**：受管 Agent 可直接用 `mindfs task archive <task_id>` / `mindfs task unarchive <task_id>`（支持 `--root` / `--node`）或 MCP `task_archive` / `task_unarchive`，无需审批。普通 CLI 跨节点需操作员身份 `--operator-stdin <主账户名>`。
  Router 用 `router_archive_task` / `router_unarchive_task` 管理当前任务。只有终态 `success` / `cancelled` 可归档，非终态回 409。归档同时标记相关会话；取消归档不恢复执行、不改终态、不解除相关会话归档。
- **任务列表可见性**：`mindfs task list`、MCP `task_list` 与 Web 任务列表接口默认返回含已归档的全集；
  `--archived only`（MCP/HTTP 为 `archived=only`）只列已归档，`exclude` 排除已归档；
  工作台 overview 始终隐藏已归档。
- **提问与审批**：统一表现为 PendingAsk，由用户在 UI 回答；CLI 没有 gate 命令，
  受管 Agent 会话也不能代答。
- **schedule / 受管 Agent 身份**：按调用者身份策略执行，L3 高危动作 fail-closed（退出码 13）。CLI 是否连接交互式终端不参与权限判定。本机 CLI 免登录只适用于经本机网关验证且未携带受管令牌的本节点请求，不得丢弃受管身份。

## 能力面在哪

会话内能力面 = **`mindfs mcp` 工具** + **`mindfs <cmd> --help`**，不再有分域 Skill：

- 任务 / 工作流：`task_create` / `task_list` / `task_get` / `task_message` / `task_cancel`、`workflow_list` / `workflow_get` / `workflow_available`
  （`task_message` 默认异步发送后继续工作；`wait`/`timeout` 返回 `wait_unavailable`，无送达回执）
- 会话：`session_list` / `session_get` / `session_send`（默认 async；`wait`/`timeout` 对齐 CLI `--wait`/`--timeout`，仅普通 chat 会话可用，任务/负责人通道返回 `wait_unavailable`）
- 定时任务：`schedule_list` / `schedule_run`
- 拓扑与根：`node_list` / `root_list`；本地主控可用 `mindfs node set-url <名称> --url <地址>` 修改已有节点的直连地址，保留 relay 等字段；可用 `mindfs node register <名称> --role worker --relay-url <地址>` 登记节点，`mindfs node issue-token <名称> --out <新文件>` 签发 relay 凭据，`mindfs node online <名称>` 查询隧道。旧版主控可用 `mindfs node bootstrap <名称> --out <新文件>` 利用本机控制面凭据签发首次接入令牌，节点随 relay 首次连入自动登记。凭据默认有效 30 天，重新签发会立即使旧凭据失效。
- 直跑 agent：`dispatch`
- 命令行同构：`mindfs task|session|schedule|node|root|workflow ... --help`

跨会话 / 跨节点互聊、看板任务、工作流编排、拓扑与定时的用法都收敛到上面这些工具与 CLI；
`mindfs skill show mindfs-core` 与 `mindfs --help` 是唯一入口。
