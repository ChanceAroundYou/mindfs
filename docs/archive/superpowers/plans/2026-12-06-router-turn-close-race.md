# Router 回合与空闲清扫的关闭竞态

> Scope IDs: G-WG（claimed 2026-12-06T12:26Z）

进行中。2026-12-06。

## 现象

kanban #152（`task_70b63385ab1806ab` / `run-fa2cd15a62cdea74`）的答复修复上线后，第三次
尝试成功结算（`outcome=done`，分支提交 `890e01cc` / `acdb9e17`）。Router 随后提问
「这批改动现在合回 main，还是你先自己验一遍」。从这一轮起，所有后续回合（用户留言、
heartbeat、run_settled）的写入工具全部被拒：

```
router_say          → ask_user can only be combined with one say
router_message_agent → ask_user can only be combined with one say, not message_agent
router_run_workflow → 同一条限制
```

每一轮的 `router_decisions.actions_json` 都只有一条由最终文本合成的 `say`；会话正文里
模型反复说「三次派发都被调度器挡回来了」。合并、复核、部署因此全部没有发生。

## 根因

数据库与日志（2026-12-06T19:18:44–45Z，本机进程）：

```
19:18:44 [session/model] open session=claude-router-task_... action=resume_runtime_session agent_ctx_seq=84
19:18:45 [router] session.closed task=task_70b63385ab1806ab reason=idle timeout
19:18:45 [session/model] open.done ...
```

1. **清扫按「回合结束」时间判空闲。** `RouterSessionRecord.LastTurnAt` 只在回合结束时
   刷新。任务空闲数小时后第一轮开始，`sweepIdleOnce` 仍看到旧时间，于是在
   `OpenSession` 尚未返回时调用 `closeSession`。会话实际没被真正关掉（后续 `input`
   没有新的 open 行），但 `dropRouterToolBindings` 已把工具绑定表从 `AppContext`
   里删掉。
2. **句柄闭包住绑定对象。** 交给 CLI 的 MCP 句柄在首次 `OpenSession` 注册一次，闭包着
   当时的 `routerToolBindings` 对象。表被删除后，后续轮次 `routerToolBindings()` 建的
   是**新对象**并 `Set` 新 env，但存活会话继续调用旧句柄 → 写入落在提问轮的
   `routerTurnCollector`（已含 `ask_user + say`）→ `checkSingleTurnShape` 永远拒绝。

两个缺陷独立存在：清扫不该在回合中途关会话；即使关错了，句柄也必须按 key 解析当前表，
而不是永久闭包一个可能被删除的对象。

## 修复

- `kanban.RouterService.turnGates`：任务级回合锁。`runRouterTurn` 全程持有；
  `sweepIdleOnce` 用 `TryLock` 跳过正在跑的回合；`CloseTask` 等回合结束后再关。
  锁对象不随 `CloseTask` 删除（否则并发双方各持一把，互斥失效）。
- `api.AppContext.routerToolHandles`：交给 CLI 的句柄元数据取当前表，handler 每次
  调用时按 `(rootID, taskID)` 重新解析绑定表并调 `call(name)`。表被删除/重建后，同一个
  句柄仍落到当前轮；没有表时明确报错，不静默执行旧轮。

## 测试（先红后绿）

- `server/internal/api/router_runtime_bindings_test.go`
  - 注册句柄 → 摘表 → 调用必须报错（不能静默跑上一轮）。
  - 摘表后重建并 `Set` 新 env → 原句柄调用落到新 env。
- `server/internal/kanban/router_session_close_test.go`
  - 回合锁被占用时 `sweepIdleOnce` 不关会话；释放后同一会话正常关闭。