# Worker 生命周期与绑定：节点从 attempt 记录改为中心化 Worker 实体

> Scope IDs: G-WTB（claimed 2026-12-16T10:38Z）

> 背景：pc-wsl ICE QC P2 任务 #22 暴露系统性缺陷——4 次 attempt 产生 4 个活跃 Worker（claude 进程同时存活），后台诊断进程仍在跑但节点状态停在 attempt 4 waiting_user；Router 只能看到最新 attempt，不知道真实有几个 Worker 在运行，无法精准投递消息，不能给已停下的 Worker 发消息；`answer_waiting_node` 每次新建会话而非续用绑定 Worker，导致 Worker 无限增殖。

> 用户拍板：全部按默认——retry/answer 默认续用绑定 Worker；替换时未消费队列迁移；terminate 默认杀整棵进程树。

## 核心问题

1. **Attempt 不等于 Worker**：当前记录以 attempt 为中心（每次 retry/answer 新建 attempt + 新会话），但 attempt 1 在 cancelled 后仍活着并产出进展；4 个 attempt 对应 4 个活进程，节点状态与进程脱节。
2. **没有绑定约束**：节点可以同时有多个 session_key 关联的活跃会话，没有「一节点一活跃 Worker」的硬约束。
3. **投递语义残缺**：`deliver_to_active_run` 只允许活跃节点且 SessionPresent；`answer_waiting_node` 只找最新 waiting attempt 并新建会话；`router_read_session` 只读文本最后 5 段；运行期事件回合禁止 answer 工具。
4. **停止不杀进程**：节点 cancelled 只标记 attempt 状态，没有调用 `CloseSession` 或 `pool.Close` 杀进程；后台诊断子进程（独立进程组）继续运行。
5. **状态双份**：节点记录维护独立状态字段，但与 Worker 真实进程状态脱节（节点 waiting_user 但 Worker 还在产出）。

## 改动方案

### Phase 1.1: Worker 实体与数据模型

**新表：`workflow_workers`**
```sql
CREATE TABLE workflow_workers (
  id TEXT PRIMARY KEY,              -- worker_id
  task_id TEXT NOT NULL,
  node_id TEXT NOT NULL,
  attempt_id TEXT NOT NULL,         -- 关联的 workflow_node_runs.id
  session_key TEXT NOT NULL,        -- 会话 key
  agent_name TEXT NOT NULL,         -- claude/codex
  model TEXT,
  generation INT NOT NULL DEFAULT 1, -- 代际令牌（每次替换递增）
  status TEXT NOT NULL,             -- starting/running/idle/stopped/terminated
  process_id INT,                   -- 主进程 PID（可为 NULL）
  worktree_path TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  terminated_at TEXT,
  FOREIGN KEY (task_id) REFERENCES tasks(id),
  FOREIGN KEY (node_id) REFERENCES workflow_nodes(node_id),
  FOREIGN KEY (attempt_id) REFERENCES workflow_node_runs(id)
);
CREATE UNIQUE INDEX idx_workers_active ON workflow_workers(task_id, node_id) WHERE status IN ('starting','running','idle');
CREATE INDEX idx_workers_session ON workflow_workers(session_key);
```

**迁移策略**：
- 存量 `workflow_node_runs` 保留 attempt 历史与审计记录
- 新启动的节点运行同时创建 Worker 记录
- 存量 running/waiting_user 的 attempt 补写 Worker 记录（一次性迁移脚本）
- 节点状态推导从 Worker 读取（Phase 2 做）

**改动点**：
- `server/internal/kanban/task_store_workflow_runtime.go` 新增 Worker CRUD
- 创建 attempt 时同步创建 Worker（generation=1）
- 替换 Worker 时 generation+1，旧 Worker 标 terminated
- 节点状态查询改为读 Worker 绑定（过渡期双读，Phase 2 收口）

### Phase 1.2: 绑定唯一性与替换事务

