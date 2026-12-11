# Router / 取消路径完整性修复

> Scope IDs: G-YH / G-YI / G-YJ（claimed 2026-12-11T04:43Z）

## Context

`docs/analysis/2026-12-11-kanban-task-failure-triage.md` 记录了三处已在生产暴露、但在 2026-12-11 仍未修的缺陷。用户要求「检查代码和更改记录，如果确实未动则三项都修」。

三项都确认未修：

1. Router `run_workflow` 同时给 `workflow_id` 与一个不存在的 `version_id` 时，静默回落到 workflow 最新版。
2. `cancel_run` 校验把 `waiting_user` 算进 OpenNodes，但运行时取消只收 queued/running；校验放行、执行不关闭。
3. 用户留言决策被 rejected 或回合超时后，`fallbackRoute` 按留言文本让 recommender 另挑一张已发布 workflow 起跑。

## 工作项

### R1 — 显式版本不得静默回落

- `resolveRouteWorkflowVersion` 对显式 `version_id` 使用精确解析（控制面 + 镜像）；找不到返回 `ErrVersionNotFound`。
- 只在没有 `version_id` 时按 `workflow_id` 取最新发布版。
- 测试：`TestResolveRouteWorkflowVersionRejectsMissingSpecifiedVersion`。

### R2 — cancel_run 收口 waiting_user

- run 级取消（`cancel_run`、用户取消、失败收尾）把 `waiting_user` 纳入可取消行。
- 人工 Complete/Fail 仍走独立的 agent-only 取消：完成一个任务不改写未决审批 gate 的历史 `waiting_user` 证据。
- 单节点 `cancel_node` 继续拒绝 waiting_user。
- 测试：`TestSupervisionCancelRunClosesWaitingUserNode`。

### R3 — rejected / 超时不再静默换 workflow

- 被拒回合保留模型已写的纯文本结论，把占位回复标成失败并留可见说明；不调用 `fallbackRoute`。
- Router 超时且没有救回动作时同样不回落；超时告知明确写「没有自动改走其它 workflow」。
- Router 完全不可用的降级回落保持不变。
- 测试：`TestRouterRouteInvalidActionsRejectWithoutFallback`、`TestRouterRouteTimeoutWithoutActionsNotifiesWithoutFallback`。

## 边界

- 不部署、不重启任何节点；本机 controller 不动。
- 不改生产任务库以外的数据；任务 #29/#30 记录修正在单独步骤完成。
- 不改 Router 的授权边界、人工 gate 审批语义或任务状态机。

## 验证

- 三个定向用例与相关 Router / Supervision / Workflow 回归组通过。
- `go build ./...` 通过。
- `make check-upstream` 通过。