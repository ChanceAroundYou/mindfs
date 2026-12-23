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

身份由服务端令牌注册表解析，**客户端自报的 role 一律不算数**。令牌过期（`caller_token_expired`）
时使用当前会话最新的 MINDFS_RUNTIME，恢复会话后的首轮会补发身份。不要沿用旧令牌或手搓 HTTP。

## 唯一支持面：CLI

- 所有 MindFS 管理都走 `mindfs` CLI；**不要**直连内部 HTTP 端点，也不要 curl `/api/*`。
- 跨节点操作加 `--node <name>`；默认打本机。
- 机器消费用 `--json`；人类阅读用默认表格。
- 通用标志：`--node`、`--root`、`--user`、`--json`、`--caller-token`、`--reason`；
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
  带 `MINDFS_CALLER_TOKEN` 的 agent 会话也不能代答。
- **schedule / 受管 Agent 身份**：按调用者身份策略执行，L3 高危动作 fail-closed（退出码 13）。CLI 是否连接交互式终端不参与权限判定。本机 CLI 免登录只适用于经本机网关验证且未携带受管令牌的本节点请求，不得丢弃受管身份。

## 能力面在哪

会话内能力面 = **`mindfs mcp` 工具** + **`mindfs <cmd> --help`**，不再有分域 Skill：

- 任务 / 工作流：`task_create` / `task_list` / `task_get` / `task_message` / `task_cancel`、`workflow_list` / `workflow_get` / `workflow_available`
- 会话：`session_list` / `session_get` / `session_send`
- 定时任务：`schedule_list` / `schedule_run`
- 拓扑与根：`node_list` / `root_list`
- 直跑 agent：`dispatch`
- 命令行同构：`mindfs task|session|schedule|node|root|workflow ... --help`

跨会话 / 跨节点互聊、看板任务、工作流编排、拓扑与定时的用法都收敛到上面这些工具与 CLI；
`mindfs skill show mindfs-core` 与 `mindfs --help` 是唯一入口。
