# Router 在用户留言回合管理 workflow 节点

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XF（claimed 2026-12-10T00:12Z）

> 现场：pc-wsl 用户说「请让该节点继续」，Router 回复「重试指令被系统拒绝 —— 本回合是
> 用户留言回合，不带监管观测」。用户判定这类限制过重：连 task 的 workflow 节点都不能
> 正常管理。

## 背景

节点管理工具（`router_retry_node` / `router_resume_run` / `router_cancel_*` /
`router_notify_user` / `router_escalate`）只在 brief 带 `supervision` 块时可用，而
`supervision` 块**只挂给运行期事件回合**：用户留言回合恒为 nil。结果是用户一句
「继续 / 重试那个节点」必然被 `retry_node requires a supervision block; this turn has none`
挡回，Router 只能让用户另找入口。

第二层是证据分级：`unknown`（进程重启后状态不明）被归为 `uncertain`，
`cancelled`（重启对齐把其余节点投影成 cancelled）被归为 `non_retryable`，两者在事件
回合都不允许自动重试 —— 这个口径对自动巡检是对的，但用户明确指令不该被同一把尺子
挡住。

## 改动

### 1. 用户留言回合挂监管块（`router_brief.go`）

`turnBrief` 在 `trigger.Kind == RouterTriggerUserMessage && Event == nil` 且监管模式非 off
时，用 `store.WorkflowRunForTask` 取当前 Run，调 `supervisionObservation` 挂到
`brief.Supervision`，并置 `UserRequested = true`。没有 Run 的任务维持 nil（工具按原样
拒绝，因为没有可管的节点）。

`SupervisionObservation` 新增 `UserRequested bool`（`router_supervision.go`），作为
payload 的一部分下发给模型，也是校验层的授权依据。

### 2. 校验层按「谁在要求」分级（`router_supervision_actions.go`）

- `retry_node`：`uncertain` / `non_retryable` 只在 `UserRequested` 时放行；每节点自动
  重试预算（`MaxRetriesPerNode`）对用户指令不适用，但仍受每 Run / 每小时的**动作**预算
  约束（`MaxActionsPerRun` / `MaxActionsPerHour`）—— 控制的是副作用次数，不是失败性质。
- `resume_run`：`UserRequested` 时跳过「证据不确定 → 先 notify」的拦截；open 节点与
  正在回复的结构性检查保留。

### 3. 重启冻结的 cancelled 节点可被显式重试（`workflow_runtime.go`）

`createWorkflowNodeAttempt` 的可重试状态加入 `NodeRunCancelled`。重启对齐会把 unknown
节点之外的节点投影成 cancelled，用户要求「把这一轮跑完」时它们必须能重新排队；否则
只能靠新开一轮。跳过（skipped）与 loop 节点仍不可重试。

### 4. 工具描述与提示词（`router_supervision_tools.go`、`router_prompt.md`）

- `router_retry_node` 的描述在 `UserRequested` 时改为「uncertain / cancelled 也可重试，
  每节点预算不适用」。
- `router_resume_run` 说明用户明确要求时不受 uncertain 限制，且全 cancelled 的 Run
  应逐节点 retry。
- 提示词规则 23 从「只在运行期事件回合出现」改为「事件回合与用户留言回合都会挂上」，
  并明确「用户说继续就直接做，不要用证据不确定回绝」。

## 测试

`server/internal/kanban/router_user_turn_supervision_test.go`：

| 测试 | 钉住什么 |
|---|---|
| `TestUserTurnRetriesUnknownNodeWithoutEventTurn` | 用户留言回合 brief 带 `user_requested`，unknown 节点被重试成 attempt 2 |
| `TestUserTurnRetriesCancelledNodesToContinueChain` | 同一回合可重试重启冻结的 cancelled 节点 |
| `TestValidateSupervisionRetryUncertainOnlyWhenUserRequested` | 事件回合仍拒绝 uncertain；带 `UserRequested` 才放行，且不受每节点预算限制 |

`scriptedRouterAgent` 增加 `prompts` 记录与 `lastPrompt()`，用于断言 brief payload。

## 验证

```bash
go test ./server/internal/kanban/ -run 'TestUserTurn|TestValidateSupervisionRetryUncertain|TestSupervision' -count=1
go test ./server/internal/kanban/ -count=1
make check-upstream
```

## 边界

不 push、不部署、不重启任何服务。分发到 pc-wsl 需要用户另行批准。