# 取消回合的收口兜底：interrupt 已 ACK 但无 result 时强制收口

> Scope IDs: G-XL（claimed 2026-12-10T10:50Z）

## 背景

G-XD（2026-12-09，提交 `8e0b4a81`）修了「取消即武装」：被取消那一代的 ResultMessage
到达时收口回合。但 2026-12-10 pc-wsl 会话 `1796878274-92341f510150`（风电世界模型 /
生产数据）暴露了 G-XD 覆盖不到的子情形：

- 回合 53 起于 13:56:16（router 的 OpenMPI 对齐留言）。模型用 `run_in_background` 起了
  两个长任务，说「等结果落地再汇报」，generation 结束。
- 此后 CLI 侧只出现 `origin=task-notification` 的 ResultMessage（14:01:55 / 14:05:30 /
  14:07:21 / 18:12:10），全部被 G-KG 白名单忽略 —— 没有任何边界 result，回合 53 的
  waiter 永不收口。
- 用户 18:18–18:19 连按 5 次停止：`CancelCurrentTurn` 武装 + 发 interrupt，CLI 空闲，
  interrupt 只是 no-op ACK，**永远不会有 result 来收口**。G-XD 的「武装后由 result 收口」
  在这里没有 result 可等 —— 停止按钮失效、pending 灯常亮，直到有人重启服务（18:22:42）。

根因：G-XD 假设「取消后必有一条 result 来收口」。但当回合的 generation 已经结束、CLI
空闲时，interrupt 是 no-op，不产生 result，waiter 挂死。G-XD 修的是「result 先于 ACK」
的顺序竞态；这里是「根本没有 result」。

## 修复（本次只做这一条）

**取消收口兜底（cancel-converge watchdog）**：`CancelCurrentTurn` 在 interrupt ACK 之后，
若仍有 pending waiter，起一个兜底定时器；定时器到期时若该 waiter 仍未被任何 result 收口
（说明 CLI 空闲、interrupt 是 no-op），直接以 `turn canceled` 收口它。

- 只挂在 interrupt **ACK 成功** 分支；超时回退分支走 `turn.Cancel()` → turnCtx 取消 →
  SendMessage 的 `turnCtx.Done()` 收口，不需要兜底。
- 收口按「捕获具体 waiter + 是否仍在队列」判定，而不是无条件收口 `turns[0]`：sendMu 保证
  至多一个 waiter，但显式捕获该 channel 能避免与任何收口路径竞争时误收别的回合。
- 兜底时长 `cancelConvergeTimeout`（缺省 8s）：健康 generation 被 interrupt 后 1–2s 内出
  result，兜底不会触发；只有「永不出 result」的病态情形才等满兜底时长。误触发无害 ——
  用户已显式取消，提前收口正是其意图。
- 不回退 G-KG：非边界 result 在未取消时仍被忽略；兜底只在用户显式取消且无 result 时收口。

## 不做

- 不做「无取消的停滞自动收口」（不取消、纯靠超时收口）—— 违反 G-KG「宁可让回合继续跑也
  不要假 done」的判据，且可能误收真正在跑的长回合。用户按停止即可收口，已覆盖痛点。
- 不改 codex/acp/antigravity 取消路径（本缺陷是 claude 特有：interrupt ACK 协议 + origin
  白名单 + 本地 waiter 三者叠加）。
- 不杀进程、不改 WS 帧与前端、不动 `staleCancelTarget` 闸门、不改 `isTurnBoundaryResult`。

## 验收

- 定向测试：空闲 CLI（interrupt 只 ACK、不产生 result）下取消，waiter 在兜底时长内收到
  `turn canceled`。变异验证：删掉 `armCancelWatchdog` 调用 → 该测试红（回合不收口）。
- 回归：G-XD 的 `TestCancelArmsBeforeInterruptACKRace`（result 先于 ACK 仍由 result 收口）
  与 G-KG 的 `TestResultOriginNonBoundaryIsIgnored` 保持绿。
- `make check-upstream` 绿（新组已登记、测试已列、锚点未漂移）。