**硬约束**：一节点最多一个活跃 Worker（status IN starting/running/idle），SQLite 唯一索引保证。

**替换流程**（`ReplaceWorker`）：
1. 旧 Worker 状态 → `stopping`，中断当前回合（`CancelSessionTurn`）
2. 终止进程树（`TerminateWorkerProcessTree`，见 1.3）
3. 验证进程已死（轮询 PID，5s 超时）
4. 旧 Worker → `terminated`，清空 `process_id`
5. 迁移未消费队列消息到新 Worker（见 1.4）
6. 创建新 Worker（generation+1），绑定新会话
7. 旧 attempt 保留，新 attempt 引用新 Worker

**事务边界**：步骤 1-6 在单事务内完成；失败回滚，旧 Worker 保持原状。

**改动点**：
- `server/internal/kanban/workflow_worker_lifecycle.go` 新增 `ReplaceWorker`
- 调用点：`AnswerWaitingWorkflowNode`（改为复用而非新建）、retry 逻辑
- `retry_node` / `skip_node` / `restore_node` 改为走替换流程

### Phase 1.3: 进程树终止

**问题**：#22 实测 attempt 1 的 `zsh` → `python` 诊断子进程是独立 session/进程组，杀主进程 `claude` 不够。

**方案**：
- 启动 Worker 时记录进程组 ID（pgid）
- `TerminateWorkerProcessTree`：`kill -TERM -<pgid>` 杀整组，等待 5s，`kill -KILL -<pgid>` 兜底
- 轮询 `/proc/<pgid>/` 确认清理完成

**改动点**：
- `server/internal/agent/pool_open.go` 新增 `KillAgentProcessGroup`
- `server/internal/kanban/workflow_worker_lifecycle.go` 调用
- 记录 pgid 到 Worker 表（`process_pgid` 字段）

**限制**：
- Windows 边控端不适用 Unix 进程组，改用 Windows Job Object（Phase 3 补）
- 后台 daemon 进程可能脱离进程组，需在 Worker 启动时用 `setsid` 约束

### Phase 1.4: 队列持久化与迁移

**问题**：StreamHub 队列是内存态，Worker 替换后消息丢失。

**方案**：
- 新建 `workflow_worker_queue` 表持久化队列
```sql
CREATE TABLE workflow_worker_queue (
  id TEXT PRIMARY KEY,              -- 幂等消息 ID
  worker_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  body TEXT NOT NULL,
  mode TEXT NOT NULL,               -- queue/steer/interrupt
  status TEXT NOT NULL,             -- queued/consumed/failed
  created_at TEXT NOT NULL,
  consumed_at TEXT,
  FOREIGN KEY (worker_id) REFERENCES workflow_workers(id)
);
```
- `EnqueueSessionMessage` 改为写库 + 广播 StreamHub
- 替换 Worker 时查询旧 Worker `status='queued'` 消息，迁移到新 Worker（更新 `worker_id`）
- `steer` 消息绑定旧回合，不迁移；`queue`/`interrupt` 消息迁移并标来源

**改动点**：
- `server/internal/kanban/workflow_worker_queue.go` 新增队列 CRUD
- `server/internal/api/stream_hub_queue.go` 改为双写（库 + 内存）
- `server/internal/kanban/workflow_worker_lifecycle.go` 替换时迁移队列

### Phase 1.5: Router 工具面改造

**新工具**：
- `list_workers(task_id, include_history=false)`：列出活跃 Worker 与历史（terminated）
- `inspect_worker(worker_id, view=summary|transcript|tools|processes|queue|workspace)`：Worker 现场
- `send_to_worker(worker_id, body, mode=queue|steer|interrupt)`：投递消息（替代 `deliver_to_active_run`）
- `stop_worker(worker_id, mode=interrupt_turn|pause|terminate)`：停止 Worker
- `start_worker(worker_id)` / `resume_worker(worker_id)`：启动/恢复
- `replace_worker(node_id, reason)`：替换绑定 Worker（内部事务）

