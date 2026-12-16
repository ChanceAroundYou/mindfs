# 回合收口修复 · PROGRESS

> **ARCHIVED — 历史记录**：本文是一次性核实/进度记录，保留作证据，不再作为当前指令或状态来源；归档约定见 [docs/archive/README.md](docs/archive/README.md)。

任务：MindFS 长驻 Claude CLI 会话的可靠回合收口（turn / generation / AskUser / 后台
task-notification 生命周期解耦）。放射范围：实现 + 测试；不部署、不重启、不 push。

## 1. 代码 / 测试基线（变更前，2026-12-14）

工具链：`go1.26.5 linux/amd64`（`$HOME/.local/share/go`，裸跑）。

| 命令 | 结果 |
|---|---|
| `go test ./server/internal/agent/claude/ ./server/internal/api/` | `ok ...claude 1.519s` / `ok ...api 16.467s` |
| `make test`（`go test ./...` 全量） | `EXIT=0`，无 `FAIL` |

现场样本（只读，不提交）：`/mnt/fnos/work/projects/local-rag/.mindfs/sessions/1796913367-cbe0857c536c.jsonl`
（fn/local-rag，238 行）。观察到末段存在「user 已落、agent 行 `source=None` 且长间隔」的
异常回合，与「后台 task-notification 收尾 result 被忽略、回合永不收口」一致。

## 2. 现状与根因

- `handleResultMessage`（`server/internal/agent/claude/session_message_loop.go`）：
  result 仅当 `isTurnBoundaryResult`（origin 空/human）或 `turnText.matchesResultText`
  （G-XR 内容判据）时收口；否则 `result.ignored` **永久等待**。
- G-XR 已修「内容命中」的常见情形，但内容判据 miss 时（正文未流出、格式/截断差异、
  usage 全 0 的后台收尾）仍落回永久 ignored —— 这是本次要闭合的残余。
- 既有兜底只有：G-XD（已武装取消）、G-XL（interrupt ACK 后 8s 兜底）、API 空闲看门狗
  （30min，但 `WaitingForUser` 可无限豁免）。三者都不覆盖「无取消请求 + 后台 result 被忽略」
  的滞收。
- AskUser 会话级 awaiting（`StreamHub.MarkSessionAwaiting`）不区分 call ID：错 ID 的终态
  会清掉另一条仍在等的提问；已收口的 call 迟到 created 事件会重新点亮。
- 空闲看门狗 `WaitingForUser` 一旦置位即无限豁免，答已提交但 tool terminal 丢失时永久挡收敛。

## 3. 设计（复用现有取消收口状态机）

### A. 回合/generation 关联 + 有限收敛（adapter）
- `enqueueTurn` 递增单调 `turnGen`；忽略 result 时捕获当前队首 waiter + gen 武装一次性定时器
  `unknownResultConvergeGrace`（默认 2min，测试可缩）。
- 定时器回调校验：目标 waiter 仍在队首、未武装取消、无挂起提问、无在途工具、且自武装后
  **无助手真实进展**（delta/工具/进度会 `touchTurnActivity` 重置）。全部满足才判定为
  「无法关联的收尾 result」→ 置 `turnInterrupted` 后经 `forceCompleteStalledTurn` 收口，
  outcome=`unknown_result_terminal`。
- 边界/内容命中正常收口时 disarm；反复 ignored 不重置（后台通知不能无限续命）。

### B. AskUser call-ID 全生命周期
- adapter：`AnswerQuestion` 幂等（重复答案不重复投递、驳回终态后不复活）、取消/重启清态，
  加针对性测试。
- `StreamHub.MarkSessionAwaiting` 改为 call-ID 感知：权威清（空 ID，答题提交/回合结束）
  无条件清并记录已关；终态清按 ID，**错 ID 不清活提问**；已关 call 的迟到 created 不复活。

### C. 看门狗只豁免正常用户等待
- `watchSessionTurnIdle` 增加 `stillWaiting` 回调；仅当 tracker 置位 **且** 会话在
  `StreamHub` 上仍 `AwaitingAnswer` 才豁免。答已提交（hub 已清）则不再豁免，超时走既有
  取消收口。故障收敛不再被无限阻塞。

## 4. 交付物

- [x] adapter：`session.go` / `session_turn.go` / `session_message_loop.go` / `session_tool_pending.go`
- [x] hub：`stream_hub.go` / `stream_hub_pending.go`
- [x] watchdog：`ws_session_turn_watchdog.go` / `ws_session_message.go`
- [x] 测试（新文件，单文件 ≤500 行）+ 反向验证（变异）
- [x] Scope ID G-ZF + `docs/upstream-customizations.yaml` 登记 + Conventional Commit
- [x] 实跑：相关 go test / `make test` / `make check-upstream` / `git diff --check`

## 5. 验证记录（真实输出，2026-12-14）

相关包测试：

```
$ go test ./server/internal/agent/claude/ ./server/internal/api/ -count=1
ok  	mindfs/server/internal/agent/claude	2.322s
ok  	mindfs/server/internal/api	19.714s
```

全量 `make test`：第一次 EXIT=2，仅 `kanban TestCompleteTaskNoRunWithoutVerifierParks`
在 `TempDir RemoveAll cleanup: ... tasks: directory not empty` 处红（已知清理竞态，与本
改动无关）；该用例单跑 `-count=3` EXIT=0，全量重跑 EXIT=0、52 个 `ok`、无 FAIL。

`make check-upstream`：EXIT=0，`✓ 全部通过：3693 个 delta 文件被 606 组完整覆盖`
（G-ZF 已登记，计划/进度文件也已纳入 files；顺带修正被本改动移动的 G-TE / G-XL 陈旧锚点）。

`git diff --check`：EXIT=0（无空白错误）。

反向验证（变异均先红后还原）：

- 删 `handleResultMessage` ignored 分支的 `armUnknownResultConvergence` →
  `TestIgnoredResultConvergesAfterBoundedGrace`、`...GraceExemptWhileQuestionPending` FAIL。
- 看门狗豁免改回只看 `tracker.WaitingForUser()`（忽略 `stillWaiting`）→
  `TestSessionTurnWatchdogConvergesWhenAnswerAlreadySubmitted` FAIL。
- 删 hub wrong-ID guard 的 `return` → `TestAwaitingWrongCallCloseKeepsLiveQuestion` FAIL。