# 长驻 Claude 会话的可靠回合收口（turn / generation / AskUser）

> Scope IDs: G-ZF（claimed 2026-12-14T10:05Z）

Plan 2026-12-14。任务：把 MindFS turn、Claude generation、AskUser call 与后台
task-notification 的生命周期解耦，消除 `result.ignored` 永久滞收、提问卡状态错误、
Active 标记永久不清。范围仅实现与测试：不部署、不重启、不 push、不删数据、不改权限。

## 背景与根因

- `handleResultMessage` 只在 `isTurnBoundaryResult`（origin 空/human）或内容判据
  （G-XR）命中时收口；内容 miss 的后台 result 落回永久 `result.ignored`，回合永不收口。
- 既有兜底（G-XD 取消武装 / G-XL interrupt ACK 后 8s / API 30min 空闲看门狗）都不覆盖
  「无取消请求 + 后台 result 被忽略」；且看门狗 `WaitingForUser` 可无限豁免。
- `StreamHub.MarkSessionAwaiting` 不区分 call ID：错 ID 终态误清活提问、已收口 call 的
  迟到 created 事件会复活。

## 设计（复用既有取消收口状态机）

- adapter：`enqueueTurn` 单调 `turnGen`；ignored result 为当前队首 waiter 武装有限窗口
  `unknownResultConvergeGrace`（默认 2min，测试可缩）。真实进展（delta/工具/进度）续窗，
  反复 ignored 不续。窗口耗尽且无挂起提问/工具时置 `turnInterrupted` 经
  `forceCompleteStalledTurn` 收口，outcome=`unknown_result_terminal`；正常收口 disarm。
- AskUser：`AnswerQuestion` 重复答不覆盖、终态后不复活、取消/重启清态；hub awaiting 改
  call-ID 感知：错 ID 终态不清活提问、已收口 call 迟到 created 不复活。
- 看门狗：`stillWaiting` 以 hub 的 `AwaitingAnswer` 为权威；答已提交（hub 已清）不再豁免，
  超时走既有取消收口。

## 定向测试

- `session_unknown_result_converge_test.go`：有限窗口收口、活动续窗、提问/工具豁免、
  边界正常收口。
- `session_ask_lifecycle_test.go`：重复答、终态后迟到答、取消清态、重启清态、卡片唯一。
- `stream_hub_awaiting_callid_test.go`：错 ID 不清活提问、已收口不复活、空 ID 兼容清。
- `ws_session_turn_watchdog_test.go`：答已提交仍能收敛；hub 确认等待时豁免。

反向验证（变异）：删 ignore 分支武装 → 收敛测试红；删 wrong-ID guard → hub 测试红；
看门狗忽略 `stillWaiting` → 收敛测试红。均已复现并还原。

## 验证

相关 go test、`make test`、`make check-upstream`、`git diff --check` 实跑记录见
仓库根 `docs/archive/analysis/turn-closure-progress.md`。