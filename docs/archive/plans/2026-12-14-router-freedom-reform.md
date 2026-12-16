# Workflow/Router 自由度改造 — 监督门槛 / 并行默认 / 发布审批残留

> Scope IDs: G-YX / G-YY / G-YZ（claimed 2026-12-13T16:56Z）

任务：task_0f95766283102081（看板 #200「Workflow Router 自由度改造」）。
本计划只覆盖 Luna 负责的三项；第 1–5 项（结构化上下文宽松降级、移除
previous_output、节点默认独立会话、workspace 运行时锁串行化、patch_run
自动事件回合放开）由 Terra 负责，不在本文范围。

## 范围

1. 移除监管 retry_node / resume_run / retry_direct 的 UserRequested 与
   Replying 确认门槛；失败分级只作观测事实。每节点重试预算、按 Run /
   每小时动作预算、取消类一致性保护（human_gate、单一取消、混合取消）保留。
2. 只读节点并行默认开启：`workflow-parallel-branches` 缺省从关改开，
   显式 flag / `config.json workflow.parallel_branches` 仍可关。
3. 清理发布审批（publish proposals）活跃 surface：移除创建/确认端点与
   死代码写入路径；保留历史读取（list 端点、workflows.json 解析）。

## 约束

- 严格 TDD：每项先写失败测试看 RED，再实现 GREEN，按逻辑单元提交（不 push）。
- 不改 Terra 的 context/workspace/session 文件。

## Scope 组号

由 `scripts/scope-id claim` 分配，见提交尾注。