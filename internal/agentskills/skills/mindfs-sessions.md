---
name: mindfs-sessions
description: 会话发现、创建与跨节点互聊：--wait 语义、任务会话穿透禁令、防死循环与维护诊断。
---

# mindfs-sessions

会话是 MindFS 里人与 agent 的对话单元。跨节点互聊让两个 harness 互相留言，
但**消息只能落在聊天会话上**——绑定看板任务的会话有专属通道。

## 常用命令

- `mindfs session list`：本节点（或 `--node <name>`）会话列表。
- `mindfs session get <key>`：单个会话元数据。
- `mindfs session read <key>`：结构化读取最近对话（角色、来源、正文）。
- `mindfs session create`：新会话（指定 root、agent、model、模式）。
- `mindfs session send <key> <message>`：给会话留言。
- `mindfs session diagnose <key>`：会话卡住 / 无响应时的取证。

维护动作：`fork`（要 `--seq N`）、`compact`、`archive`（`--unarchive` 取消）、
`delete`、`repoint`。`delete` / `archive` 影响共享状态：执行前先向用户确认。

## 跨节点互聊

- 目标在别的节点：`mindfs --node <name> session send <key> "..."`。
- 异步（默认）：立即返回 `request_id`，退出码 0；对方稍后处理。
- 同步：加 `--wait`（`--timeout` 默认 5m，上限 30m）阻塞到对方终态。
  - `status:"running"` 继续等（CLI 按 20s 分片轮询）；`completed` 带 `reply_text`，退 0；
  - `failed` / `cancelled` 退 1；总预算耗尽退 13；
  - `awaiting_user` 退出码 13：对方在等你，把问题带回用户。
- 来源会标注成 `[AGENT_MESSAGE from=<node>/<session>]`，对方能看到你是谁。

## 硬禁令

1. **不要给绑定任务的会话发 `session send`**：服务端返回 409 `target_is_task_session`。
   改用 `mindfs task message`，让消息走任务 Router，不要旁路。
2. **不要自动回环**：收到 `[AGENT_MESSAGE]` 先判断是否真需要回复；
   对方也在自动回你，就是在制造死循环。hop_depth 超限（默认 5）会被 409 拒绝。
3. **不要绕过 CLI 手搓消息**：所有留言都带来源信封与防死循环计数，手搓会破坏它。

## 会话卡住怎么办

1. `mindfs session read <key>` 看最后回合停在哪。
2. `mindfs session diagnose <key>` 取诊断证据（进程、超时、中断状态）。
3. 需要人工介入时把证据带回用户，不要反复重发同一消息。