**改动点**：
- `server/internal/kanban/router_tools_worker.go` 新增工具
- 移除 `deliver_to_active_run`、`answer_waiting_node` 的人工阻断（改为路由到 Worker 工具）
- 运行期事件回合允许 Worker 控制工具（去掉白名单限制）

**工具描述**：
- `send_to_worker`：投递消息到 Worker；`queue` 模式在回合边界消费，`steer` 在回合中注入（需 Agent 支持），`interrupt` 先取消当前回合再投递
- `stop_worker`：`interrupt_turn` 只停当前回合保留 Worker，`pause` 暂停接受新消息，`terminate` 杀进程树并释放资源
- `replace_worker`：停旧 Worker → 验证已死 → 解绑 → 建新 Worker → 迁移队列

**审计**：所有工具调用记录到 `router_decisions`，带 Worker ID、消息 ID、模式、结果。

### Phase 1.6: 状态推导基础（为 Phase 2 铺路）

**过渡期**：节点状态字段保留但改为从 Worker 读取：
- `workflow_node_runs.status` 改为查询视图（SELECT 时 JOIN `workflow_workers` 计算）
- 写入时仍更新 `workflow_node_runs`（兼容存量代码）
- Router 决策改为读 Worker 状态

**改动点**：
- `server/internal/kanban/task_store_workflow_runtime.go` 查询接口改为双读
- Router brief 生成改为从 Worker 读取状态

## 测试策略

### 单元测试
- `TestWorkerBindingUniquePerNode`：一个节点只能有一个活跃 Worker
- `TestReplaceWorkerTransaction`：替换流程原子性（失败回滚）
- `TestTerminateWorkerProcessTree`：杀进程树验证（mock 进程）
- `TestWorkerQueueMigration`：队列迁移完整性

### 集成测试
- `TestAnswerWaitingNodeReusesWorker`：answer 复用绑定 Worker 而非新建
- `TestRetryNodeReplacesWorker`：retry 走替换流程
- `TestWorkerProcessOutlivesNodeStatus`：#22 场景重现（attempt 1 cancelled 后 Worker 仍活着）

### e2e 场景
- 多 attempt 场景：验证只有 1 个活跃 Worker
- 替换场景：验证旧进程被杀、队列迁移
- 后台子进程：验证诊断脚本被清理

## 实施顺序

1. **Phase 1.1** Worker 实体与迁移（1 天）
2. **Phase 1.2** 绑定唯一性与替换事务（1 天）
3. **Phase 1.3** 进程树终止（半天）
4. **Phase 1.4** 队列持久化与迁移（半天）
5. **Phase 1.5** Router 工具面（1 天）
6. **Phase 1.6** 状态推导过渡（半天）
7. **集成测试与验收**（半天）

总计约 4.5 天。

## 风险清单

1. **进程树终止**：Windows 边控端不适用 Unix 进程组，需 Windows Job Object；后台 daemon 可能脱离进程组
2. **队列迁移**：`steer` 消息绑定旧回合无法迁移，可能丢失用户插队意图
3. **状态双读**：过渡期节点状态与 Worker 状态可能短暂不一致（迁移窗口）
4. **存量迁移**：一次性补写 Worker 记录可能漏掉历史 attempt（可接受，历史记录保留审计）

## 待裁决

1. **steer 消息迁移**：是否保留旧 Worker 的 steer 队列让新 Worker 继承？建议：不继承，`steer` 绑定旧回合语义已失效。
2. **后台 daemon 清理**：是否需要额外机制（如进程树监控）防止脱离？建议：Phase 1 先做进程组终止，Phase 3 补 Windows Job Object 与 daemon 监控。
3. **状态双读过渡期长度**：多久后移除 `workflow_node_runs.status` 直读？建议：Phase 2 完成后移除，预计 2 周内收口。