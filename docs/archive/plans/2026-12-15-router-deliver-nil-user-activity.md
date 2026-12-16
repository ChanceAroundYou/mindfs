# Router 运行期回合投递缺来源留言导致进程 panic（pc-wsl 崩溃循环）

> Scope IDs: G-ZN（claimed 2026-12-15T05:12Z）

> 2026-12-15。触发场景：pc-wsl ship `52a9dc65` 后 restart 崩溃循环。

## 现象

pc-wsl `mindfs.service` 重启计数 142+，每 5s 一次：

```
panic: runtime error: invalid memory address or nil pointer dereference
(*ActivityService).applyRouteDeliver .../activity_route_deliver.go:37
(*ActivityService).applyRouteAction
(*RouterService).replayCoordinateEventDecision .../router_coordinate_turn.go:286
(*RouterService).retryInterruptedTurnDecision .../router_coordinate_turn.go:329
(*RouterService).beginCoordinateEventTurn
```

启动恢复对 root `wind-diff-world-model` / `wind-super-mimic` 中一条
`status=applying, trigger_kind=worker_request, user_activity_id=''` 的决策重放：
动作 `deliver_to_active_run`（`node_id=compare`）。`worker_request` 回合没有来源用户
留言，`userAct==nil`，`applyRouteDeliver` 第 37 行解引用 `userAct.ID` → panic。
进程重启后同一事件再被恢复 → 永久崩溃循环，worker 全程不可用。

## 根因

`deliver` / `answer_waiting` 的语义是「把某条用户留言交出去」，投递体从
`task_activities` 行读取（`DeliverActivityToActiveNodes` 以 `activity_id` 为外键），
没有留言就没有可投递的实体。但两处白名单把 `deliver` 放进了 `worker_request`：

- `service_turn_settled.go:routeActionAllowedWithoutUserActivity`
- `router_coordinate_evidence.go:validateRuntimeEventActions`

`deliverTargetError` 的注释本身写着「运行期事件回合根本不允许执行类动作」，两份
白名单与它矛盾。应用层守卫又只在 `userAct==nil` 时检查该白名单，于是放行到 applier。

## 修复

1. 两处 `worker_request` 白名单移除 `RouterActionDeliver`：worker_request 回合用
   say/notify/admin 动作；投递需要用户留言，明确拒绝（可见错误），而不是崩溃。
2. `applyRouteDeliver` / `applyRouteAnswerWaiting` 增加 `userAct == nil` 早退错误
   （防御纵深：任何路径都不该用 nil 解引用杀掉整个进程）。

## 测试

| 测试 | 钉住什么 |
|---|---|
| `TestValidateWorkerRequestRejectsDeliver` | 校验层拒绝 worker_request + deliver（整轮决策 rejected） |
| `TestWorkerRequestDeliverWithoutUserActivityIsRejected` | 应用层：已存决策（validation 之前产生的）重放时返回明确错误，不 panic |
| `TestRouteAppliersRejectNilUserActivity` | 两个 applier 直接收到 nil 留言时返回错误 |

## 验证

- `go test ./server/internal/kanban/ -count=1`：通过（87.6 s）
- `make check-upstream`：通过
- pc-wsl 重启后 `systemctl --user is-active mindfs` 稳定、崩溃决策落 failed

## 落地记录（2026-12-15）

- 修复提交：`fix(kanban): G-ZN 运行期回合投递不再用 nil 留言`（本条同批入库）。
- RED 复现：新测试在旧代码上打印与生产完全相同的栈（`activity_route_deliver.go:37`）。
- 已确认 home 的库没有该形态的 applying 决策，用户重启本机不会触发同一崩溃。

## 不做

- 不给运行期回合合成「用户留言」以保留 worker_request 投递能力（数据模型与 UI
  可见性都要改，属新需求）。