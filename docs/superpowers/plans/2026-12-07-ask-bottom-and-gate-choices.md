# 审批/提问沉底与 worker 收尾选择转提问

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WR（claimed 2026-12-07T13:43Z）

## 背景

用户反馈（2026-12-07）两条界面问题：

2. 「很多时候审批/ask 并不沉底，还需要上下翻找，应该是先讲解再 ask，使得 ask 等在最底部，而非反过来。」
5. 「很多时候 worker 会有一些收尾选择，router 应该阅读后转成 ask/审批等。」

现状：

- 动作顺序归一层 `normalizeRouterActionOrder` 已保证同轮 `say` 在 `ask_user` 之前，并按新顺序重排 Seq；`routeApplyState.take` 让 say 先占同步占位，提问另起新行。
- 但 `ask_user` 单独成轮（没有 say）时仍会复用回合开始的占位回复，`created_at` 是回合起点；审批卡（`human_gate`）也在节点到达时创建。两者都按 `created_at` 排，会被同一回合后来的解释/状态行压在上面，用户要上下翻找。
- 提示词规则 18 只覆盖规则 17 的危险事项；worker 在回合摘录、节点 `summary`、`gate_waiting` 原因里自己列出的收尾选择，没有明确规则要求 Router 整理成提问卡。

## 不变量

1. **打开的提问卡/审批卡永远排在时间线最底部**；收口后回到正常时间序。服务端 `activityOrderBy` 与前端 `sortTaskActivities` 是同一合同。
2. 同轮「先讲解、后 ask」由动作顺序归一保证；本计划不改 Seq 合同。
3. worker 的收尾选择必须由 Router 转成 `router_ask_user`（2–4 个具体选项），不得当陈述转述，不得替用户选。

## 范围

1. `activity_store.go`：排序加第一优先级——`type IN ('question','human_gate') AND status='waiting_user'` 排最后，其次才是「已完成回复按 completed_at、其余按 created_at」。
2. `activityModel.ts`：新增 `activityPinnedToBottom`，`sortTaskActivities` 先按是否沉底分组，再按时间与传入顺序稳定排序。
3. `router_prompt.md` 规则 18：worker 收尾给出的选择（回合摘录 / 节点 `summary` / `gate_waiting` 原因）必须转成 `router_ask_user`，整理成 2–4 个具体选项；可同轮带一条 say。
4. `router_tools_specs.go`：`router_ask_user` 描述同步写明收尾备选要转成 options。

不做：改动作归一层、改提问卡生命周期、前端重排诊断/进度折叠逻辑、回填历史数据。

## 验收

- 服务端排序：早期创建、仍 `waiting_user` 的 question / human_gate 排在所有后续活动之后；收口后不再沉底。
- 前端：首拉、WS 增量、乐观合并经 `sortTaskActivities` 后与刷新同序；打开卡片最后、关闭卡片按原时间落位。
- 提示词与工具描述包含收尾选择转提问规则。
- `go test ./server/internal/kanban/`、`go vet`、`tsc --noEmit`、全量 vitest、`make check-upstream` 通过。

## 执行记录

- 服务端排序：`activityOrderBy` 第一优先级改为「`type IN ('question','human_gate') AND status='waiting_user'` 排最后」，第二优先级保留已完成回复按 `completed_at`、其余按 `created_at`，rowid 决胜。新增 `TestActivityStore_ListPinsOpenPromptsToBottom`；把 `TestActivityStore_OrdersCompletedRepliesByCompletedAt` 的现场改为已收口提问卡，继续钉住 completed_at 语义（仍打开的提问卡另有沉底用例）。
- 前端：新增 `activityPinnedToBottom`，`sortTaskActivities` 先按是否沉底分组，再按时间与传入顺序稳定排序；`activity-order-consistency.test.mjs` 两处期望改为「提问卡最后」，并新增打开 human_gate 沉底、已收口提问卡不沉底的用例。
- 提示词与工具：规则 18 增加「worker 收尾时给出的选择（回合摘录 / 节点 `summary` / `gate_waiting` 原因）必须转成 `router_ask_user`，整理成 2–4 个具体选项，不得只当陈述转述、不得替用户选」；`router_ask_user` 描述同步写明。新增 `TestRouterPromptConvertsWorkerClosingChoicesIntoAsk`。
- 未改动作归一与 Seq 合同：「先讲解再 ask」仍由 `normalizeRouterActionOrder` 与 say 先占占位保证，既有 `router_action_turn_shape_test.go` 覆盖。
- 结果：`go test ./server/internal/kanban/ -count=1` 通过（346.3s，0 失败）；`go vet ./server/internal/kanban/` 干净；`tsc --noEmit` 干净；全量 vitest 1289 passed / 1 失败（既有 `agent-docs.test.mjs`：HEAD 的 AGENTS.md 超过 8 KiB 预算，与本次无关）。
- 边界：未 push、未部署、未重启；未回填历史活动。