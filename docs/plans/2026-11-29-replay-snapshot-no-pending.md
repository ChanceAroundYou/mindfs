# 重放快照不得点亮「回复中」：止住 5 秒亮灭循环

> Scope IDs: G-SO（claimed 2026-11-29T01:31Z）

## 背景与取证

- 症状：远端节点（pc-wsl `721372d9-…`）的会话，输入框上方左侧状态条每 ~5 秒在
  「正在生成 / 已完成」之间跳一次；本机与 fn 不出现。用户提供三个复现会话。
- 2026-11-28 headless 浏览器取证（三路对齐：WS 帧类型+sessionKey、
  各节点 `/api/replying-sessions`、尾行文本 250ms 采样）：
  - `llm-deploy / 1795400204-49825255add8` 跳变周期 5.0s；同为 llm-deploy 的
    `1795153550-b2ba5c5c4723` 周期 5.3–5.5s（3998 条重放事件把定时器推后）。
  - 每个周期严格对应：`session.ready` → `session.stream{reset:true, events:[…]}` →
    下个 5s 轮询发现该会话不在 `/api/replying-sessions` → 重锚 → 再次 ready。
  - 旁路排除：发送 / WS `session.user_message` / accepted / 队列发送 / 断线重连
    帧均为 0，队列空，只有一条 WS 连接；`session.done` 从未到达。
  - 单次执行 `session.ready`（drop-ready 实验）后不再自动进入 pending，状态条 settles。

## 根因

两半叠加，缺一不成环：

1. 服务端 `server/internal/api/stream_hub_replay.go` 的 `nextReplayStepLocked`
   重放 `state.ReplyingList` **不看 `state.Active`**；回合结束后
   `ClearSessionPending` 只把 `Active=false`、条目与 ReplyingList 保留，于是每次
   `session.ready` 都会把**已结束回合**的事件整份重发。
2. 客户端 `web/src/app/realtimeWsSessionStream.ts` 的 `markStreamPending` 对每条
   非 done 事件无条件 `markSessionPending` —— 重放事件也会点亮 pending。随后
   `useReplyingSessionPoll.ts` 的 5s 轮询看到目标不在 replying 列表里，按
   `completedAnyNode` 判成「刚完成」→ `reanchorSession` → `session.ready` → 重放，
   形成自持的 5 秒循环。`completedAnyNode` 不排除激活节点，所以远端会话也会被重锚。

## 修改

- `web/src/services/session/sessionDispatcher.ts`：reset 批帧展开出的单个事件打
  `_replay: true`（只按 `reset === true`，展开判据仍只看 `events` 形状）。
- `web/src/app/realtimeWsSessionStream.ts`：`markStreamPending` 见 `_replay` 直接返回，
  不置 pending；活事件（订阅后新到达、不带该标）照旧点亮。
- 不改轮询的完成判定与重锚接线（保留活跃节点漏 done 时的兜底重锚）。
- 不改服务端重放语义；本修复只在客户端区分「快照重放」与「活增量」。

## 测试

- `web/tests/replay-snapshot-no-pending.test.mjs`
  - 派发层：reset 批帧的每个展开事件带 `_replay` 且不带 `reset/events`；非 reset
    批帧与单事件帧不带。
  - 消费层：`_replay` 事件不调用 `markSessionPending`；活事件调用一次；
    `message_done` 永不置 pending。

## 验收

- 该测试 + 相关存量（realtime-session-stream-handler、session-done-replay-no-reanchor、
  cross-node-replying-state、pending-completion-sub-session、
  thinking-tail-completion-reanchor）+ 前端全量 Vitest 全绿。
- `make check-upstream` 通过。
- 上线后：远端会话空闲时状态条不再周期亮灭；真实回合的「回复中」不受影响。

## 排除

- 不加远端 pending TTL；不改 `/api/replying-sessions` 过滤；不改服务端 ReplyingList 生命周期。
- 不重启本机服务；不推送、不部署。