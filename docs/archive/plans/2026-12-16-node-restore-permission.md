# 节点状态恢复权限设计（2026-12-16）

## 问题

任务 #19 的案例：
- 进程重启时启动对账把实现节点标成 `unknown`，下游节点按跳过语义记为 `cancelled`，Run 结论是 `cancelled`
- 实际 worker **仍在运行**（输出序号从 735 涨到 1126）
- Router 无权把已取消/未知的节点改回可追踪状态
- 唯一能重建跟踪的是**重试节点**（开新尝试），但会和新 worker 重复劳动

## 现状

### 状态机设计

当前允许的转换（`task_store_workflow_runtime.go`）：

```
active(queued, running) → queued (requeue)
active(queued, running) → unknown (MarkUnknown)
cancellable(queued, running, waiting_user) → cancelled (CancelNodeRun)
```

终态状态（不可逆）：
- `success` / `fail` / `skipped`：正常终态
- `cancelled` / `unknown`：异常终态，无法恢复

### Router 权限

- `router_cancel_node`：只能从 `queued/running/waiting_user` 取消
- `router_retry_node`：只能重试失败/unknown 节点（开新 attempt）
- **无权恢复已取消/未知的节点到非终态**

## 设计目标

1. **未执行节点**：允许从 `cancelled` / `unknown` 回到 `queued` 或 `pending`
2. **实际运行中但调度器标错状态**：修改调度器侧标注，让它跟踪实际 worker
3. **启动对账修复**：重启对账标 unknown 前，检查执行侧 worker 是否仍在运行

## 实现方案

### 1. 新增状态转换

新增 `restorableNodeRunStatuses` 和 `RestoreWorkflowNodeRun` 方法：

```go
var restorableNodeRunStatuses = []string{NodeRunCancelled, NodeRunUnknown}

func (s *TaskStore) RestoreWorkflowNodeRun(ctx context.Context, n NodeRun, to string, reason string) (bool, error) {
    // 只允许从 cancelled/unknown 恢复到 queued/pending
    // 不允许从 success/fail/skipped 恢复
    return s.transitionWorkflowNodeRun(ctx, n, restorableNodeRunStatuses, to, WorkflowEventNodeRestored,
        map[string]any{"reason": reason}, true)
}
```

### 2. 新增 Router 工具 `router_restore_node`

```go
{
    Name: "router_restore_node",
    Description: "恢复已取消或未知的节点到可追踪状态（queued/pending）。",
    InputSchema: {
        "node_id": string,
        "reason": string,
        "to": string (可选，默认 "queued")
    }
}
```

保护条件：
- 节点必须是 `cancelled` 或 `unknown`
- 不能从 `success/fail/skipped` 恢复
- 恢复后需要显式 reason（审计）

### 3. 启动对账修复

在 `workflow_recovery.go` 的启动对账逻辑中：

- 标记 `unknown` 前，检查执行侧 worker 是否仍在运行
- 如果 worker 活着，不应该收敛到终态，而是保持 `running` 或标记为 `需人工确认`

### 4. 更新提示词

在 `router_prompt.md` 中新增说明：

```
router_restore_node(node_id, reason?): 恢复已取消或未知的节点到 queued 状态。
用于启动对账标错状态的情况（如进程重启时 worker 仍在运行）。恢复后节点回到
待调度状态，下次 attempt 会重新开始（不是续跑）。
```

## 风险与保护

### 风险
- 如果 worker 已在运行，恢复 `queued` 后重试会导致两个 agent 在同一 worktree 重复劳动
- 恢复终态节点可能破坏审计记录

### 保护
- 只允许恢复 `cancelled/unknown`，不允许从 `success/fail/skipped` 恢复
- 需要显式 `reason`（审计）
- 恢复 `queued` 后，下次 attempt 会重新开始（不续跑）
- 如果 worker 已在运行，需要用户知情（提示词里警告）

## 测试计划

1. 单元测试：`RestoreWorkflowNodeRun` 的状态转换边界
2. 集成测试：Router 调用 `router_restore_node` 后节点状态变化
3. 启动对账测试：worker 存活时不应标 `unknown`

## 实施步骤

1. 新增 `restorableNodeRunStatuses` 常量与 `RestoreWorkflowNodeRun` 方法
2. 新增 Router 工具 `router_restore_node` 与实现
3. 更新提示词说明
4. 添加测试
5. 启动对账逻辑修复（可选，独立提交）

## 决策点

- **恢复后的状态**：默认 `queued`，还是允许用户选择 `pending`？
- **worker 存活检查**：启动对账是否必须检查执行侧 worker？还是允许人工确认？
- **重复劳动警告**：如果 worker 仍在运行，是否强制警告用户？还是静默允许？

## 相关文件

- `server/internal/kanban/task_store_workflow_runtime.go`：状态转换方法
- `server/internal/kanban/router_supervision_tools.go`：Router 工具
- `server/internal/kanban/workflow_recovery.go`：启动对账
- `server/internal/kanban/router_prompt.md`：提示词