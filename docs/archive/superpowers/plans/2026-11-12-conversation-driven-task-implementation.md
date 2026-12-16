# 对话式任务系统实施计划

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/archive/` 作为执行与设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../../plans/README.md)，归档约定见 [docs/archive/README.md](../../README.md)，阶段概念删除后的现行模型见 [docs/migration/stages-to-conversation.md](../../../migration/stages-to-conversation.md)。
>
> 本文件是 2992 行执行流水的压缩版（压缩前版本见提交 `416370ad`）；逐步代码片段、逐条 checkbox 与重复的测试命令已删除。设计文档见 [2026-11-12-conversation-driven-task-design.md](../specs/2026-11-12-conversation-driven-task-design.md)。

**Goal:** 将任务从「阶段式」重构为「对话式」：用户发留言 → Router 自动选择 Workflow（或直连回一轮）→ 回复结果。

**Architecture:** 新增 `task_activities` 表存储对话流；增强 `workflows` 表支持元数据与自动选择；前端从阶段列表重构为对话式界面；历史阶段任务由服务启动时的一次性迁移转成 `task_activities` + 内联 `WorkflowRun`，**不保留 LegacyTaskView 兼容分支**。

**Tech Stack:** Go 后端 · TypeScript/React 前端 · SQLite · WebSocket。

## Global Constraints

- Go ≥ 1.26.5，TypeScript ≥ 5.3
- API 响应 500ms 内（Workflow 执行除外）；WS 消息 100ms 内广播
- 前端组件与后端 Go 文件均 ≤ 500 行（硬线）
- 新增表必须有索引优化查询
- 历史阶段任务必须迁移成对话 + WorkflowRun 后正常显示，不保留只读兼容视图

## Review Focus

1. 空留言提交：前端禁用发送、后端返 400。
2. 并发 Activity 创建：同任务同时提交两条留言必须串行、不丢失。
3. WorkflowRun 失败：Activity 必须更新为 `failed` + 错误信息。
4. WebSocket 断线重连：断线期间的更新重连后必须补发。
5. 历史任务无 activities：由启动迁移生成，不能空白、也不能退回 LegacyTaskView。

## 计划结构

| Phase | 任务 | 目标 |
|---|---|---|
| Phase 1 | T1–T3 Workflow Metadata | 让 Workflow 可被描述和自动选择 |
| Phase 2 | T4–T7 Activity 系统 | 建立对话式执行模型（存储 / 服务 / HTTP / WS） |
| Phase 3 | T8–T10 前端重构 | 对话式任务详情面板 |
| Phase 4 | T11 历史任务适配 | 原设计为兼容视图，实施改道为完整替换 |
| Phase 5 | T12 优化抛光 | E2E 测试与文档 |

原计划估算 12 任务 / 13 天。

## Phase 1：Workflow 元数据（交付）

- 迁移 `server/internal/kanban/migrations/005_workflow_metadata.sql`：给 `workflows` 加 `description`、`use_cases`(JSON)、`tags`(JSON)、`auto_select_enabled`。
- `WorkflowStore` 增加 `GetMeta` / `ListAvailable` / `UpdateMeta`，产出 `WorkflowMeta{Description, UseCases, Tags, AutoSelectEnabled}`。
- 新增 `workflow_recommender.go`，产出 `RecommendWorkflow(ctx, userInput) (*WorkflowRecommendation, error)`；HTTP 侧新增 `GET /api/workflows/available`（支持 `user_input`）与 `POST /api/workflows/recommend`。
- 前端 `WorkflowSelector` 组件消费上述两个端点。
- 提交：`633630f2`、`75930bbc`、`650697aa`。

## Phase 2：Activity 系统与执行模型（交付）

- 迁移 `006_task_activities.sql`：`task_activities(id, task_id, root_id, type, role, body, author, status, summary, workflow_run_id, workflow_version_id, workflow_choice, session_key, created_at, updated_at)`；`type ∈ {user_message, agent_reply, system_event}`、`role ∈ {user, agent, system}`、`status ∈ {pending, running, completed, failed, cancelled}`、`workflow_choice ∈ {empty, specified, disabled}`；索引 `(task_id, created_at)` 与 `workflow_run_id`；`task_id` 外键 `ON DELETE CASCADE`。
- 迁移 `007_workflow_runs_activity.sql`：`workflow_runs` 加 `triggered_by ∈ {user, agent_auto, scheduled}` 与 `activity_id`。
- `ActivityStore`（并发串行化、幂等）+ `ActivityService.CreateUserActivity(ctx, taskID, body, choice, versionID)`。
- HTTP：`server/internal/api/http_activities.go` 提供 `POST /api/tasks/{id}/activities`（创建留言）、`GET /api/tasks/{id}/activities`（活动流）、`GET /api/tasks/{taskId}/activities/{activityId}`（单个活动）。
- WS 事件 `task.activity.created` / `task.activity.updated`，在 WorkflowRun 节点开始/完成时广播。
- 提交：`e55aeff4`、`8b51e230`、`6d00947b`、`bef3c1ad`。

## Phase 3：前端重构（交付）

- 数据层 `web/src/services/activities.ts` 与 hooks `useTaskActivities(taskId)` / `useWorkflowRun(runId)`，按 WS 事件增量更新活动流。
- 组件（各带行数上限）：`UserMessageCard`、`ProgressView`、`AgentReplyCard`、`ActivityStream`，i18n 键落在 `task.activity.*`。
- `ActivityInput` 集成进 `TaskDetailPanel`，与 `WorkflowSelector` 组合发送留言；空输入禁用发送。
- 测试 `web/tests/activities-service.test.mjs`、`activity-stream.test.mjs`、`activity-input.test.mjs`。
- 提交：`e4736954`、`88650a9b`。

## Phase 4：历史任务适配（改道为完整替换）

2026-11-12 用户明确要求「完整替换，不做兼容层」，原设计的 `LegacyTaskView` / `Collapsible` / `legacySummary` 方案作废（`LegacyTaskView` 曾短暂落地于 `35dd8269`，随后删除）。实际做法：

- 新增 `server/internal/kanban/task_store_convert_stages.go`：`stage_runs[0]` 转成 `user_message`，其余阶段转成内联 `WorkflowRun` 的节点。
- 整行备份到 `tasks_backup_legacy_stages` / `stage_runs_backup_legacy`，原 `stage_runs` 保留；接线在 `TaskStore.migrate()`。
- `legacy_import` Run 跳过启动对账，可被用户的新 Run 替换。
- 手动脚本 `server/scripts/convert_stages_to_conversation.go` 支持 `--dry-run`（`VACUUM INTO` 快照）与显式 `--db`。
- 删除 `LegacyTaskView.tsx`、`Collapsible.tsx`、`legacySummary.ts`、`legacyTaskFlow.ts` 及对应测试与 i18n 键；`TaskDetailPanel` 不再按 `task_stages_json` 分岔。
- 提交：`bcbfa56c`。

## Phase 5：E2E 与文档（交付）

- `e2e/test_conversation_task.py`；用户文档 `docs/features/conversation-driven-tasks.md`（创建任务、发留言、Workflow 选择、进度与执行详情、历史任务、快捷键、相关接口）；CHANGELOG 增补 `/api/tasks/{id}/activities`、`/api/workflows/available` 等端点。
- 提交：`47624a53`。

## 用户拍板的关键决策

| 决策 | 裁定 |
|---|---|
| Phase 4 路线（2026-11-12） | 完整替换，不做兼容层；一次性迁移而非只读旧视图 |
| D1 | 补直连执行器 `AppContext.RunDirectActivity`：复用任务主会话跑一轮普通对话，回复写回同一 Agent 活动；`workflow_choice=disabled` 或无可用 workflow 时由 Router 直接走这条 |
| D2-A | 一条用户留言对应一条 Router 回复；节点行不进对话流，只在运行视图下钻里展示 |
| D3-B | 阶段概念彻底不存在：任务类型/API/前端/创建载荷里的阶段全部删除；`task_stages_json` / `task_type` / `current_stage_index` / `stage_runs` 只保留为冻结审计证据与一次性转换输入 |
| D4-A | 只删 `/comments` HTTP 适配层；留言统一走 `POST /api/tasks/{id}/activities` |

落地要点：

- `kanban.ActivityService` 即 Router：先落用户留言，再按 `workflow_choice` + 推荐结果选 `startWorkflowRun` 或 `startDirectAgent`。
- 直连回合与 workflow 回合共用 `runWorkflowTurn` 生命周期（pending 身份、`EndSessionTurn`、取消/超时），没有第二套裸发送路径。
- 去掉「收尾阶段」：`Service.runFinishTurn` 跑一轮固定提示词的普通对话，幂等锁 `acquireTaskFinish`，进行中状态为内存 `Finishing`。
- 卡片动作：非终态 = 收尾 / 暂停 / 继续 / 完成 / 取消；终态 = 收尾 / 删除；`canComplete = !terminal && !taskRunning`。
- 前端删除 `StageEditor`、`StageOptionsBar`、`LabelWithInfo`、`defaultTaskFlow`；看板列收敛到 `useAppKanbanColumns.ts`（四列，无阶段列）。

## 最终验证与门禁（2026-11-14）

- 迁移隔离实例：mindfs 副本 64 任务 → 128 活动 / 64 Run / 132 NodeRun；llmux 副本 15 → 30 / 15 / 30；第二次运行 `converted=0`。
- 历史 `waiting_user` 与已完成任务在真实浏览器里均渲染 `conversation-view`，新建任务同样。
- `go test ./...` 全绿（kanban / api 强制重跑通过）；`npx vitest run` 224 个测试文件通过 / 5 跳过、604 条通过 / 6 跳过（Phase 4 当时另记为 618 通过 / 6 跳过）。
- `npx tsc -b --noEmit`、`go build ./...`、`make build`、`make build-web` 通过。
- 原计划验收 7 条（创建任务发留言 / 自动推荐 Workflow / 实时进度 / 执行详情 / 历史任务显示 / 测试通过 / 文档完整）在 Phase 1–4 完成后均已覆盖。

## 已知偏差与遗留项

- Phase 4 原设计（Task 11 兼容视图）整节作废，仅作为设计历史保留。
- 计划文本里的提交 Scope 写作 `Scope: Phase N - Task M`，与仓库实际 fork 定制登记口径（`Scope: G-XX`）不同；本次改动的定制登记落在 **G-LN**（`docs/upstream-customizations.yaml`）。
- 2026-11-14 门禁时改动**尚未提交**；`make check-upstream` 当时剩余红色仅为「新文件未提交、尚未进入 baseline..HEAD delta」的预期形态，提交后归绿。
- 记录当时明确未执行、需单独授权的动作：push / deploy / ship / 重启任何 mindfs 服务。
- 本文件为压缩版，逐步流水、代码片段与逐条验证日志已删除；下方链接与 git 历史是唯一完整来源。

## 重要文件路径

- 后端：`server/internal/kanban/migrations/005_workflow_metadata.sql`、`006_task_activities.sql`、`007_workflow_runs_activity.sql`；`workflow_store.go`、`workflow_recommender.go`、`activity_service.go`、`task_store_convert_stages.go`、`server/scripts/convert_stages_to_conversation.go`；`server/internal/api/http_activities.go`、`http_routes.go`、`ws.go`。
- 前端：`web/src/services/activities.ts`、`web/src/hooks/useTaskActivities.ts`、`web/src/hooks/useWorkflowRun.ts`、`web/src/components/task/{ActivityStream,UserMessageCard,AgentReplyCard,ProgressView,ActivityInput,TaskDetailPanel}.tsx`、`useAppKanbanColumns.ts`。
- 测试：`e2e/test_conversation_task.py`、`web/tests/{activities-service,activity-stream,activity-input}.test.mjs`。
- 文档：`docs/features/conversation-driven-tasks.md`、`docs/migration/stages-to-conversation.md`、[设计文档](../specs/2026-11-12-conversation-driven-task-design.md)。

---

完整执行流水见 [docs/plans/PLAN_HISTORY.md](../../../plans/PLAN_HISTORY.md) 与 git 历史；压缩前的 2992 行完整版本保存在提交 `416370ad`（当时路径 `docs/superpowers/plans/2026-11-12-conversation-driven-task-implementation.md`，归档移动尚未提交）。