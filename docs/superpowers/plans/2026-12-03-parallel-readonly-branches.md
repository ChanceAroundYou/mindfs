# S2：同一轮 Run 内只读分支并发执行（默认关闭）

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VA（claimed 2026-12-03T04:57Z）

看板任务运行视图四段收口的最后一段（S1/S3/S4 已交付）。前面的 driver 一轮只推进
一个就绪节点；本段在默认关闭的开关后面，让同一前沿上的只读 Agent 分支并发执行。

## 背景

- 当前 `AdvanceWorkflowRun` 每轮取 `ready[0]` 串行执行，fork 出来的多个只读分支要
  逐个跑完，总耗时等于各分支之和。
- 并行所需的地基已经存在但未启用：run 共享会话的首次绑定有 `lockWorkflowRunSession`，
  NodeRun 收尾有 `lockWorkflowNodeFinish`，共享主树写有 app 级 `WriterGate`，
  节点终态投影的 CAS 冲突会整体重载 Run 后重试。
- 风险边界明确：写节点会改工作树，读节点可能读到写了一半的树；因此第一版只并发
  **只读** Agent 分支，写节点、条件、人工门与 loop 迭代保持原串行语义。

## 设计

- 新开关 `workflow.parallel_branches`（config.json）与 `-workflow-parallel-branches`
  （CLI），默认关闭；app 装配时调用 `Service.SetParallelBranches`。
- `parallelReadyNodes`：仅当整个就绪前沿都是 `writes_workspace=false` 的 Agent 节点时
  成批，最多 4 个；混入写节点/条件/人工门或 loop 迭代中一律回落串行。
- `runReadyNodeBatch`：每个 goroutine 持有独立的 Run 快照（NodeStates / NodeOutputs /
  SelectedRoutes 复制），并行执行 `RunWorkflowNodeAttempt`；CAS 冲突由既有投影重试
  收敛，批次结束后 driver 重载 Run 继续推进。
- 批次里只要有一个节点仍在配额挂起窗口内，整批不并发、退回串行推进，由既有 hold
  判定决定等待，避免并发批提前放行挂起节点。
- 批内节点收尾不做任务级投影：同级节点在各自快照里还是 pending，逐节点投影会在
  兄弟分支仍在跑时提前把回复结算成 failed/完成。批次落定后由 driver 用落定后的 Run
  统一投影一次；批次因节点失败退出时也在返回前补这一次投影。
- 写节点不进批次。共享主树写仍由 `WriterGate` 的 task 级锁串行，独立树合并仍由
  node writer gate 串行。
- 并发收益受会话策略约束：`session_reuse_policy` 默认 `run`，同批节点共用一条会话，
  agent 层（claude/codex）在会话级互斥，实际仍是逐轮执行；要让分支真正同时跑，节点
  需显式使用 `always_new` / `per_node`（独立 worktree 节点已自动 `always_new`）。
  开关不偷偷改会话策略——「一轮 Run 一段对话」的默认语义保持不变。

## 验收

- 开关关闭：两个只读分支串行（runner 观测到的最大并发 = 1），节点状态与任务状态不变。
- 开关打开：两个只读分支并发（最大并发 ≥ 2），每个节点恰好一条 NodeRun，最终状态全 success。
- 开关打开但前沿是写节点：仍串行（最大并发 = 1）。
- 批次里有配额挂起节点：不并发、不提前放行，退回既有串行 hold 等待。
- 一个分支失败、另一个仍在跑：回复行不得提前结算，批次落定后只结算一次。
- `go test -race ./server/internal/kanban -run 'TestParallelBranches'` 全绿。

## 非目标

- 写节点并发、同树读写并发、跨任务调度改动。
- loop 内部迭代并发。