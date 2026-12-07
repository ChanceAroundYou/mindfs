# 重启恢复写入证据与证据门的显式声明

> Scope IDs: G-WT（claimed 2026-12-07T17:28Z）

## 背景

批次 5 处理两处「拿不准就当事故」的保守策略，它们在真实使用里各自造成过用户可见的坏结果：

1. **重启恢复一律 unknown**：进程重启时，凡是有会话绑定的 running NodeRun 且探针不能证明可恢复，
   就标 `startup_ambiguous_side_effect`、任务置 `waiting_user`。但最常见的情形是会话文件根本不存在
   （还没发出 turn 或会话被清理），工作区也没有任何新写入 —— 此时没有任何副作用需要防重放，
   任务却被挂起等用户处理。
2. **证据门把默认值当承诺**：`writes_workspace` 缺省 true，用于让漏写参数的图也不会并发写同一棵树。
   但输出修复轮把「`done` + 本轮零写操作」当成矛盾，把节点降级为 `blocked`。只读节点和
   「读多写少」的节点因此被误伤，用户看到的是节点明明完成了却被判失败。

## 不变量

1. 未确认的副作用**永不自动重放**。唯一例外要同时满足：探针明确说会话不存在，且工作区自
   `StartedAt` 之后没有任何文件修改（跳过 `.git`）。任一条件不确定（探针缺失、扫描失败、
   路径无法解析、`StartedAt` 为零）都保持 `unknown`。
2. 探针说会话存在但不可恢复（found && !resumable）**不进入新分支**：重排只会在同一会话上
   反复失败，继续按 `startup_ambiguous_side_effect` 交用户处理。
3. 证据门只在节点**显式**声明 `writes_workspace=true` 时要求写证据。缺省为 true 只控制
   writer gate 的互斥，不构成「本轮必须写文件」的承诺。显式声明的节点零写仍然 `blocked`。

## 改动

### 1. 写入证据扫描：`workflow_recovery_write_evidence.go`（新文件）

```go
// (wrote, known)：known=false 表示无法判断，调用方必须按「有副作用」处理。
func (s *Service) nodeRunWorkspaceWritesSinceStart(ctx context.Context, store *TaskStore, taskID string, nr NodeRun) (wrote, known bool)
```

- 目录解析顺序：`nr.WorktreePath` → `task.WorktreePath` → 该 root 的 `Path`。
- `nr.StartedAt` 为零、目录解析失败、`WalkDir` 出错 → `known=false`。
- 跳过任何名为 `.git` 的目录/文件；其余文件 `ModTime.After(StartedAt)` 即写入证据，
  命中即提前结束遍历。

### 2. 恢复分类：`workflow_recovery.go`

在 `nr.Status == NodeRunRunning && probe != nil` 分支里，`found=false` 且扫描给出
`known && !wrote` 时新增 reason `startup_no_write_evidence`，走既有 `RequeueWorkflowNodeRun`
（会重置投影并唤醒 driver）。其余组合保持原行为。

### 3. 显式声明：`service_workspace_gate.go`

`WorkflowNodeWorkspace` 增加 `Declared bool`：仅当 `node.Params["writes_workspace"]` 是 bool 时为 true。

### 4. 证据门：`server/internal/api/workflow_output_repair.go`

`envelopeConsistentWithFacts` 在 `!ws.Declared` 时直接视为相容（不因零写降级）。
`reconcileWorkflowNodeEnvelope` 在「done + 默认 true + 零写」时打一条可操作提示：
节点若要写文件应显式声明 `writes_workspace=true`，否则按只读完成处理。

## 测试

- `workflow_recovery_write_evidence_test.go`：
  - 会话不存在 + 工作区自 StartedAt 后无写入 → 重排，事件 reason `startup_no_write_evidence`，任务不被置 `waiting_user`。
  - 会话不存在 + 有写入 → 仍 `unknown` + `waiting_user`。
  - 会话存在但不可恢复 + 无写入 → 仍 `unknown`（新分支不覆盖）。
  - `StartedAt` 为零 → 仍 `unknown`。
- `workflow_output_repair_test.go`：补充
  - 未声明 + 零写 + done → 相容，保留 done。
  - 显式 true + 零写 + done → 不相容（保持现有 blocked 语义）。
  - 显式 true + 有写 → 相容。
  - 提示日志在未声明零写时出现一次。

## 登记与提交

`docs/upstream-customizations.yaml` 新组记 `workflow_recovery.go`、`workflow_recovery_write_evidence.go`、
`service_workspace_gate.go`、`workflow_output_repair.go` 与本计划；锚点写新 reason、`Declared`、
`nodeRunWorkspaceWritesSinceStart`。刷新 plans 索引后按 pathspec 提交，提交信息带 `Scope: G-XX`。

## 执行记录

（2026-12-08，branch `main` 工作区）

- 扫描器 `nodeRunWorkspaceWritesSinceStart`：目录按节点树 → 任务树 → root 解析；`StartedAt` 为零、
  路径解析失败或遍历出错都回 `known=false`，调用方按「可能有副作用」处理；`.git` 内容不计。
  单元测试覆盖无写入、started 之后写入、`.git` 忽略、StartedAt 为零。
- 恢复分类：`probe.Probe` 回 `found=false` 且扫描 `known && !wrote` 时 reason 用
  `startup_no_write_evidence`，走既有 `RequeueWorkflowNodeRun`；`found=true,resumable=false`
  维持 `startup_ambiguous_side_effect`。集成测试钉住「无写入 → 重排且不置 waiting_user」与
  「有写入 → 仍 needs_user」。
- 证据门：`WorkflowNodeWorkspace.Declared` 仅在 params 有 bool 时为 true；
  `envelopeConsistentWithFacts` 对未声明节点直接放行；`reconcileWorkflowNodeEnvelope` 在
  「done + 缺省 true + 零写」时打提示，说明显式声明 `writes_workspace=true` 或检查执行者。
  表驱动测试覆盖显式 true/false/缺省、有写/零写、blocked/silent；集成测试钉住未声明节点保留 done
  且日志含 `writes_workspace`。
- 验证：`go test ./server/internal/kanban/ -count=1` 全绿（331s）；`go test ./server/internal/api/`
  除既有 `server/app/workspace.go: 506 > 500` 行数棘轮外全绿（该文件本次未触碰）。

## 边界

不 push、不部署、不重启任何服务；不改变 `writes_workspace` 缺省值与 writer gate 的互斥语义；
不扫描 agent 转录来推断写操作，只认文件系统证据。