---
> Scope IDs: G-WTL（claimed 2026-12-17T01:11Z）

# Router 工具对象分层与直连 Workflow 统一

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
