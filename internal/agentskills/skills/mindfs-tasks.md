---
name: mindfs-tasks
description: 看板任务：创建、留言、推进、Router 决策与转录排障；worker 免审批与 task escalate 规范。
---

# mindfs-tasks

看板任务是**对话模型**：一个任务从一条用户留言开始，每轮由任务 Router 决定
走 workflow 还是直连执行。没有「阶段」或「模板」概念，冻结列是只读证据。

## 常用命令

- `mindfs task list [--status <状态>] [--limit <N>] [--task-number <N>]`：列表查询。
- `mindfs task get <id|#N> [--task-number <N>]` / `mindfs task overview`：单任务与总览；`#N` 按任务编号取详情。
- `mindfs task create <输入...> [--name <N>] [--worktree] [--workflow-choice <C>] [--workflow-version-id <V>]`：
  新任务（只含一条用户留言）。
- `mindfs task message <id> <正文...> [--agent <A>] [--workflow-choice <C>] [--workflow-version-id <V>]`：
  给任务留言（聊天会话的替代通道）。
- `--workflow-choice` 是选择枚举，不是 workflow 身份：`empty`（默认，交给推荐器）/
  `specified` / `disabled`（直连 agent）。`--workflow` 是它的旧别名。
- `--workflow <id>` 传裸 id 即可：后端解析为最新发布版本；没有任何发布版本时回落到
  worker 本地草稿（`workflows.local.json`），无需先发布。临时工作流只要出现在可用目录里
  就能这样启动。
- 需要钉住确切版本时写显式引用 `--workflow <id>:draft-rN`（本地草稿）或
  `--workflow <id>:vN`（已发布版本），CLI 会自动补成 specified；也可以沿用
  `--workflow-choice specified --workflow-version-id <引用>` 的两标志写法。
- 用户没指定 workflow 且推荐器无法给出可用建议时，系统会回落到直连 agent 回合，
  不会静默挑一个 workflow 运行。
- 生命周期：`mindfs task start|pause|resume|complete|cancel|terminate <id> [--reason <R>]`、
  `mindfs task delete <id>`。
- `mindfs task activities <id>`：执行活动流。
- `mindfs task decisions <id>`：Router 的历轮决策。
- `mindfs task router-transcript <id>`：Router 回合转录（排障用）。

通用标志：`--root <项目>` / `--node <节点>`（路由到目标节点执行）/ `--json`；
写操作可带 `--reason "<why>"`（可选审计上下文）。

## 你的角色决定约束强度

2026-12-12 起 worker 彻底免审批：变更直接生效并留审计标记，不再要确认、不再强制升级、不再落审批卡。

- **worker 会话（绑定了 task_id）**：对绑定任务负责，任何变更（留言、推进状态、调度、图结构、
  跨任务影响）直接放行并审计留痕。想让 Router 接管或裁决时，仍可显式 `mindfs task escalate`。
- **chat 会话**：任务操作是普通管理动作，自管即可；跨任务 / 全局变更走聊天里的用户确认卡。
- **schedule / headless**：只读与常规动作可用；L3 高危 fail-closed（退出码 **13**）。

## 升级（escalate）的正确姿势

escalate 现在是可选动作（不再是 worker 的强制路径）；需要 Router 接管或裁决时才用：
`mindfs task escalate <id> --action <action> --reason "<why>" [--target <JSON>] [--params <JSON>]`。
退出码 **11** = 已成功升级（fire-and-yield）：输出带 event_id，然后**停止**，不要轮询或重复升级。

1. 先读 `task decisions` 与 `router-transcript`，确认 Router 已经给过结论。
2. 有实质新信息（阻塞、外部依赖、范围冲突）才升级，reason 写清事实；
   `--target` / `--params` 只在 action 需要时给 JSON 对象。
3. 拿到 11 就收工，把 event_id 留在任务记录里。

## 排障

- 任务不动：`activities` 看最后一次执行是否失败、卡在哪个节点。
- Router 决策看不懂：`decisions` + `router-transcript` 对照。
- 执行结果与预期不符：先读转录，再决定是补留言还是升级；不要直接重跑掩盖问题。