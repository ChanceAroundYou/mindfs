# 停止按钮覆盖 CLI 自发代次（后台流回合）

> Scope IDs: G-YV（claimed 2026-12-12T10:43Z）

## 背景

2026-12-12 17:38 本机会话 `1796806404-7a217d95b820` 现场（journal 可复现）：

- 17:20:14 最后一条 `[ws] session.done`（用户回合正常结束）。
- 17:21–17:37 该会话持续产出 tool 事件（task-notification / 后台 Task 子代理回执），
  `[router] record tool Step failed … context canceled` 每 10–25s 一条。
- 17:38:07 / 17:38:14 / 17:38:18 用户连点三次停止，全部
  `[ws] session.cancel … target_turn=0`，之后没有任何 `turn.cancel` / `interrupt_ack`。
- 停止之后 17:38:13 / 17:38:35 仍有事件在流。

两个独立缺口：

1. **取消只认登记回合。** `registerActiveTurn` 只在 `SendMessage` 里调用
   （`server/internal/api/usecase/session_send.go:28`）。CLI 自发代次
   （task-notification、后台子代理回执、自动压缩后的续跑）不经过 `SendMessage`，
   `ActiveTurnID=0`，`CancelSessionTurn` 在 `active == nil` 分支静默 `return nil`
   （`usecase/session.go:369-372`），interrupt 从未送进 CLI。
2. **灯只认用户回合的 `session.done`。** 自发代次的事件让 StreamHub 惰性重建
   `StreamActive=true` 的空身份条目（`stream_hub_replay.go:50`），`ListReplyingSessions`
   在 90s 窗口内把它报成「回复中」；前端 `streamActivity` 再保留 15s。
   自发代次没有 waiter，`completeTurn` 不产生 `session.done`，灯没有落点。

## 目标

用户点停止 = 停止当前可见的生成，即使 MindFS 没有登记回合；停止后灯在一个轮询周期内收敛。

## 方案（范围 A）

- `claude.session` 新增 `InterruptBackgroundTurn()`：只向 CLI 发 `stream.Interrupt`
  （带 3s 超时），**不**武装 `turnInterrupted`、不武装看门狗 —— 没有 waiter 可收口，
  武装只会把取消标志留给下一个不相干的 result。
- `usecase` 新增 `InterruptSessionWithoutTurn`：按会话行推断 agent，从 agent pool 取活会话；
  只对实现 `InterruptBackgroundTurn` 的 agent 生效（codex/acp 不动）。
- `WSHandler.handleSessionCancel` 在 `target_turn == 0` 且 StreamHub 报该会话
  `SessionStreamActive` 时调用上述入口；成功后丢弃这条「只有流事件撑着」的投影
  （失败/仍有事件抵达时会被重新点亮，自纠偏）。
- 新 hub 方法：`SessionStreamActive`（90s 窗口判定，复用 `streamOnlyActiveLocked`）与
  `ClearStreamActivePending`（仅当 `!Active && !AwaitingAnswer && len(Queue)==0` 才删）。

## 不做

- 不改 turn registry、不改 `boundary_by_content` 判据、不动 G-XD/G-XL 收口路径。
- 不改前端（清灯沿用现有轮询 + retention）。
- 不处理「已登记回合但 interrupt 不收敛」（pc-wsl 另一族，另行处理）。
- 不取消后台 Task 子代理本身（它们是独立会话，父会话只中断当前代次）。

## 验收

- 单测：hub 窗口与删除守卫；claude `InterruptBackgroundTurn` 用假 transport 驱动，
  断言发出 interrupt 且 `turnInterrupted` 保持 false；usecase 用假 registry 验证取会话与跳过。
- `make test`、`make check-upstream`。
- 线上复现路径：对处于 StreamActive 的会话点停止 → journal 出现
  `turn.cancel.orphan_interrupt` / `background_interrupt_ack`，不再只有 `target_turn=0`。