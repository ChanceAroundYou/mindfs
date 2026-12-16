# 工作流节点状态收窄：running/unknown 只留调度语义，显示态由会话真实状态派生

> Scope IDs: G-WSZ（claimed 2026-12-16T09:04Z）

> 背景：pc-wsl 风电任务 #97/#92 节点显示「运行中」但 worker 会话从未创建（Begin 后 prepare 卡死、无超时、无巡检、SQLITE_BUSY 饿死对账循环）。用户裁定「全按建议」：1a 自动重排(2 次后判死)、2a 只记事件不回写、3a 退避降频、4a 存 park 标记。

## 现状问题

1. **running 状态歧义**：节点状态 `running` 只表示"正在启动或正在运行"，但 worker 会话可能从未创建、已创建但无输出、或已停止。UI 显示"运行中"误导用户。
2. **unknown 状态模糊**：`unknown` 只用于"状态不确定"，但用户和 Router 无法区分"启动失败"、"会话已死"、"对账超时"。
3. **账本与真实状态分叉**：节点状态字段维护独立值，但与 Worker 真实进程状态脱节（#22 实测：节点 waiting_user 但 Worker 仍在产出）。
4. **无超时看门狗**：Begin 后卡死无超时，对账循环 SQLITE_BUSY 空转，无巡检收口。
5. **park 标记不持久**：waiting_user 的等待决定未存账本，驱动重启后丢失。

## 实现方案

### 改动 1: 绑定超时看门狗（1a）

**规则**：`running` + 无 `session_key` + 超过预算 → 判死或自动重排。

**实现**：
- 新增 `node_binding_budget` 常量（默认 30s）
- 巡检循环（`router_probe`）检查 `running` 节点：
  - 无 `session_key` 且超过预算 → 标记 `fail`（reason: `binding_timeout`）
  - 或触发 `auto_requeue`（最多重试 2 次，超过后判死）
- 退避策略：遇 SQLITE_BUSY 时指数退避（1s → 2s → 4s），不空转

**改动点**：
- `server/internal/kanban/workflow_recovery_probe.go` 新增绑定超时检查
- `server/internal/kanban/workflow_node_admin.go` 新增 `auto_requeue` 逻辑

### 改动 2: 显示派生（从 Worker 状态推导）

**规则**：`running` 但有会话时，UI/巡检以 Worker 真实状态为准；账本不存第二份会分叉的值。

**实现**：
- 节点状态查询改为从 `workflow_workers` 表读取（Phase 1.1 已建表）
- UI 显示时：
  - Worker `running` → 显示"运行中"
  - Worker `idle` + 有队列消息 → 显示"等待消息"
  - Worker `stopped` → 显示"已停止"
  - Worker `terminated` → 显示"已结束"
- 账本 `workflow_node_runs.status` 保留但改为**只记录调度意图**（pending/queued/running/waiting_user/success/fail/cancelled），不记录真实运行态

**改动点**：
- `server/internal/kanban/task_store_workflow_runtime.go` 查询接口改为双读（过渡期）
- `web/src` UI 组件改为从 Worker 状态读取

### 改动 3: 收窄 unknown 语义（只留启动时模糊态）

**规则**：`unknown` 仅用于"启动时无法判断是否成功创建会话"，必须带 `reason`。

**实现**：
- 新增 `node_unknown_reason` 字段：
  - `session_create_failed`：会话创建失败
  - `session_dead`：会话已死（进程不存在）
  - `probe_timeout`：对账超时
  - `db_busy_timeout`：数据库忙超时
- Router 决策时根据 reason 选择动作：
  - `session_create_failed` → 重试或改模型档
  - `session_dead` → 标记 fail 并触发重排
  - `probe_timeout` → 延长预算后重查
  - `db_busy_timeout` → 退避后重查

**改动点**：
- `server/internal/kanban/workflow_node_status.go` 新增 reason 字段
- `server/internal/kanban/router_tools_node_admin.go` Router 工具改为读 reason

### 改动 4: SQLITE_BUSY 退避降频（3a）

**规则**：对账/巡检路径遇锁退避，不空转。

**实现**：
- 新增 `backoff_policy` 配置：
  - 初始退避 1s
  - 指数退避：每次 ×2
  - 最大退避 30s
- 遇 `SQLITE_BUSY` 时：
  - 记录 `last_backoff_at` 与 `backoff_count`
  - 下次巡检延迟 `backoff_count` 秒后执行
  - 成功后重置 `backoff_count=0`

**改动点**：
- `server/internal/kanban/workflow_recovery_probe.go` 新增退避逻辑
- `server/internal/kanban/task_store_probe_state.go` 新增退避状态字段

### 改动 5: park 标记入库（4a）

**规则**：`waiting_user(question)` 的等待决定存账本，驱动重启可恢复。

**实现**：
- 新增 `workflow_node_parks` 表：
  ```sql
  CREATE TABLE workflow_node_parks (
    node_run_id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL,
    question TEXT NOT NULL,
    answered BOOLEAN NOT NULL DEFAULT FALSE,
    answer TEXT,
    parked_at TEXT NOT NULL,
    answered_at TEXT,
    FOREIGN KEY (node_run_id) REFERENCES workflow_node_runs(id)
  );
  ```
- `waiting_user` 状态时写入 park 记录
- 驱动重启时查询 park 表恢复等待状态
- Router 答复时更新 park 记录（`answered=true`）

**改动点**：
- `server/internal/kanban/schema.go` 新增 park 表 DDL
- `server/internal/kanban/workflow_node_admin.go` 新增 park 管理
- `server/internal/kanban/workflow_recovery.go` 重启时恢复 park

## 测试策略

### 单元测试
- `TestNodeBindingTimeout`：running + 无 session + 超时 → fail 或重排
- `TestUnknownReasonRequired`：unknown 必须带 reason
- `TestBackoffPolicy`：SQLITE_BUSY 时退避递增
- `TestParkPersistence`：waiting_user 存 park，重启恢复

### 集成测试
- `TestNodeStatusDerivedFromWorker`：节点状态从 Worker 推导
- `TestAutoRequeueMaxRetries`：自动重排最多 2 次
- `TestParkRecoveryOnRestart`：重启后 park 恢复

## 实施顺序

1. **改动 1**：绑定超时看门狗（半天）
2. **改动 5**：park 标记入库（半天）
3. **改动 3**：收窄 unknown 语义（半天）
4. **改动 4**：SQLITE_BUSY 退避（半天）
5. **改动 2**：显示派生（1 天，依赖 Phase 1.1 Worker 表）

总计约 3.5 天。

## 风险清单

1. **显示派生依赖 Phase 1.1**：节点状态推导需要 Worker 表，必须在 Phase 1.1 完成后做
2. **park 表迁移**：存量 waiting_user 节点需要补写 park 记录（一次性迁移）
3. **退避策略冲突**：多个巡检循环可能同时退避，需要共享退避状态

## 待裁决

1. **绑定预算默认值**：30s 是否合适？建议：30s，可配置（`node_binding_budget_seconds`）
2. **自动重排上限**：2 次是否合适？建议：2 次，超过后判死
3. **退避最大值**：30s 是否合适？建议：30s，指数退避不超过 30s
4. **park 表迁移策略**：是否补写存量 waiting_user？建议：是，一次性迁移