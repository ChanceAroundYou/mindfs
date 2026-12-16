# 运行中 Workflow 未触发节点编辑（Router + 用户）

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XZ / G-YA / G-YB / G-YC（claimed 2026-12-10T16:34Z）

## 目标

让 Router 与用户在 workflow run 运行中直接编辑未触发节点：增删改节点、边、prompt/agent/harness/model，包含尚未迭代的 loop 内部节点；用户从任务 RunView 进入全屏编辑器。

## 范围

- patch 引擎增加 `parent_id` 作用域（loop 内部节点/边）与重放后置条件判断。
- Router 新工具 `router_patch_run` 直接应用；brief 暴露 run revision；新增 `router_inspect_run_graph` 只读工具。
- run patch / 全图编辑成功后唤醒 driver；冲突返回 `current_revision`。
- 前端 RunView 入口 + 全屏 run 编辑器：frozen 节点只读，revision CAS 保存，复用 run-scope AI authoring。

## 不做

- 不修改历史/已触发节点，不重置 loop 已迭代容器。
- 不改发布版本与草稿生命周期。
- 不含部署、push、服务重启。