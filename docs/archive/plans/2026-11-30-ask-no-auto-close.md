# ask 等用户回答期间不再被超时自动关闭

> Scope IDs: G-TE（claimed 2026-11-29T16:28Z）

## 背景与取证

2026-11-30 用户反馈：ask 明明还卡着，前端却显示「已关闭」。

取证：

- `journalctl -u mindfs` 有 `[ws] session.turn.idle_timeout ... 回合连续无更新，取消本轮`；
  `server/internal/api/ws_session_turn_watchdog.go` 的 30 分钟空闲看门狗会把
  「没有任何事件帧」的回合直接 `cancel()`。ask 在等用户回答时天然没有事件，
  因此会被当成僵死会话取消，提问卡随之收口。
- 用户会话 `1795153550-b2ba5c5c4723`（pc-wsl / llm-deploy）取证：最新 ask 工具调用
  `call_3dd4044868094464a4b4828a` 仍是 `running`、`meta.answers` 为空、`meta.input` 带完整问题；
  但会话行的 `aux_ask_user_waiting` 为 0。回合结束 / 新一轮用户消息都会清这个标志，
  于是「工具还在等、徽标已灭」，卡片按徽标判据进入 `closed`。

## 根因

两个判据错位：

1. 空闲看门狗把「等用户回答」当成「无更新僵死」，超时 `cancel()` 回合、关闭提问卡。
2. 提问卡活跃态只看会被流程清位的 `aux_flags.ask_user_waiting`，而不是工具调用自身的
   `status` / `answers`；标志被清后，running 的 ask 仍显示 Closed 且不能作答。

## 修复

- 回合更新跟踪器新增 `waitingForUser` 状态；`OnUpdate` 见到 `ask_user` 工具调用
  `running/pending/in_progress` 时置位，收口时清位。空闲看门狗在该状态期间跳过取消，
  等用户回答不再有超时上限。非 ask 的僵死回合仍保留原看门狗。
- `findActiveAskUserCallId(timeline)` 改为只按时间线上的 ask 工具调用判定：
  status 仍在 running/pending/in_progress、有问题且没有 answers 即为活跃；
  不再读 `aux_flags.ask_user_waiting` 或进程内 pending。

## 验证

- RED → GREEN：`ws_session_turn_watchdog_test.go` 钉住「ask 等待期间不取消」「收口恢复计时」
  「非 ask 工具不清位」；`session-viewer-ask-active.test.mjs` 钉住「标志被清仍活跃」
  「已答复不活跃」以及 SessionViewer 不再用 aux_flags/pending 判据。
- 全量 Go / Web 测试与类型检查通过。
