---
name: mindfs-tasks
description: 看板任务：创建、留言、推进、Router 决策与转录排障；worker 自管确认与 task escalate 规范。
---

# mindfs-tasks

看板任务是**对话模型**：一个任务从一条用户留言开始，每轮由任务 Router 决定
走 workflow 还是直连执行。没有「阶段」或「模板」概念，冻结列是只读证据。

## 常用命令

- `mindfs task list` / `get <id>` / `overview`：查询。
- `mindfs task create`：新任务（只含一条用户留言）。
- `mindfs task message <id> "..."`：给任务留言（聊天会话的替代通道）。
- 生命周期：`start` / `pause` / `resume` / `complete` / `cancel` / `terminate` / `delete`。
- `mindfs task activities <id>`：执行活动流。
- `mindfs task decisions <id>`：Router 的历轮决策。
- `mindfs task router-transcript <id>`：Router 回合转录（排障用）。

## 你的角色决定约束强度

- **chat 会话**：任务操作是普通管理动作，自管即可；跨任务 / 全局变更走审批卡。
- **worker 会话（绑定了 task_id）**：
  - 低风险写（留言、推进自己任务的状态）需要显式确认：
    `mindfs task message <id> "..." --confirm --reason "<why>"`；
    缺确认时退出码 **10**，附警告——补上 `--confirm --reason` 再重试，或改走升级。
  - 调度、图结构、跨任务影响：**不要自管**，升级给 Router：
    `mindfs task escalate <id> --action <action> --reason "<why>"`。
    退出码 **11** 表示已成功升级（fire-and-yield）：打印 event_id，然后**停止**，
    不要轮询、不要重复升级、不要绕过 Router 自己干。
- **schedule / headless**：只读与常规动作可用；L3 高危 fail-closed（退出码 13）。

## 升级（escalate）的正确姿势

1. 先读 `task decisions` 与 `router-transcript`，确认 Router 已经给过结论。
2. 有实质新信息（阻塞、外部依赖、范围冲突）才升级，写清 reason。
3. 拿到 11 就收工，把 event_id 留在任务记录里。

## 排障

- 任务不动：`activities` 看最后一次执行是否失败、卡在哪个节点。
- Router 决策看不懂：`decisions` + `router-transcript` 对照。
- 执行结果与预期不符：先读转录，再决定是补留言还是升级；不要直接重跑掩盖问题。
