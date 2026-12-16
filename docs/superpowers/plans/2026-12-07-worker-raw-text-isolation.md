# worker 原文与任务流彻底隔离

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WP（claimed 2026-12-07T12:17Z）

## 背景

用户反馈（2026-12-07，问题 1）：「直接把会话结果丢进 task，又紧跟总结，应该严禁把任何会话的结果丢进 task 流，即使直连，必须通过 router 转述。」

现状有两条泄漏路径：

1. 直连回合把 worker 回复原文写进 `activity.body`；完成态前端取 `summary || body`，原文直接上屏。
2. 工作流结算把最后一个成功节点的原始输出写进 `activity.summary` + `task.result_summary`；Router 的 `purpose=summary` 发言接管同一行时只写 body、不清 summary，导致 Router 的转述被旧原文遮住。

用户拍板：只显示转述摘要；回合未结束由 Router 读会话简报进度；有内容但摘要失败就结构化报错；只隔离新写入。

## 不变量

`agent_reply` 活动的 `body` 永不含 worker 原文；`summary` 是转述（工作流 = Router summary 发言；直连 = 压缩器输出；都没有 = 结构化兜底）。原文只留在会话转录。

## 范围

1. `turn_summary.go`：删除从 worker text 取「最后进展」的 `deterministicTurnSummary`，新增 `relayPendingSummary` / `relayFailedSummary`（只含固定文案 + 用户诉求）。
2. `activity_service_turns.go`：直连完成写兜底 summary、清空 body、原文只作为压缩器输入。
3. `service_activities.go`：工作流结算写兜底，节点原文只作为压缩输入；Router 已转述时只改状态不覆盖。
4. `service_activities_summary.go`：去掉 `taskOnly` 与 240 字门槛；identity 仅对直连短回复开放；压缩失败用 CAS 写结构化报错。
5. `activity_route_say.go` + `activity_store.go`：Router summary 发言清空旧 summary，让正文生效。
6. `router_prompt.md`：`direct_stalled` / `turn_stalled` 允许读会话并简报实际进度。

不做：回填历史活动、前端展示逻辑改动、失败/取消分支口径调整。

## 验收

- `go test ./server/internal/kanban/ -count=1` 通过。
- 直连测试：完成行 body 为空、summary 为转述；压缩失败/缺失时 summary 为结构化文案；raw marker 不出现在活动行与任务行。
- 工作流测试：结算写兜底而非节点原文；Router summary 发言清空旧 summary；settle 不覆盖 Router 正文。
- `go vet ./server/internal/kanban/` 干净；`make check-upstream` 通过。

## 执行记录

- 生产代码：直连成功分支不再写 body，落结构化占位并由压缩器 CAS 接管；工作流结算 completed 写占位 / 压缩结果，遇到 `Purpose=summary` 的行只推进状态；`applyRouteSay` 对 `purpose=summary` 清空旧 summary；删除 `deterministicTurnSummary` 及「最后进展」泄漏行。
- 兜底：`relayPendingSummary` / `relayFailedSummary` 只由固定文案与用户诉求组成；压缩失败（报错 / 空 / 超长 / 原样回显）用 CAS 换成失败提示；直连 ≤200 字的原样返回视为转述。
- 提示词：规则 12 允许 `direct_stalled` / `turn_stalled` 用 `router_read_session` 读会话并 1–2 句简报进度，仍不得宣告失败。
- 测试：新增 `activity_worker_raw_isolation_test.go`（Router 清旧 summary、settle 不覆盖 Router 正文、无转述时只落提示）；重写直连摘要组；同步更新 10 处既有断言以匹配「只显示转述」。
- 结果：`go test ./server/internal/kanban/ -count=1`、`go vet ./server/internal/kanban/`、`tsc --noEmit` 通过；`go test ./server/... -count=1` 仅剩 1 条既有失败（`server/app/workspace.go` 506 行 > 500，HEAD 自 `71225faf` 起已超线，与本次无关）。前端全量 vitest 同样仅 1 条既有失败（`web/tests/agent-docs.test.mjs`：HEAD 的 AGENTS.md 8438 B 超过 8 KiB 预算，来自 `2ee860f2`，与本次无关）。
- 边界：未 push、未部署、未重启；历史活动不回填。