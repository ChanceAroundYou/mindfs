# Worker workflow 自由创建与发布审批移除

> Scope IDs: G-YM / G-YN（claimed 2026-12-11T18:20Z）

## 背景

两个 worker 会话（fn / local-rag、pc-wsl / 风电世界模型）在新建任务 + workflow 时反复出错。
根因在控制面两处门槛：

1. `workflowPublishNeedsApproval` 对全局 scope 与「已有发布版本的覆盖」一律落一张
   待批准卡（waiting_user），worker 的 `save_workflow` 被挡在卡外，表现为创建失败/卡死。
2. `validateRuntimeEventActions` 只在 `worker_request` 回合放行 `save_workflow`；其它
   运行期事件回合（run_settled / turn_settled / completion_blocked 等）一律拒绝，Router
   在自动回合里无法固化或改 workflow。

## 决策（用户 2026-12-12）

彻底放开 worker 新建 / 修改 / 发布 workflow 的权限，去掉发布审批，减少人工介入。

## 改动

1. `workflowPublishNeedsApproval` 恒返回 false：任何 scope、任何已有版本都直接固化，
   不再落待批准卡。保留函数签名与既有待批准卡的解析路径（legacy 卡仍可批准/驳回）。
2. `validateRuntimeEventActions` 把 `save_workflow` / `patch_run` 纳入通用白名单，
   运行期事件回合也能直接发，不再只限 `worker_request`。

## 不在本次范围

- `human_gate` 的等待/审批、`create_approval` 的 L3 卡：属于运行中途审批与独立 L3 机制，
  与「新建 workflow 出错」无直接因果，且改动面大；如需一并移除另行批准。
- 部署、push、生产数据、本机重启。

## 针对性测试

- `TestWorkflowPublishNeedsApprovalGlobalNeverNeedsApproval` / `...DraftFirst` — 钉住任何 scope 都不需审批。
- `TestApplySaveWorkflowGlobalScopePublishesImmediately` / `...ExistingIDPublishesImmediately` — 钉住全局/覆盖直接发布、不落卡。
- `TestResolveWorkflowPublish{ApprovePublishesGlobal,RejectWritesNothing,StaleDraftFails}` — 钉住 legacy 待批准卡解析路径仍可用。
- `TestRuntimeEventAllowsWorkflowAuthoring` — 钉住运行期事件回合可 save_workflow / patch_run。