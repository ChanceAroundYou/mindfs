---
name: mindfs-workflows
description: 工作流：目录查询、草稿创建、typed patch 校验、dry-run 与发布审批边界。
---

# mindfs-workflows

Workflow 是可复用的任务执行图。它的结构变更（typed patch、发布）受治理约束：
项目内自管可以，全局或覆盖别人的一律走审批。

## 常用命令

- `mindfs workflow list`：目录。
- `mindfs workflow get <id>`：单个工作流（含当前版本）。
- `mindfs workflow available [--input <text>]`：当前可用的工作流。
- `mindfs workflow create <id> --file <path|-> [--author <A>]`：从 JSON 文件建工作流。
- `mindfs workflow patch-validate <id> --file <path|->`：校验 typed patch。
- `mindfs workflow patch-apply <id> --file <path|->`：应用已校验的 patch。
- `mindfs workflow dry-run --file <path|->`：试跑一次，不发布。
- `mindfs workflow publish <id> [--scope project|global] [--revision <N>] [--by <who>]`：发布。
- `mindfs workflow proposals <id>`：待处理提案。

`--file -` 表示从标准输入读 JSON（graph / patch / dry-run 输入都行），避免超长命令行。
`--node <节点>` 可把请求路由到目标节点执行。

## 边界

- **项目级（`--scope project`）**：改自己的 workflow 可以直接 publish。
- **全局 / 覆盖别人的 / 影响调度**：publish 走审批卡，退出码 **12** 表示卡已建、
  未执行；拿 approval_id 等用户裁决，结果 **0**（批准并执行）或 **13**（拒绝 / fail-closed / 过期）。
- 调度类变更优先升级任务 Router（见 `mindfs-tasks`），而不是直接改图。

## worker 本地草稿

worker 节点（wsl / fn）没有源码库，但可以在**自己的项目**里直接建 workflow：

- `workflow create` 的 `root_id` 省略时按调用方项目自动补齐，草稿落在该节点的
  `workflows.local.json`，不写控制面库，也不会因为缺 root 被误判成 global 而进 L3 审批。
- 草稿版本形如 `<id>:draft-rN`，可直接关联任务启动，不必先发布：
  `task create "…" --workflow specified --workflow-version-id <id>:draft-rN`。
- `workflow list` / `get` 在 worker 上会读到本机草稿与已发布版本。
- 发布：首次**项目级**发布（带 root）是 L2，免审批；`--scope global` 或覆盖别人的仍走
  审批卡（12/13）。
- MCP 薄壳（`mindfs mcp`）能看到本地草稿并用 `task_create` / `task_message`
  （`workflow: "specified"` + `workflow_version_id`）触发；草稿创建与发布仍在 CLI。

## 推荐顺序

1. `workflow list` / `get <id>` 看现状。
2. `patch-validate <id> --file -` 先校验（stdin 给 patch JSON）。
3. `dry-run --file -` 试跑确认行为。
4. `patch-apply` 或 `publish`（按上面的边界选 scope）。