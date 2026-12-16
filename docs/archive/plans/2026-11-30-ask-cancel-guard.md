# ask 等待回答期间拒绝取消回合

> Scope IDs: G-TP（claimed 2026-11-29T23:46Z）

## 背景

2026-11-30 用户反馈：ask 卡片在还没来得及点击时就显示已关闭。取证显示，30 分钟空闲看门狗修复已上线且运行中的二进制包含该修复；真正关闭卡片的是前端发来的 `session.cancel`：

- 02:59:00、03:02:23 目标会话各有一次 `[ws] session.cancel ... request=cancel-<时间戳>`；
- 对应 ask 工具调用从 `running` 变为 `failed`，`meta.error = "turn canceled"`；
- 用户确认期间只做了刷新 / 切换会话，没有点停止或按 Esc。

## 根因

`session.cancel` 到达 `CancelSessionTurn` 后无条件调用 agent 的 `CancelCurrentTurn()`。Claude/Codex 适配器随即 `cancelPendingQuestions("turn canceled")`，把仍在等待用户作答的 ask 工具调用收口。刷新 / 切换会话时前端补发的 cancel 因此能关掉仍可作答的卡片。

## 修复

- Claude / Codex 会话暴露 `HasPendingQuestion()`，以带锁的 `questionWaits` 判断是否仍有 ask 在等回答。
- `CancelSessionTurn` 在调用 `CancelCurrentTurn()` 之前检查该状态；有待回答提问时记录 `reason=ask_waiting` 并拒绝取消，回合与卡片保持原样。
- 用户明确答复后 waiter 被清掉，停止按钮和内部收尾仍然照常工作。

## 验证

- RED → GREEN：`TestCancelSessionTurnKeepsWaitingAskAlive` 钉住「ask 等待期间 cancel 不得结束回合、不得调用 `CancelCurrentTurn`」；Claude/Codex 各自测试 `HasPendingQuestion` 随 waiter 登记与收口变化。
- 全量 Go 测试、前端类型检查与 `make check-upstream`。
