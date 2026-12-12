---
name: mindfs-workflows
description: 工作流：目录查询、草稿创建、typed patch 校验、dry-run 与发布治理边界（worker 免审批）。
---

# mindfs-workflows

Workflow 是可复用的任务执行图。它的结构变更（typed patch、发布）按角色治理：
worker 直接放行并审计留痕，chat 的全局或覆盖发布走用户确认卡，headless/schedule 的高危动作被拒。

## 常用命令

- `mindfs workflow list`：目录。
- `mindfs workflow get <id>`：单个工作流（含当前版本）。
- `mindfs workflow available [--input <text>]`：当前可用的工作流。
- `mindfs workflow create <id> --file <path|-> [--author <A>]`：从 JSON 文件建工作流。
- `mindfs workflow replace <id> --file <path|-> --revision <rN>`：整图替换（CAS）。
- `mindfs workflow patch-validate <id> --file <path|->`：校验 typed patch。
- `mindfs workflow patch-apply <id> --file <path|->`：应用已校验的 patch。
- `mindfs workflow dry-run --file <path|->`：试跑一次，不发布。裸 graph 会自动包成 `{"graph":...}`。
- `mindfs workflow publish <id> [--scope project|global] [--revision <N>] [--by <who>]`：发布。
- `mindfs workflow proposals <id>`：待处理提案。

`--file -` 表示从标准输入读 JSON（graph / patch / dry-run 输入都行），避免超长命令行。
`--node <节点>` 可把请求路由到目标节点执行。

## graph JSON

```json
{
  "nodes": [
    {"id": "a", "kind": "agent", "params": {"prompt": "在 {previous_input} 的基础上继续"}},
    {"id": "b", "kind": "agent", "params": {"prompt": "复核 a 的产出并给出结论"}}
  ],
  "edges": [{"from": "a", "to": "b"}]
}
```

- `id` 必填且唯一；`kind` 只能是 `agent` / `condition` / `human_gate` / `loop` / `notify`。
- `agent` 节点 **`params.prompt` 必填**（空/纯空白在 create、replace、patch、发布前都会被拒，
  不会等到 Run 启动才失败）。可选：`agent`、`model`、`harness`、`effort`、
  `writes_workspace`（默认 true；纯只读节点显式写 false，否则会占 writer gate）。
- `condition`：`params.expression` + `params.routes`，出边要带同名 `route`。
- `human_gate`：等待用户批准，**不能是最后一个节点**。
- `loop`：`params.max_iterations` + `params.exit_expression` + `params.graph` 子图。
- `notify`：`params.message`。
- 未知字段会被拒绝（`json: unknown field`），不会静默丢弃。嵌套图与 loop 子图同样适用。

## typed patch JSON

```json
{
  "base_revision": "r1",
  "author": "agent",
  "operations": [
    {"id": "op1", "op": "update_future_node", "node_id": "a",
     "node": {"id": "a", "kind": "agent", "params": {"prompt": "新提示"}}},
    {"id": "op2", "op": "add_node", "node": {"id": "b", "kind": "notify", "params": {"message": "done"}}},
    {"id": "op3", "op": "add_edge", "edge": {"from": "a", "to": "b"}}
  ]
}
```

- `op` 只有五种：`add_node` / `update_future_node` / `remove_future_node` /
  `add_edge` / `remove_future_edge`；`id` 是操作 id，必须唯一。
- `base_revision` 必须是 `workflow get` 返回的当前 `rN`，否则是 CAS 冲突。
- 校验失败返回 `{"error":"workflow patch invalid","issues":[...]}`；CLI 会把 `issues`
  原样打印，按 `message` 改，不要原样重发。
- patch 写不出来时用 `workflow replace` 整图替换：同样走 CAS 与 authoring 校验，
  不会绕过治理。

## 边界

发布 scope 决定治理路径：

- **项目级（`--scope project`）**：改自己的 workflow，各角色直接 publish。
- **全局 / 覆盖别人的 / 影响调度**：属 L3，按角色治理——worker 直接放行（审计留痕），
  chat 走审批卡（退出码 **12** = 卡已建、未执行；结果 **0** 批准执行或 **13** 拒绝 / fail-closed / 过期），
  headless / schedule 被拒（**13**）。
- 调度类变更：worker 可直接改图并审计留痕；想让 Router 接管或裁决时仍可显式 `task escalate`（见 `mindfs-tasks`）。

## worker 本地草稿

worker 节点（wsl / fn）没有源码库，但可以在**自己的项目**里直接建 workflow：

- `workflow create` 的 `root_id` 省略时按调用方项目自动补齐，草稿落在该节点的
  `workflows.local.json`，不写控制面库，也不会因为缺 root 被误判成 global 而进 L3 审批。
- 草稿版本形如 `<id>:draft-rN`，可直接关联任务启动，不必先发布：
  `task create "…" --workflow-choice specified --workflow-version-id <id>:draft-rN`
  （`--workflow-choice` 也可写成 `--workflow-choice <id>:draft-rN`，会自动补成 specified）。
- worker 上不要试图把控制面端点（发布审批、节点表）当本地 API 用；`node_is_worker`
  说明该路径只在主控存在，本地等价路径是草稿 + `specified` 运行。
- `workflow list` / `get` 在 worker 上会读到本机草稿与已发布版本。
- 发布：首次**项目级**发布（带 root）是 L2，各角色免审批；`--scope global` 或覆盖别人的属 L3，
  worker 直接放行（审计留痕），chat 走审批卡（12/13），headless/schedule 被拒（13）。
- MCP 薄壳（`mindfs mcp`）能看到本地草稿并用 `task_create` / `task_message`
  （`workflow: "specified"` + `workflow_version_id`）触发；草稿创建与发布仍在 CLI。

## 推荐顺序

1. `workflow list` / `get <id>` 看现状。
2. `patch-validate <id> --file -` 先校验（stdin 给 patch JSON）。
3. `dry-run --file -` 试跑确认行为。
4. `patch-apply` 或 `publish`（按上面的边界选 scope）。