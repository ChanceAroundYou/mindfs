# #323 工作流恢复后节点停在 pending

## 结论与操作边界

基线 `28530643ba17abc03f34962eb075498441b374c4` 的自动巡检会使在途回调失效，还可能让重启对账重发同一工作。隔离库复现了这两条路径。#321 的 loop 第 6 代和 #322 的 docs 第 2 代来自卡片描述，未读取两张真实卡的账本，不能据此判定现场是哪条路径。

没有能从普通 pending 和 `turn_settled` 安全补签成功的操作。先按当前任务、绑定 Run、节点行（含循环路径和迭代）、执行代次、会话和绑定版本逐项核对，再按以下条件处理。

- 原 driver 仍在执行时，等原 runner 返回结构化结果。新版本保留原代次。若启动对账刚把同一执行停成待核实，只有原调用链能在当前任务仍 running、未归档、无停止决定和未决提问或审批时接回收尾权。成功按图推进，问题进入 PendingAsk，审批等待明确决定，整卡保留验收。
- 进程已退出时，独立节点工作树已有同节点同代 `node_agent_done` 且行仍 running，原有启动对账可续合并收尾。仅在能够核实绑定、没有停止或待决操作时适用。任务隔离树与节点独立树是两种归属，不能根据任务建树推定节点有该事件。
- 旧版自动恢复已经升代时，不能把上一代结果套到新一代。启动对账和巡检识别旧版写入的固定原因与空起止字段，隔离为 `pending / recovery_required`，输出原因 `legacy_auto_restore_original_result_unknown`。固定原因只用于阻止重发。此路径不强制更改任务头，仍可能显示 running。缺少可靠原结果时需负责人核对先前操作记录与副作用，旧 resume 结果未知时保持待核实。只有确认允许重新执行并满足原审批、暂停、停止和待答约束后，才可走既有显式重试流程。
- `RestoreWorkflowNodeForRouter` 只接受取消或待核实行，恢复会换代。校正投影只能对齐已有行，不能生成缺失结果。不能靠强制唤醒、owner_repair、改状态或重复 resume 代替原回调。

## 复现与根因

在 `server/internal/mindfs` 用 `newRuntimeHarness` 创建临时 SQLite 库，运行可阻塞的测试 runner。首版测试在原回合已绑定会话后模拟启动对账停放，提供活跃快照并执行巡检，再放行原回调。另一路先用旧版固定原因执行 Restore，再做两轮启动对账。以下为修复前首版用例输出摘录，最终用例另加了更早的门槛断言。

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

以下命令在 `server/internal/mindfs` 执行，使用隔离夹具。重复运行覆盖并发交错，不包含线上验证或 Go 竞态检测。

```text
$ GOMAXPROCS=2 go test . -run 'Test(RestoredPending|Recheck|RecoveredUnknown|StartupRecovery|StartupRequeue|ReopenKeepsQueue|WorkflowHumanGate|RunflowtimeStartup|RunflowtimePause|RunflowtimeCancel|RestoreRunflowNode|NodeSessionRebind)' -count=1
ok  	mindfs/server/internal/mindfs	2.352s
$ GOMAXPROCS=2 go test . -run '^TestRestoredPending' -count=10
ok  	mindfs/server/internal/mindfs	5.482s
```

## 追加复现：工作区外副作用与会话续接

基线 `861390350e9358fe0712f5ac22676c4040f3d7e7`。在已启动且已绑定的节点上，测试 runner 只把一次操作记入内存账本，工作目录为空，模拟外部操作完成、节点终态尚未写入时进程退出。前三例分别模拟会话缺失、存在但不可确认和可续接。后两例先持久化旧版重排，再模拟重启。修前五例都产生了第二次操作。

```text
$ GOMAXPROCS=2 go test . -run '^TestStartupExternalEffectNoReplay$' -count=1
--- FAIL: TestStartupExternalEffectNoReplay (0.52s)
    --- FAIL: TestStartupExternalEffectNoReplay/missing (0.11s)
        workflow_recovery_write_evidence_test.go:185: startup=1 effects=2 gen=0->1 status=success reason=<nil>
    --- FAIL: TestStartupExternalEffectNoReplay/unconfirmed (0.09s)
        workflow_recovery_write_evidence_test.go:185: startup=1 effects=2 gen=0->1 status=success reason=<nil>
    --- FAIL: TestStartupExternalEffectNoReplay/resumable (0.12s)
        workflow_recovery_write_evidence_test.go:185: startup=1 effects=2 gen=0->1 status=success reason=<nil>
    --- FAIL: TestStartupExternalEffectNoReplay/legacy-no-write (0.11s)
        workflow_recovery_write_evidence_test.go:185: startup=1 effects=2 gen=1->2 status=success reason=<nil>
    --- FAIL: TestStartupExternalEffectNoReplay/legacy-resumable (0.10s)
        workflow_recovery_write_evidence_test.go:185: startup=1 effects=2 gen=1->2 status=success reason=<nil>
```

生产适配器 `sessionStateProbeFunc.Probe` 只查元数据，目前不会返回 resumable=true。注入该返回值后，旧分支调用 RequeueRunflowNode，升代后由 driver 经 RunPreparedWorkflowNode 再次调用 runWorkflowTurn 发送提示。同一会话可以承载多个不同回合，不能据此确认原回合未派发。

未绑定快照也有竞态。在读出 running 行和写入重排之间绑定会话，旧版仍会重排。扩大回归还发现上一版按任务跳过 driver 会漏掉确证未派发的指令。修前摘录如下。

