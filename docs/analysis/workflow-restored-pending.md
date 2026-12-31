# #323 工作流恢复后节点停在 pending

## 结论与操作边界

基线 `28530643ba17abc03f34962eb075498441b374c4` 的自动巡检会使在途回调失效，还可能让重启对账重发同一工作。隔离库复现了这两条路径。#321 的 loop 第 6 代和 #322 的 docs 第 2 代来自卡片描述，未读取两张真实卡的账本，不能据此判定现场是哪条路径。

没有能从普通 pending 和 `turn_settled` 安全补签成功的操作。先按当前任务、绑定 Run、节点行（含循环路径和迭代）、执行代次、会话和绑定版本逐项核对，再按以下条件处理。

- 原 driver 仍在执行时，等原 runner 返回结构化结果。新版本保留原代次。若启动对账刚把同一执行停成待核实，只有原调用链能在当前任务仍 running、未归档、无停止决定和未决提问或审批时接回收尾权。成功按图推进，问题进入 PendingAsk，审批等待明确决定，整卡保留验收。
- 进程已退出时，独立节点工作树已有同节点同代 `node_agent_done` 且行仍 running，原有启动对账可续合并收尾。仅在能够核实绑定、没有停止或待决操作时适用。任务隔离树与节点独立树是两种归属，不能根据任务建树推定节点有该事件。
- 旧版自动恢复已经升代时，不能把上一代结果套到新一代。启动对账和巡检识别旧版写入的固定原因与空起止字段，隔离为 `pending / recovery_required`，输出原因 `legacy_auto_restore_original_result_unknown`。固定原因只用于阻止重发。此路径不强制更改任务头，仍可能显示 running。缺少可靠原结果时需负责人核对先前操作记录与副作用，旧 resume 结果未知时保持待核实。只有确认允许重新执行并满足原审批、暂停、停止和待答约束后，才可走既有显式重试流程。
- `RestoreWorkflowNodeForRouter` 只接受取消或待核实行，恢复会换代。校正投影只能对齐已有行，不能生成缺失结果。不能靠强制唤醒、owner_repair、改状态或重复 resume 代替原回调。

## 复现与根因

在 `server/internal/kanban` 用 `newRuntimeHarness` 创建临时 SQLite 库，运行可阻塞的测试 runner。首版测试在原回合已绑定会话后模拟启动对账停放，提供活跃快照并执行巡检，再放行原回调。另一路先用旧版固定原因执行 Restore，再做两轮启动对账。以下为修复前首版用例输出摘录，最终用例另加了更早的门槛断言。

```text
$ go test . -run '^TestRestoredPending' -count=1
2026/12/31 07:08:57 [recheck] restored run=original node=loop status=pending→pending
2026/12/31 07:08:57 [kanban/workflow] drive.advance root=root task=task_c9de342e150ff141 cause=test err=workflow node run original:loop::0 cannot finish from a non-running state or stale session
--- FAIL: TestRestoredPendingOriginalDriver (0.04s)
    workflow_restored_pending_test.go:33: original=pending gen=0->1 calls=1
--- FAIL: TestRestoredPendingLegacyRestart (0.08s)
    workflow_restored_pending_test.go:60: legacy=success gen=2 calls=1
```

旧巡检用会话活跃和最近输出调用 RestoreRunflowNode。该操作经 transitionRunflowNode 增代、清空起止时间和等待标记。原回调的 FinishRunflowNode 要求 running 且代次和绑定相符，因此拒绝写入。driveRunflow 在报错且无待处理唤醒时退出。普通 pending 从未决扫描中消失，重启时又符合 workflowNodeUnsent。第二个用例的 success 来自一次新派发。

SettleSessionTurn 写 Router 事件。它与 RunPreparedWorkflowNode 返回给原执行器的 WorkflowNodeResult 是两条路径。会话活跃、输出文本、时间、资源计数与回合结算事件都不构成节点成功证据。修复保留原 driver 的单任务串行调度，巡检不启动执行。收尾权接回后若再次中断，保留中断标记，缺少持久结果时重新停放。

## 隔离验证

同库两卡模拟第 6 和第 2 代，四个并发巡检各卡只记一次待核实。原驱动用例写入真实的隔离库 turn_settled，放行回调前确认节点仍待核实，叠加三次唤醒后验证原节点与下游各执行一次，任务回到待验收。另测旧行直接启动、连续重启、错代、换绑、错误会话、重复结果、暂停、取消、真实提问和审批。

以下命令在 `server/internal/kanban` 执行，使用隔离夹具。重复运行覆盖并发交错，不包含线上验证或 Go 竞态检测。

```text
$ GOMAXPROCS=2 go test . -run 'Test(RestoredPending|Recheck|RecoveredUnknown|StartupRecovery|StartupRequeue|ReopenKeepsQueue|WorkflowHumanGate|RunflowtimeStartup|RunflowtimePause|RunflowtimeCancel|RestoreRunflowNode|NodeSessionRebind)' -count=1
ok  	mindfs/server/internal/kanban	2.352s
$ GOMAXPROCS=2 go test . -run '^TestRestoredPending' -count=10
ok  	mindfs/server/internal/kanban	5.482s
```
