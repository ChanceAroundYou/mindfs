---
name: mindfs-workflows
description: 工作流：目录查询、草稿创建、typed patch 校验、dry-run 与发布审批边界。
---

# mindfs-workflows

Workflow 是可复用的任务执行图。它的结构变更（typed patch、发布）受治理约束：
项目内自管可以，全局或覆盖别人的一律走审批。

## 常用命令

- `mindfs workflow list` / `get <id>` / `available`：查询目录与可用性。
- `mindfs workflow create`：从草稿建工作流。
- `mindfs workflow patch-validate --file -`：从 stdin 读 typed patch JSON 并校验。
- `mindfs workflow dry-run`：对真实输入试跑，不产生副作用。
- `mindfs workflow patch-apply`：应用已校验的 patch。
- `mindfs workflow publish`：发布。
- `mindfs workflow proposals`：待处理提案。

`--file -` 表示从标准输入读 JSON（图结构、patch 都行），避免超长命令行。

## 边界

- **项目级、只影响自己任务**的结构调整：可以自管，但先 `patch-validate` 再 `dry-run`，
  两步都干净才 `patch-apply`。
- **全局 / 覆盖他人 / 影响调度**：必须发布审批。触发审批时退出码 **12**
  （返回 approval_id，未传 `--wait` 立即返回）；加 `--wait` 阻塞到用户点批准。
- 用户拒绝或审批过期：退出码 **13**。停止，把原因带回用户，不要换个形式重试。
- 调度类变更优先升级任务 Router（见 `mindfs-tasks`），而不是直接改图。

## 推荐顺序

1. `workflow get <id>` 读现状。
2. 写 patch JSON → `patch-validate`（结构错误在这一步暴露）。
3. `dry-run`（语义错误在这一步暴露）。
4. `patch-apply` 或 `publish`（按上面的边界）。
5. 结果留证据：把 dry-run 摘要与最终 id 写进任务记录或对话。
