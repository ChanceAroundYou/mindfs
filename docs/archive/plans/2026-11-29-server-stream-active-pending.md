# 服务端把「回合边界后仍在吐流」的会话报成回复中

> Scope IDs: G-SR（claimed 2026-11-29T02:50Z）

## 背景与取证

pc/wsl 远端会话的状态条 5 秒一跳，客户端取证（B 计划）已经确认：WS 活事件持续到达，
但该节点 `/api/replying-sessions` 的列表里没有这个会话。服务端侧的数据流是：

1. 真实回合结束 → `EndSessionTurn` → `ClearSessionPending` 删除 pending 条目；
2. 回合边界之后，后台任务 / 自主循环仍经 `BroadcastSessionStream` 推事件；
3. `AppendReplyEvent` 用 `ensurePendingSessionLocked` 惰性重建 `SessionPendingState`，
   新条目 `RootID=""`、`Active=false`；
4. `ListReplyingSessions` 的 `blank(state.RootID)` 与 `!Active && !AwaitingAnswer`
   两道闸门把它跳过；
5. 客户端 5s 旁路轮询据「不在列表里」判成刚完成 → 重锚 → ready → 重放。

## 改动

- `server/internal/api/stream_hub_types.go`：`SessionPendingState.StreamActive`。
  刻意**不参与 Active**：Active=true 会让 `reserveOrQueueSessionMessage` 把用户新
  消息排进队列，而队列要等下一轮 `EndSessionTurn` 才排空 —— 流活跃恰恰没有下一轮。
- `server/internal/api/stream_hub_replay.go`：
  - 拆出 `appendReplyEventLocked`；
  - 新增 `AppendStreamEvent(rootID, sessionKey, event)`：没有在途回合（且不在等回答）
    时，给条目补上 `RootID` 并置 `StreamActive`；终结帧（`message_done` / `error` /
    `login_notice`）清掉该标记；
  - `StreamOnlyActiveTTL = 90s` 与 `streamOnlyActiveLocked`。
- `server/internal/api/stream_hub.go`：
  - `BroadcastSessionStream` 改走 `AppendStreamEvent(rootID, …)`；
  - `ListReplyingSessions` 把窗口内的 `StreamActive` 条目以 `status="replying"` 上报；
  - `ClearSessionPending` 的保留分支清 `StreamActive`。
- `server/internal/api/stream_hub_pending.go`：`setPendingUserAt` / `SetPendingReply`
  在真实回合接管时清 `StreamActive`。
- `server/internal/api/stream_hub_stream_active_test.go`：见下表。

### 为什么需要 TTL，为什么是 90s

后台事件没有 `MessageDone` 可等：流停掉也不会再有终结帧。不设上限，惰性条目会把
会话永久报成回复中（灯不灭、完成音不来）。90s 的依据：后台自主循环真在干活时事件
间隔是秒级到十几秒，连续静默 90s 说明没有新输出，按「不在回复中」处理对用户最有利。
TTL 只作用于 `StreamActive`；真实回合的 `Active` 不受静默影响（长工具调用可以几分钟
没有事件，见 `PendingSessionSnapshot` 的注释）。

## 针对测试

| 测试 | 钉住什么 |
|---|---|
| `TestBroadcastStreamEventWithoutTurnReportsReplying` | 回合边界后的活事件出现在列表里（RootID 已补、status=replying），且 Active 仍为 false |
| `TestStreamOnlyActiveExpiresAfterSilence` | 超过 TTL 的僵尸流不再上报；窗口内的仍上报 |
| `TestTerminalStreamEventClearsStreamActive` | `message_done` 立即清掉流活跃 |
| `TestRealTurnNotDowngradedBySilence` | 真实回合的旧时间戳不降级 |
| `TestStreamEventDoesNotQueueUserMessage` | 流活跃不阻塞用户新消息（不排队） |
| `TestStreamEventWithoutRootDoesNotRegister` | 无 root 归属的事件不凭空点亮 |

## 验证

- `go test ./server/internal/api/ -count=1` 通过（39.9s）。
- `go test ./server/... -count=1` 全绿。
- 浏览器验证需要 pc 节点重装二进制，属于维护窗口动作（见下）。

## 上线需要用户确认的窗口

**必须重启 pc 的 mindfs 才会生效，而重启会杀掉 pc 上正在跑的自主循环会话。**
本次只实现与本地验证：不安装、不部署、不重启 pc，也不动本机服务。
用户确认窗口后再走 `ship` / `deploy-all.sh`；客户端 B 可以先单独上线，不依赖本项。

## 排除

- 不改 `ReplayPending` / `nextReplayStepLocked` 的重放内容（G-SO 已在客户端阻止重放
  点亮 pending；重放的事件本身是真实输出，保留）。
- 不改 `IsSessionReplying`（排队 / send-now 语义），不把 `StreamActive` 当真实回合。
- 不 push、不删数据、不重启。`/api/replying-sessions` 的返回结构不变。