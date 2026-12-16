# 取消回合后状态收口：interrupt 武装先行 + 收口可观测

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XD（claimed 2026-12-09T10:25Z）

## 背景

用户点停止后回合「停止不掉」。运行时证据（pc-wsl，会话 `1796463636-06369d748a24`）：

- 停止请求全部到达 worker（`[ws] session.cancel`，`target_turn=100`），`CancelCurrentTurn` 被调用且返回 nil。
- interrupt 在 CLI 侧生效（转录写入 `[Request interrupted by user]`），但同一秒服务端收到 `result.ignored origin="task-notification"` —— 被 2026-10-27 白名单（G-KG）忽略，回合 100 的 waiter 永远不收口。
- 之后 CLI 因后台任务 `<task-notification>` 自行开新循环继续跑（无服务端回合），叠加项目 Stop hook 拒绝停止，进程持续工作。

根因（主因）：`CancelCurrentTurn` 只在 `stream.Interrupt` **成功后**才 `markTurnInterrupted()`。interrupt 的 ACK 与被中断 generation 的 ResultMessage 走 SDK 的两条不同通道（`pendingReqs` channel vs `msgCh`），到达顺序不确定 —— ResultMessage 先到时 `turnInterrupted` 还没武装，`handleResultMessage` 的「已武装则收口」分支（`session_message_loop.go` 的非边界分支）拿不到标志，result 被当幽灵忽略，回合永不收口。

## 范围（本次只做 Fix 1 + Fix 2）

- **Fix 1（收口）**：取消决定做出时立刻武装 `turnInterrupted`（在发 interrupt 之前），使「被取消的这一代，无论 origin，其 ResultMessage 都收口当前回合」。武装是一次性、被消费即清除；边界 result（human/channel/peer/coordinator）仍走正常 `completeTurn(resultErr)`，不清掉与 G-KG 白名单的边界。
- **Fix 2（可观测）**：`CancelCurrentTurn` 的 interrupt 成功/超时回退各补一条分级日志；`result.ignored` 带上「是否有 pending interrupt」，让这类问题一眼可定位。

## 不做

- 不杀进程（Fix 3 硬停语义，需单独授权）。
- 不动 Stop hook（用户配置，非 MindFS 代码）。
- 不改 codex/acp 适配器的取消路径（本次只修 claude 通知循环这一类）。

## 验收

- 新增针对性测试：取消武装后，非边界 origin（task-notification）的 ResultMessage 收口回合（waiter 收到 `turn canceled`），且武装标志被清除、不残留到下一轮。
- 回归：G-KG 的 `TestResultOriginNonBoundaryIsIgnored`（无武装时非边界 result 仍忽略）保持绿。
- `make check-upstream` 绿（定制已登记、测试已列）。

## 完成状态（2026-12-09）

验收全达标，提交 `8e0b4a81`（Scope: G-XD）：

- 4 个定向测试绿；竞态测试 `TestCancelArmsBeforeInterruptACKRace` 经假 transport
  （SDK `WithTransport`）驱动真实 `CancelCurrentTurn → Stream.Interrupt`，重放生产顺序
  （result 先于 ACK）。变异验证：删掉取消即武装 → 该测试红，日志复现生产症状
  （`result.ignored origin="task-notification"`、回合不收口）；恢复后绿。
- G-KG 回归 `TestResultOriginNonBoundaryIsIgnored` 绿；`go build ./...` 与 claude 包全量测试绿；
  `make check-upstream` 绿（555 组，G-KG 锚点随 `dispatchMessage` 抽取同提交更新到新位置）。
- 未 push、未部署、未重启；Fix 3（杀进程）/ Fix 4（Stop hook）按范围不做。