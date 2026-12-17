---
> Scope IDs: G-WTM（claimed 2026-12-17T01:29Z）

# Router 工具对象分层与直连 Workflow 统一

> **状态（2026-12-18 补注）**：本计划的部分条款已被
> `docs/superpowers/plans/2026-12-17-workflow-runflow-router-redesign.md` 取代并落地：
> 兼容 alias 机制已整体删除（工具面重建为 canonical registry，task/workflow/runflow/node/user
> 五对象）；**系统不保留 direct fallback**——directExecutor、`retry_direct`、
> `settle_direct_reply` 与 legacy direct supervision 已全部删除，直连回合与「不用
> workflow」一律经内置单节点 Workflow 执行。下文提及 alias 兼容与 legacy direct 的
> 段落均为历史记录，不再代表当前行为。

## 目标

按真实对象层 task → workflow → node（包含该节点会话/进程）→ user 整理 Router 工具。Worktree 作为资源操作组，不虚构 worker 独立实体。普通直连消息改由单节点临时 Workflow 执行，保留会话连续性和旧 direct 事件兼容。

## 变更边界

- 以工具 metadata 单一来源驱动稳定注册顺序、prompt 分组和一致性测试。
- 新工具名成为主名；旧工具名保留兼容 alias，映射到同一个 RouterAction，不可双执行。
- `retry_node`、`resume_run`、`restore_node` 的语义明确区分：新 attempt、唤醒现有 Run、把终态行改回 queued。
- 默认直连不再执行独立 direct 回合；构造单 agent 节点 graph，通过现有 Run 参数校验/持久化/driver 路径执行，并默认继续最近任务会话。显式关闭 workflow 与无可用 workflow 的 fallback 暂留 legacy direct。
- 旧 direct supervision 在兼容期继续处理历史 direct 活动；新单节点 Workflow 使用 Node/Workflow supervision。
- 不引入 worker_id 生命周期表或工具；Worktree 维持资源组，暂不开放创建/打开工具。

## 验收

- 新旧工具名在注册表中不冲突，alias 与主名调用不能形成两次执行。
- 每个工具都在 metadata 中恰有一个对象分类；prompt 注册工具列表与 metadata 一致。
- Node 状态动作矩阵覆盖动作暴露与 validator：retry/resume/restore 语义各自断言。
- 默认消息落一个 WorkflowRun + 一个 Agent NodeRun，续用最近会话；重复派发幂等；direct fallback 与历史 direct supervision 保持兼容。
- `go test ./server/internal/kanban ./server/internal/api`、`go test ./server/...`、`make check-upstream` 通过。

## 风险

工具改名影响 SDK 工具名缓存，兼容 alias 暂留；默认直连转 Workflow 改变事件与 completion/supervision 身份，需独立契约测试；本计划不部署、不推送。

## 执行任务

### Task 1: 工具 metadata、稳定分组与 surface 一致性

**目标**：为每个 Router 工具建立唯一对象层、可变性和权限元数据；由同一注册表驱动稳定注册顺序、prompt 分组和 surface 测试。不改变调用行为。

**步骤（RED → GREEN）**：
1. 在 `router_agent_types.go` 增加 metadata 类型；先写测试，断言所有主工具恰有一个对象层且 metadata 完整。
2. 将 `tools()` 与 `supervisionTools()` 接入 metadata；先运行测试确认旧注册表不能满足断言，再做最小实现。
3. 按 Task/Workflow/Node/User/Worktree 生成 prompt 分组，并增加 prompt 名称与注册表一致性测试。
4. 运行 `go test ./server/internal/kanban ./server/internal/api`。

**验收**：每个工具 metadata 唯一完整，prompt 不漏工具、不展示未知工具，既有 handler 行为测试通过。

**提交**：`refactor(kanban): group router tools by object metadata`，正文包含 `Scope: G-WTM`。

### Task 2: 兼容重命名与 Node 动作语义

**目标**：新名称成为主展示名，旧名称作为短期 alias，alias 与主名只解析到一个 action kind；明确 retry/resume/restore 语义并覆盖状态矩阵。

**步骤（RED → GREEN）**：
1. 先写新旧名称解析、单 action dispatch 和冲突拒绝测试，确认当前实现缺少新名或 alias 语义。
2. 实现 `start_workflow`、`resume_workflow`、`patch_workflow`、`inspect_workflow(_graph)`、`read_node_session`、`message_user`、`stay_silent` 及旧名 alias。
3. 将 prompt 与 metadata 切换到新主名；`cancel_run` 标记 deprecated，不立即删除。
4. 增加 retry 新 attempt、resume 唤醒现有 workflow、restore 重新排队的行为测试。
5. 运行 `go test ./server/internal/kanban ./server/internal/api` 与相关全量 server 测试。

**验收**：新旧名均只产生一次 action；旧会话可解析；Node 状态矩阵和 prompt 语义测试通过。

**提交**：`refactor(kanban): add compatible router tool names`，正文包含 `Scope: G-WTM`。

### Task 3: 权限 metadata 接线

**目标**：让对象范围、状态、回合类型和破坏性操作限制使用统一 metadata，并保持现有更严格的 validator。

**步骤（RED → GREEN）**：
1. 先写跨 task/root、非法 node 状态、缺少 supervision、破坏性 worktree/task 操作的拒绝测试并观察失败。
2. 将 metadata 接到注册校验和 action gate，返回对象/状态/回合维度的明确错误。
3. 运行 Router supervision、turn gate 和权限相关测试，再运行 `go test ./server/...`。

**验收**：每个拒绝路径有稳定原因；合法 Node 会话读写、打断、恢复和收口仍可执行。

**提交**：`refactor(kanban): enforce router object permissions`，正文包含 `Scope: G-WTM`。

### Task 4: 默认直连迁移为单节点 Workflow

**目标**：普通直连消息默认落一个真实 WorkflowRun 和一个 Agent NodeRun，默认继续最近节点会话；显式关闭 workflow 与不可推荐 fallback 保留 legacy direct 兼容。

**步骤（RED → GREEN）**：
1. 先写默认消息创建单节点 workflow、会话继续、重复派发幂等、失败/取消恢复和旧 direct fallback 契约测试，确认当前默认路径走 direct executor。
2. 实现单节点 workflow 构造器，复用 `persistWorkflowRun` 的 graph/参数校验和 driver 路径。
3. 迁移默认 supervision 到 Workflow/Node，保留旧 direct 事件适配和 `retry_direct`/`settle_direct_reply` 兼容入口。
4. 验证 completion、cancel、unknown/restore 和 Router 收口不重复创建 Run。
5. 运行 `go test ./server/internal/kanban ./server/internal/api`、`go test ./server/...` 与 `make check-upstream`。

**验收**：默认直连行为具备 Workflow/Node 身份和会话连续性；legacy direct 场景仍通过。

**提交**：`refactor(kanban): route direct turns through single-node workflows`，正文包含 `Scope: G-WTM`。

### Task 5: 全分支门禁与独立审查

**目标**：验证工具 surface、后端全量测试和 upstream customization 登记，并记录独立审查结果。

**步骤**：
1. 运行 `go test ./server/...`、必要的 CLI surface 测试和 `make check-upstream`。
2. 生成本计划 review package，按计划风险审查 alias 双执行、权限越界、session continuation、direct fallback 和重放幂等。
3. Critical/Important 发现按 TDD 修复；Minor 记录到 ledger。

**验收**：所有任务 ledger 完成；工作树只含本计划改动；不部署、不推送。