```text
$ GOMAXPROCS=2 go test . -run '^Test(StartupUnboundSnapshotAfterSessionBind|ProjectCorrectionStartedUnboundRecovery)$' -count=1
--- FAIL: TestProjectCorrectionStartedUnboundRecovery (0.04s)
--- FAIL: TestStartupUnboundSnapshotAfterSessionBind (0.03s)
    workflow_recovery_write_evidence_test.go:223: stale unbound requeue changed=true err=<nil>
```

修复后，原驱动持有的已绑定执行继续等待原回调。已启动且绑定、没有活跃证据或可靠结果的行保留原代次，记录 `startup_ambiguous_side_effect` 并停在 `recovery_required`。未发送的明确指令仍按原门槛处理，未绑定启动行在重排写入时复核会话为空。旧版 `startup_no_write_evidence` 和 `startup_session_resumable` 生成的空起止 pending 行与旧版自动恢复行同样隔离，直接启动也会被拒。若旧版已经再次发出操作，需按各代外部记录核对实际结果，本修复无法撤销已发生的副作用。

以下在 `server/internal/mindfs` 执行。五种场景每次均模拟三轮启动对账，每轮重复唤醒三次，校验副作用累计一次、节点级未知事件一次、身份和代次不变。验证覆盖隔离库和内存 runner，未对真实服务执行重启。

```text
$ GOMAXPROCS=2 go test . -run 'Test(Startup|WorkflowRecoveryResumesLoopInnerAgentDone|RestoredPending|Recheck|RecoveredUnknown|RunflowNodeWorkspaceWrites|ProjectCorrection.*Recovery|RecoverOnStartupForRoot|ReopenKeepsQueue|WorkflowHumanGate|RunflowtimeStartup|RunflowtimePause|RunflowtimeCancel|RestoreRunflowNode|NodeSessionRebind)' -count=1
ok  	mindfs/server/internal/mindfs	3.669s
$ GOMAXPROCS=2 go test . -run '^Test(StartupExternalEffectNoReplay|StartupUnboundSnapshotAfterSessionBind|RestoredPendingOriginalDriver|RestoredPendingTwoCards)$' -count=10
ok  	mindfs/server/internal/mindfs	12.493s
```

## 追加复现：新实例没有原驱动，启动时会话仍活跃

基线 `cfae819586e7f35c88dcf0171e91b1057d4f1671`。在隔离库创建 running 任务和绑定会话的 running 节点，关闭旧测试 Service，再用新 Service 打开同一数据库。启动对账与首轮巡检都看到活跃会话。随后探针变为不活跃，SettleSessionTurn 成功写入事件。没有旧内存回调，原巡检只查取消或待核实行，三次巡检后仍未收口。以下为初版单用例原行，命令均在 `server/internal/mindfs` 执行。

```text
$ GOMAXPROCS=2 go test . -run '^TestStartupLiveWithoutDriver$' -count=1
2026/12/31 07:33:21 [kanban/recover] root=root elapsed=62.479655ms tool_replay=16.26µs
--- FAIL: TestStartupLiveWithoutDriver (0.16s)
    workflow_recovery_live_test.go:44: settled=true status=running pending_reason="" calls=0
FAIL
FAIL	mindfs/server/internal/mindfs	0.515s
FAIL
```

新实例只登记启动对账遇到的活跃绑定执行。Router 巡检按 root、任务、Run、节点行、图节点、会话、执行代次和绑定版本复核，单次最多核查 16 项。同一登记项并发只允许一个核查者。原驱动已接管、探针仍活跃或无法判断时保留现场。停止、暂停、未决提问和审批均阻止接续。再次退出后由下一次启动对账重新判定。

- 生产执行器在独立树合并前写入的 `node_agent_done` 增记会话和绑定版本。晚到结果必须与本次执行匹配并带结构化输出，沿原合并与收尾路径继续，由驱动计算下游，整卡仍待验收。
- 没有匹配结果时，节点保留原代次和绑定，写入一次 `startup_live_session_result_unknown`，停在 `pending / recovery_required`。没有其他开放节点且任务仍符合条件时，任务头回到 pending。旧版缺少绑定证据的晚到记录须人工核实。即使已有 turn_settled，也不能据此重发或签收。
- 测试用四个并发巡检和一次重复巡检，覆盖有效结果、错绑定结果、换代、换绑、会话变化、取消、暂停、停止、待答、审批、活跃探针及本地 driver 接管。有效结果用隔离账本注入，断言成功一次且只派发下游一次。未执行真实工作树合并、生产重启或 Go 竞态检测。收口依赖 Router 后续巡检及可用的会话探针。

```text
$ GOMAXPROCS=2 go test . -run '^TestStartupLiveWithoutDriver$' -count=1
ok  	mindfs/server/internal/mindfs	2.246s
$ GOMAXPROCS=2 go test . -run 'Test(Startup|WorkflowRecoveryResumesLoopInnerAgentDone|RestoredPending|Recheck|RecoveredUnknown|RunflowNodeWorkspaceWrites|ProjectCorrection.*Recovery|RecoverOnStartupForRoot|ReopenKeepsQueue|WorkflowHumanGate|RunflowtimeStartup|RunflowtimePause|RunflowtimeCancel|RestoreRunflowNode|NodeSessionRebind|LCStopScopeCancelTaskLateReply)' -count=1
ok  	mindfs/server/internal/mindfs	7.965s
$ GOMAXPROCS=2 go test . -run '^Test(StartupLiveWithoutDriver|StartupExternalEffectNoReplay|StartupUnboundSnapshotAfterSessionBind|RestoredPendingOriginalDriver|RestoredPendingTwoCards)$' -count=5
ok  	mindfs/server/internal/mindfs	11.400s
```
