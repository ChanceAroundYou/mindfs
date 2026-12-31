# 项目负责人怎样从一次指令接到下一步

> Scope IDs: G-WVO / G-WVP（claimed 2026-12-31T00:52Z）

## 基线与断点

#321 的工程范围是合入前候选。两条历史时序来自任务目标，以下用脱敏夹具重建。开工时 main 和 task-321 均为 `17a559bc9`。本机用户服务进程编译自 `b7f9c61fe`，两版之间仅有 Web 和定制清单差异。两版都包含 `bf0c36c86` 的原指令、动作回执核对，以及 `4414d940b` 的执行代次、同 Run 预约、逆序取消检查和验收提交绑定。

| 从指令到交付 | 基线证据和影响 | 工程方案 |
| --- | --- | --- |
| 当前用户输入 | `PostProjectDialogMessage` 写主对话，`ServeProjectDialog` 消费。事件作背景，用户插话由写入闸和 deferred reconciliation 接手 | 保留单一负责人和原输入优先级。后台先核实当前目标，再推进可做项 |
| 回合与节点 | #304 p8 第 7 代，12 月 30 日 UTC 17:29:58 收到 turn_settled，17:30:34 processed，17:30:41 才出现 seq35 node_blocked。`forwardClaimedCoordinateProjectEvent` 只能证明回合已处理。`FinishRunflowNode` 另行落行和事件，`taskWakeFact` 缺无待答的停驻分支 | 从项目 task_change 订阅补扫本代最终事实，按任务、Run、节点、代次和证据去重，在入箱和消费时重验。无新事实不启动回合 |
| 决策与执行 | 列表给 inspect_nodes，精确卡却由 `projectTaskAdvice` 提前返回 owner_block，跳过 `attachProjectContinuation`。旧结论遮住当前阻塞，已有返修后的新依据也不易找到 | 保留原裁决及验收门禁，列出当前节点、可用证据、动作、拒因和解锁条件。沿用返修预检及写事务防重 |
| 接续与等待 | `sweepTaskWake` 已有启动、变化和 30 秒补扫，`project_review_notifications.go` 已有复核结果出箱，`project_schedule_check` 已有一次性预约。收件状态本身不能证明下一次回访 | 沿用原通道，核实当前绑定的等待、审批与执行结果。单卡故障不能中断其他卡补扫 |
| 收尾 | #315 candidate::0 同行第 2 代 seq17 取消，经 seq19/20 重试到第 3 代，seq21 再取消，随后 reconcile 结果未知。`cancelledTargetControls` 的 OR 把早于最终取消的同行取消也归为后续活动 | 只接受可证明的换代链，保留后续活动、原决策、快照、认领、投递和空闲门禁。只供显式例外处置，原未知、审计和未验收项保留 |

## 修复与证据边界

### 用户发出指令后

1. `project_dialog_consume.go` 将用户输入和事件分开认领。`service_turn_settled.go` 的会话答复、`workflow_executor.go` 的节点 CAS 和任务头投影可以分三次提交。#304 中第一个 processed 只能结清原请求。即使没有收到最后一次变化信号，`RunTaskWakes` 启动扫描和后续补扫仍能从同一个任务库发现节点结果。
2. `project_wake_fact.go` 读取当前 Run 顶层节点。没有待答、已有结束时间且停驻的行产生 `node_parked`，包含节点号、代次和匹配的结果序号。找不到完整事件时序号为 0，不能用作返修凭据。节点输出正文留在原记录。成功待验收、失败、待恢复保留原分支。节点都已停下而任务头仍在运行时，给正常投影留 30 秒，再提示核实状态。未监听外部作业本身。
3. 项目订阅沿用 `task_change`。任务、当前 Run、节点与执行代次、停驻集合及已结算的同图节点构成判断依据。直接依赖在被阻塞节点之后成功，可能解除占用或提供可引用结果。事件重发、巡检次数、普通更新时间、模型的答复均不构成新依据。显式人工审批已执行的项目动作按原快照、项目身份、控制代次、Run 和执行回执核对。控制器策略动作、预约登记、收到提案本身不递归触发下一轮。复核结果仍由原出箱生成幂等事件。
4. 原观察游标、认领和项目收件索引共同防重。入箱事务检查 Run 和事实版本。消费前过滤过期项，生成提示后在认领事务内再比一次。变化则回滚，重读新子集。原回合已消费但结果未知时保留认领，不重发旧动作。已读回执不表示审批、发布、验收或用户已收到汇报。
5. `project_tasks(progress=true)` 盘点在管任务。精确卡读取当前节点代次、`summary.continuations`、`continuation_blockers`、原审批和 `wait_sources`。旧 block 继续阻止完成，最新停驻可以单独检查。直接依赖的成功事件必须匹配执行代次、输出、完成时间和目标关系，建议使用与执行相同的证据检查。返修执行时再次核对。暂停、封板、占用、未答问题和无新事实均不能靠改写指令消除。用户插话保留原写闸和按用户版本限定的一次补查。
6. `wait_sources` 区分活动订阅、当前 Run 尚未到期的原预约、活跃复核。订阅只会在事实改变时触发。没有核实到唤醒来源时，不能把 running 当成已安排接续。已知外部时间点才安排一次复查。负责人仍需判断是否行动，后台仅在有实质变化、需决定或交付时汇报结果、证据和下一步。程序不会替负责人批准、自动强关或保证任意模型一定选对工具。
7. 批量查询不逐卡读取订阅，运行中的任务引导查看单卡。已登记验收证据的非 Git Run 在原完成预检通过且无需补登记时提示 `project_complete_task`，保留缺少独审记录的事实。代码交付的独审要求、显式审批、动作权限和实际完成门禁沿用原实现。

### 取消历史

只扩展了原来允许例外核查的逆序 resume / reconcile。普通节点取消生产者只写原因。更早取消必须与前代见证、带 previous_status、previous_output、binding_version 和 previous_session_key 的原地排队、下一代重试、最终取消一致。前代绑定记录须与本行会话一致，最终取消原因须与节点结果一致。两次取消之间若有无法归属的操作、会话改变或重试乱序，仍拒绝。真实后续事件保留 `target_events_after_cancellation`。原动作快照、审批和认领冲突仍走原检查。只支持可证明的两次取消，更多取消须逐项查证。处置前和写事务共用检查，仅显式处置才记录 prior_cancel_seq 与 cancel_seq，不提升任何验收项。

## 第五次独审回归（逐项确认项目唤醒）

`aaa2dcc9fdb9` 会把已结清的请求当作整批送达。第 7 代停驻项在消费时遇到临时待答，待答在下一扫前解除，原请求已结清，未变的结果却被旧游标挡住。无 Run 卡的首次合并就绪被裁掉后，`projectPlanNotice` 又仅凭 `done` 抑制了同版计划。

`3d3ecf62b` 复用 `task_change` 的原等待、认领和回执。观察时保存上一游标。消费事务按请求、任务、Run、版本和原因对照最终进入回合的项，无论全部还是部分过滤，都只恢复被裁掉项的上一游标。原触发版本留给原认领，`project_wake_route_delivery.go` 仍按请求结清。重挂、暂停后恢复、计划检查和历史上下文共用逐项证据。下一扫只对仍有效且未送达的事实创建新请求。

| 隔离路径 | 第 7 代停驻 | 同版人工批准的计划 |
| --- | --- | --- |
| 入箱前中断，原事实暂时失效 | 旧请求无收件，保留前一次有效游标，解除后只见一次停驻 | 前置重开后先见计划，再次完成后见就绪 |
| 消费时全部过滤 | 原回执 skipped，模型调用 0 次。待答在下次扫描前解除，重开库后同一节点只进入一次新回合 | 前置持续未完成，`plan_updated` 一次且 `blocked=true`。完成后 `dependencies_ready` 一次且 `blocked=false` |
| 混合批次部分过滤 | 先处理另一卡，下一回合只见停驻项。历史读取保留另一卡 | 带旧错误和不带错误都只补缺项，保留原错误，未创建 Run |
| 确已处理 | 三次补扫和重开库都未重发 | 重开不重发旧批准，再次完成只提醒一次 |
| 混合回合已消费未确认 | 重开库、补扫三次，保留两项原认领 | 同样保留两项，核实原回合后才补未送达的计划 |

在任务树根执行，以下为命令与结果原行节选。修前只加隔离用例，六个子例失败。扩展混合批次断言后用同一命令还发现，待答解除会把被裁掉的卡重新放回旧消息。

```text
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProjectWakeItem(Parked|Plan)$' -v
    project_wake_item_test.go:73: unchanged parked gen7: messages=1 want=2 calls=0
    project_wake_item_test.go:73: unchanged parked gen7: messages=1 want=2 calls=1
    --- FAIL: TestProjectWakeItemParked/skipped (0.56s)
    --- FAIL: TestProjectWakeItemParked/mixed (0.87s)
    project_wake_item_test.go:162: dependent wake count=1 want=2
    project_wake_item_test.go:162: dependent wake count=2 want=3
    project_wake_item_test.go:162: dependent wake count=2 want=3
    project_wake_item_test.go:162: dependent wake count=3 want=4
    --- FAIL: TestProjectWakeItemPlan/skipped/clean (0.47s)
    --- FAIL: TestProjectWakeItemPlan/skipped/old_error (0.64s)
    --- FAIL: TestProjectWakeItemPlan/mixed/clean (0.44s)
    --- FAIL: TestProjectWakeItemPlan/mixed/old_error (0.95s)
FAIL	mindfs/server/internal/mindfs	7.514s
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProjectWakeItem(Parked|Plan)$' -v
    project_wake_item_test.go:90: history reintroduced filtered parked item or dropped its sibling
    --- FAIL: TestProjectWakeItemParked/mixed (0.50s)
    --- FAIL: TestProjectWakeItemParked/unconfirmed (0.70s)
FAIL	mindfs/server/internal/mindfs	9.604s
```

修后用临时 SQLite、实际任务更新与审批执行、项目收件、消费和单卡读取核对调用与原回执。旧格式测试按消费前后调用差计数，创建提案自身占一次回合。相邻回归含前台优先、换代、换绑、权限、暂停停止、主动延迟、归档和冻结收尾。

```text
$ set -o pipefail; GOMAXPROCS=3 go test -count=1 ./server/internal/mindfs -run '^Test(Project(Wake(Item.*|Plan.*|Parked.*|PartialBatchBeforeInbox|ChangedBeforeInbox|RechecksObservedAttemptAtPost|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen|Observation.*|AcceptanceWakeWithoutPendingSweep|TaskEvent(TerminalProjection|Late.*)|RouterMultitask.*)|LateEventUsesOriginalOutcome|DeferredBatchDoesNotBlockAnotherTask|NativeProjectWakeFrozenReceiptAfterRestart|LCProject(Wake(Route|Drain)|TaskEvent|DialogConsume.*))$' -v | awk '/^--- PASS:|^ok[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^        [^ ]*\.go:[0-9]+:/ {print;fflush()} /^--- PASS:/{n++} END{print "passed_top_level="n}'
    project_cancellation_history_test.go:66: cancel seq17 (gen2) → queued/retried seq19/20 → cancel seq21 (gen3), approval=execution_unknown claim=unknown
--- PASS: TestLCProjectTaskEvent (0.91s)
--- PASS: TestProjectOwnerBlockLatestNode (0.43s)
    project_wake_fact_test.go:238: users=1, gen7 turn_settled processed → seq35 node_blocked → wakes=1, scheduled_check=1, turns=3
--- PASS: TestProjectWakeItemUnposted (1.43s)
--- PASS: TestProjectWakeItemResume (1.58s)
    project_wake_item_recovery_test.go:175: legacy prior_idle_cursor: proposal calls=1 skipped readiness calls=0
--- PASS: TestProjectWakeItemLegacyPlan (1.54s)
    project_wake_item_test.go:119: gen7 messages=2 calls=1 parked=1 original_unchanged=true
    project_wake_item_test.go:119: gen7 messages=2 calls=2 parked=1 original_unchanged=true
    project_wake_item_test.go:64: unconfirmed mixed receipt after reopen: claims=2 unchanged sweeps=3
    project_wake_item_test.go:119: gen7 messages=1 calls=1 parked=1 original_unchanged=true
--- PASS: TestProjectWakeItemParked (6.91s)
    project_wake_item_test.go:193: ready processed skipped=true calls=0 ready_seen=false
    project_wake_item_test.go:206: reason=plan_updated plan=true blocked=true calls=1 receipt=processed error_preserved=true runs=0
    project_wake_item_test.go:219: reason=dependencies_ready plan=true blocked=false calls=1 receipt=processed error_preserved=true runs=0
    project_wake_item_test.go:193: ready processed skipped=false calls=1 ready_seen=false
    project_wake_item_test.go:180: unconfirmed mixed receipt after reopen: claims=2 unchanged sweeps=3
    project_wake_item_test.go:193: ready processed skipped=false calls=1 ready_seen=true
--- PASS: TestProjectWakeItemPlan (19.83s)
--- PASS: TestProjectWakeTaskProjectionLag (15.08s)
ok  	mindfs/server/internal/mindfs	192.843s
passed_top_level=92
```

首轮竞态中，多卡中断用例等待回执超时，随后整包达到 25 分钟上限。将同一组 59 项拆为 36 项和 23 项，保留用例的两秒等待和全部断言。36 项中投影用例有一次等待超时，单独复跑全部九种时序通过。没有数据竞争报告。

```text
$ GOMAXPROCS=2 go test -race -count=1 -timeout=25m ./server/internal/mindfs -run '^Test(Project(Wake(Item.*|Plan(Error.*|Reopen.*|Unknown|ReadConfirmation|StaleInFlight|RevalidateBeforePost|DeferredInitial|Guards)|Parked.*|PartialBatchBeforeInbox|ChangedBeforeInbox|RechecksObservedAttemptAtPost|StopScope|TaskProjectionLag|LateTurnToAction)|CancellationHistory|OwnerBlockLatestNode|TaskWake.*|TaskEvent(TerminalProjection|Late.*)|RouterMultitask(ArchiveReceipt|InterruptionAndGeneration))|DeferredBatchDoesNotBlockAnotherTask|NativeProjectWakeFrozenReceiptAfterRestart|LCProject(Wake(Route|Drain)|TaskEvent))$'
--- FAIL: TestProjectRouterMultitaskInterruptionAndGeneration (15.25s)
    project_router_multitask_test.go:342: waitForCondition: timeout
panic: test timed out after 25m0s
FAIL	mindfs/server/internal/mindfs	1502.379s
$ set -o pipefail; GOMAXPROCS=2 go test -race -count=1 -timeout=45m ./server/internal/mindfs -run '^Test(Project(Wake(Item.*|Plan(Error.*|Reopen.*|Unknown|ReadConfirmation|StaleInFlight|RevalidateBeforePost|DeferredInitial|Guards)|Parked.*|PartialBatchBeforeInbox|ChangedBeforeInbox|RechecksObservedAttemptAtPost|StopScope|TaskProjectionLag|LateTurnToAction)|CancellationHistory|OwnerBlockLatestNode|TaskWake.*|TaskEvent(TerminalProjection|Late.*)|RouterMultitask(ArchiveReceipt|InterruptionAndGeneration))|DeferredBatchDoesNotBlockAnotherTask|NativeProjectWakeFrozenReceiptAfterRestart|LCProject(Wake(Route|Drain)|TaskEvent))$' -skip '^TestProjectWakePlan' -v | awk '/^--- PASS:|^ok[[:space:]]|WARNING: DATA RACE|FAIL|panic:|^# |timeout|^    [^ ]*\.go:[0-9]+: / {print;fflush()} /^--- PASS:/{n++} END{print "passed_top_level="n}'
--- PASS: TestProjectRouterMultitaskInterruptionAndGeneration (5.71s)
    project_wake_recovery_test.go:265: waitForCondition: timeout
--- FAIL: TestProjectWakeTaskProjectionLag (85.43s)
FAIL	mindfs/server/internal/mindfs	521.103s
passed_top_level=35
$ set -o pipefail; GOMAXPROCS=2 go test -race -count=1 -timeout=45m ./server/internal/mindfs -run '^TestProjectWakePlan(Error.*|Reopen.*|Unknown|ReadConfirmation|StaleInFlight|RevalidateBeforePost|DeferredInitial|Guards)$' -v | awk '/^--- PASS:|^ok[[:space:]]|WARNING: DATA RACE|FAIL|panic:|^# |timeout|^    [^ ]*\.go:[0-9]+: / {print;fflush()} /^--- PASS:/{n++} END{print "passed_top_level="n}'
ok  	mindfs/server/internal/mindfs	594.166s
passed_top_level=23
$ GOMAXPROCS=2 go test -race -count=1 -timeout=25m ./server/internal/mindfs -run '^TestProjectWakeTaskProjectionLag$' -v
--- PASS: TestProjectWakeTaskProjectionLag (56.95s)
    --- PASS: TestProjectWakeTaskProjectionLag/pending/processed (7.60s)
ok  	mindfs/server/internal/mindfs	58.843s
```

随后原样重跑上面的 36 项命令，退出码为 0。两组通过的顶层用例合计 59 个，逐名核对无重叠。超时原因未单独证实。

```text
--- PASS: TestProjectRouterMultitaskInterruptionAndGeneration (6.58s)
--- PASS: TestProjectWakeItemParked (34.77s)
--- PASS: TestProjectWakeItemPlan (159.43s)
--- PASS: TestProjectWakeTaskProjectionLag (88.65s)
ok  	mindfs/server/internal/mindfs	549.876s
passed_top_level=36
```

本轮的 Go 全量、仓库门禁和只读预检均在原任务树执行。源码提交与原候选的差异只涉及相关 Go 代码、测试和 G-WVP 登记。

```text
$ set -o pipefail; GOMAXPROCS=2 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
ok  	mindfs/server/internal/mindfs	841.309s
packages_ok=56 no_test_files=11
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.16s)
$ make check-upstream
✓ 全部通过：5321 个 delta 文件被 685 组完整覆盖
$ git rev-parse HEAD
3d3ecf62b987d9d310ab74684092ea7a39a2deb4
$ git diff --check aaa2dcc9fdb9..HEAD
$ git rev-parse main
28530643ba17abc03f34962eb075498441b374c4
$ git merge-base main HEAD
aaa2dcc9fdb92b4a3cd9daae35306ed52c412d7d
$ git merge-tree --write-tree --name-only main HEAD
876186bbbf35b0560e7ce2c0e97498b8b9aee327
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
```

本轮证据限于隔离库和受控模型。重启场景关闭并重新打开测试库与 Router，未重启服务。兼容旧 `prior_idle_cursor`。没有逐项游标证据的历史记录保留原防重语义，无法据此追认旧回合看到了哪些项，也不倒推补发。未读写历史卡或生产库。本机仅列目标，发布、中断恢复及版本核验仍沿用文末预案。

## 第四次独审回归（无 Run 卡的旧错误遮住计划变化）

`8337b27277b2` 在 `taskWakeFact` 和 `projectPlanWakeFact` 两处排除了带错误的未启动卡。原 `task_error` 处理后，人工更新落地和前置成功仍返回同一个错误摘要，`observeTaskWake` 因而去重。反过来，先处理计划再出现错误，清除错误又会重发旧计划。

`22083a686` 沿用同一条 `task_change` 订阅。单项沿用旧游标格式，两项共存时分别比较经核实的计划版本和错误摘要。新计划或新就绪优先，附带当前有错的标记。若只有错误新增或变更，单独提示 `task_error`。清除错误或前置重开只移除失效项。保留库中错误，通知正文和载荷不含错误原文。

入箱和消费都在写事务内重验。订阅在观察时保存前一游标。若提醒在入箱前失效或消费时被过滤，就沿用前一游标。原认领继续按原版本核对回执，混合批次只推进实际保留项。已消费未知期间不替换认领，原回合确认后只处理最新有效事实。

以下是任务树根执行的命令和原行节选。第一组只加测试，第二组已区分两种事实，尚未修复过期项误推进游标。第一组最后一项只收到 `task_error`，缺少就绪提醒。

```text
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProjectWakePlanError(First|After|Cleared|Coalesced)$' -v
    project_wake_plan_error_test.go:65: reason=task_error plan=false blocked=false calls=1 receipt=processed error_preserved=true runs=0
    project_wake_plan_error_test.go:68: dependent wake count=1 want=2
--- FAIL: TestProjectWakePlanErrorFirst (0.27s)
    project_wake_plan_error_test.go:98: dependent wake count=2 want=3
--- FAIL: TestProjectWakePlanErrorAfter (0.50s)
    project_wake_plan_error_test.go:124: dependent wake count=3 want=2
--- FAIL: TestProjectWakePlanErrorCleared (0.46s)
    project_wake_plan_error_test.go:146: wrong or unredacted notice, expected dependencies_ready
--- FAIL: TestProjectWakePlanErrorCoalesced (0.19s)
FAIL	mindfs/server/internal/mindfs	1.807s
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProjectWakePlanError(Stale|Unknown|Concurrent)$' -v
    project_wake_plan_error_delivery_test.go:76: dependent wake count=1 want=2
    project_wake_plan_error_delivery_test.go:76: dependent wake count=2 want=3
--- FAIL: TestProjectWakePlanErrorStale (1.85s)
    --- FAIL: TestProjectWakePlanErrorStale/cleared (0.29s)
    --- FAIL: TestProjectWakePlanErrorStale/changed (0.33s)
    --- FAIL: TestProjectWakePlanErrorStale/mixed (0.36s)
    --- FAIL: TestProjectWakePlanErrorStale/old_error (0.40s)
FAIL	mindfs/server/internal/mindfs	3.356s
```

首轮全量发现独立错误的在途收尾回归。冻结或归档后，已入箱的独立 `task_error` 被当成过期计划，原回合无法取得应有的回执。首轮竞态还记录了一次成功投影的 `waitForCondition` 超时。保留原两秒等待和断言，在后续竞态中复跑。

```text
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
--- FAIL: TestProjectRouterMultitaskArchiveReceipt (1.38s)
--- FAIL: TestProjectRouterMultitaskInterruptionAndGeneration (0.59s)
--- FAIL: TestNativeProjectWakeFrozenReceiptAfterRestart (0.30s)
FAIL	mindfs/server/internal/mindfs	317.046s
packages_ok=55 no_test_files=11
$ GOMAXPROCS=2 go test -race -count=1 -timeout=20m ./server/internal/mindfs -run '^Test(Project(Wake(Plan.*|Parked.*|PartialBatchBeforeInbox|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen|Observation|AcceptanceWakeWithoutPendingSweep)|DeferredBatchDoesNotBlockAnotherTask|NativeProjectWakeFrozenReceiptAfterRestart|LCProjectWake(Route|Drain))$'
--- FAIL: TestNativeProjectWakeFrozenReceiptAfterRestart (4.39s)
--- FAIL: TestProjectWakeTaskProjectionLag (104.36s)
    --- FAIL: TestProjectWakeTaskProjectionLag/success/processed (11.06s)
        project_wake_recovery_test.go:237: waitForCondition: timeout
FAIL	mindfs/server/internal/mindfs	959.635s
```

`d9ffa17c7` 只在原请求、项目、任务、版本和代次匹配时允许在途独立错误完成冻结或归档收尾。含计划版本的提醒即使以 `task_error` 为主也不适用，其他请求不能借用。活动卡的错误若在消费前改变，或此时新计划已就绪，旧消息跳过，当前事实只处理一次。

隔离 SQLite 测试执行人工批准的计划更新，经项目收件和 `dispatchProjectDialog` 进入回合，再用 `project_tasks` 读取单卡。主复现路径只保留依赖方的订阅。第一项前置成功不增发，最后一项成功后 `blocked` 从真变假。另测错误后到、变化、清除再出现、前置重开再成功、首扫已就绪、并发、重开库、入箱前中断、消费中过期和多卡过滤。审批未执行、执行未确认、认领或账号不符均不能证明计划。覆盖换绑、已启动、暂停、停止、归档、主动延迟和待答。

```text
$ GOMAXPROCS=2 go test ./server/internal/mindfs -count=1 -run '^Test(Project(Wake(Plan(Error.*|ReopenBetweenSweeps|Unknown|ReopenUnknown|ReadConfirmation)|TaskProjectionLag|LateTurnToAction)|CancellationHistory|OwnerBlockLatestNode|RouterMultitask(ArchiveReceipt|InterruptionAndGeneration))|NativeProjectWakeFrozenReceiptAfterRestart)$' -v
    project_cancellation_history_test.go:66: cancel seq17 (gen2) → queued/retried seq19/20 → cancel seq21 (gen3), approval=execution_unknown claim=unknown
--- PASS: TestProjectRouterMultitaskArchiveReceipt (4.00s)
--- PASS: TestProjectRouterMultitaskInterruptionAndGeneration (1.03s)
--- PASS: TestProjectOwnerBlockLatestNode (1.07s)
--- PASS: TestNativeProjectWakeFrozenReceiptAfterRestart (0.65s)
    project_wake_fact_test.go:238: users=1, gen7 turn_settled processed → seq35 node_blocked → wakes=1, scheduled_check=1, turns=3
--- PASS: TestProjectWakePlanErrorStale (7.26s)
    project_wake_plan_error_delivery_test.go:110: planning.blocked=false reason="wake_consumed_unconfirmed" next=inspect_action wait_sources=0
    project_wake_plan_error_delivery_test.go:129: original confirmed, latest revision=2 readiness + task_error calls=1, runs=0
--- PASS: TestProjectWakePlanErrorUnknown (1.85s)
--- PASS: TestProjectWakePlanErrorConcurrent (1.38s)
--- PASS: TestProjectWakePlanErrorBeforePost (2.31s)
--- PASS: TestProjectWakePlanErrorInFlight (2.89s)
    project_wake_plan_error_test.go:65: reason=task_error plan=false blocked=false calls=1 receipt=processed error_preserved=true runs=0
    project_wake_plan_error_test.go:69: reason=plan_updated plan=true blocked=true calls=1 receipt=processed error_preserved=true runs=0
    project_wake_plan_error_test.go:76: reason=dependencies_ready plan=true blocked=false calls=1 receipt=processed error_preserved=true runs=0
--- PASS: TestProjectWakePlanErrorFirst (1.20s)
--- PASS: TestProjectWakePlanErrorAfter (1.59s)
--- PASS: TestProjectWakePlanErrorCleared (1.81s)
--- PASS: TestProjectWakePlanErrorCoalesced (0.77s)
--- PASS: TestProjectWakePlanErrorGuards (3.80s)
--- PASS: TestProjectWakePlanErrorApproval (3.28s)
--- PASS: TestProjectWakeTaskProjectionLag (7.05s)
ok  	mindfs/server/internal/mindfs	49.185s
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=10 -run '^TestProjectWakePlanErrorConcurrent$'
ok  	mindfs/server/internal/mindfs	7.171s
```

修后 Go 全量通过。竞态扩大到 71 个顶层用例，含首次超时的投影用例和冻结、归档收尾。原等待和断言均未调整。三路并发补扫的用例连续十次通过。定制清单只检查已提交的差异，提交前三个新增文件未计入，提交后通过。只读合入预检没有冲突，列目标仅返回 `home`。

```text
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
ok  	mindfs/server/internal/mindfs	368.140s
packages_ok=56 no_test_files=11
$ GOMAXPROCS=2 go test -race -count=1 -timeout=25m ./server/internal/mindfs -run '^Test(Project(RouterMultitask(ArchiveReceipt|InterruptionAndGeneration)|Wake(Plan.*|Parked.*|PartialBatchBeforeInbox|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen|Observation|AcceptanceWakeWithoutPendingSweep)|DeferredBatchDoesNotBlockAnotherTask|NativeProjectWakeFrozenReceiptAfterRestart|LCProjectWake(Route|Drain))$'
ok  	mindfs/server/internal/mindfs	853.256s
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.15s)
$ make check-upstream
✓ 全部通过：5318 个 delta 文件被 685 组完整覆盖
$ git rev-parse HEAD
d9ffa17c762665e7bd74c365aa453e06a4d8816a
$ git diff --check 8337b27277b2..HEAD
$ git rev-parse main
8e52a03fe2a322093353d7948e06f871bfa985f4
$ git merge-base main HEAD
043d67512e55f1a7d3dda8ed0ac7a6606bcd10a7
$ git merge-tree --write-tree --name-only main HEAD
a04006d60a259f53ea2bcf0378e47870edcc2132
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
```

本轮只改未启动在管卡的提示、去重及相应的收件处理。测试使用受控模型，未自动开工。错误按扫描时可见的值比较，两次观察间清除又恢复为完全相同的值没有可区分的事实。前置重开另有持久事件。历史收件没有本轮新增的前一游标证据，仍按原回执处理。未访问生产卡或验证线上服务，发布和中断恢复沿用文末预案。

## 第三次独审回归：无 Run 卡的原唤醒结果未确认

在 `043d67512e55` 上，`plan_updated` 或 `dependencies_ready` 已消费但未确认时，三次补扫仍只保留原认领。前置全部成功后，`planning.blocked=false` 正确，单卡却因 `projectWaitHints` 遇到空 Run 直接返回，漏掉了接续停住的原因。

`e78f07247` 复用项目归属、绑定及旧收件核查，在同一读事务重验仍无 Run。原认领属于此卡且先前回合仍未确认时，单卡显示 `wake_consumed_unconfirmed` 和 `inspect_action`，提示核对原唤醒、回合与动作回执。当前回合自身除外。未确认的认领不会产生等待或强制收尾建议。预约等等待依据仅对匹配的 Run 查询。

以下是任务树根执行的原行节选。测试通过隔离 SQLite 和实际 `project_tasks` 读取单卡。重开数据库后，两类通知仍显示未确认。用原回合结果确认后，提示解除，新的就绪事实只处理一次。混合批次之外的卡没有继承阻塞。覆盖换绑、账号变化、状态变化、暂停及主动延迟。测试使用受控模型，不推断生产卡的未知动作结果，也不替旧回合补回执。

```text
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProjectWakePlan(Unknown|ReopenUnknown)$' -v
    project_wake_plan_guard_test.go:215: planning.blocked=false reason="" next=inspect_task wait_sources=0
--- FAIL: TestProjectWakePlanUnknown (0.30s)
    project_wake_plan_reopen_test.go:145: planning.blocked=false reason="" next=inspect_task wait_sources=0
--- FAIL: TestProjectWakePlanReopenUnknown (0.33s)
FAIL	mindfs/server/internal/mindfs	0.850s
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProject(Wake(Plan(Unknown|ReopenUnknown|Read.*|DeferredInitial|StaleInFlight)|ParkedUnknownAfterCrash)|Followthrough(WaitProof|Paused))$' -v
    project_wake_plan_guard_test.go:215: planning.blocked=false reason="wake_consumed_unconfirmed" next=inspect_action wait_sources=0
=== RUN   TestProjectWakePlanReadConfirmation/plan_updated
    project_wake_plan_read_test.go:135: processed original receipt, cleared unknown, new readiness calls=1, runs=0
=== RUN   TestProjectWakePlanReadConfirmation/dependencies_ready
    project_wake_plan_read_test.go:135: processed original receipt, cleared unknown, new readiness calls=1, runs=0
--- PASS: TestProjectWakePlanReadConfirmation (5.55s)
--- PASS: TestProjectWakePlanReadScope (7.90s)
--- PASS: TestProjectWakePlanReadMixedBatch (1.35s)
    project_wake_plan_reopen_test.go:145: planning.blocked=false reason="wake_consumed_unconfirmed" next=inspect_action wait_sources=0
--- PASS: TestProjectWakeParkedUnknownAfterCrash (1.51s)
ok  	mindfs/server/internal/mindfs	30.519s
```

本轮 Go 全量和 54 个顶层竞态用例均通过。只读预检时 main 已包含上一版，本轮未改变发布目标。下列为门禁原行节选。

```text
$ GOMAXPROCS=2 go test -race -count=1 -timeout=20m ./server/internal/mindfs -run '^Test(Project(Wake(Plan.*|Parked.*|PartialBatchBeforeInbox|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen|Observation)|DeferredBatchDoesNotBlockAnotherTask)$'
ok  	mindfs/server/internal/mindfs	668.136s
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
ok  	mindfs/server/internal/mindfs	493.642s
packages_ok=56 no_test_files=11
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.38s)
$ make check-upstream
✓ 全部通过：5315 个 delta 文件被 685 组完整覆盖
$ git merge-base main HEAD
043d67512e55f1a7d3dda8ed0ac7a6606bcd10a7
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
```

## 第二次独审回归：前置重开到再次完成之间没有补扫

基线 `17bc964057d2` 的 `TestProjectWakePlanNoOldApprovalAfterReopen` 在阻塞期间扫了两次。只要扫到一次尚未就绪，等待游标就有机会清空。两次扫描之间已经重开并再次完成时，`projectPlanNotice` 仍给出原来的就绪版本。即使过期的收件已经按 `skipped` 结清、模型从未见到它，`project_wake_route_delivery.go` 仍会按已处理回执结清原请求，`observeTaskWake` 随即过滤相同版本。

### 修复和边界

`8c1c345f9` 只改变重开证据的写入和当前计划的就绪版本。

1. `TaskStore.ReopenTask` 与 `Service.Reopen` 共用事务。对已提交的终态，同一事务保留原因，记录 `reopened` 的来源状态和目标 `pending`，更新停止保护与任务头。非终态重开不产生事件。插入事件出错会回滚，服务层不再另写第二条。
2. `projectPlanNotice` 在同一查询中核对当前计划的在管依赖、成功数及本次更新回执之后最近一次前置重开。全部成功后，原就绪版本附上那条重开事件的 ID。事件顺序取自同表写入顺序，版本不依赖时间。首次就绪前没有重开则沿用原游标。部分满足时，任一轮已结清的就绪提示都能阻止重发旧批准。
3. 跳过或处理的旧收件仍结清原请求。若原认领尚在，先用一轮补扫核实并结清，再由原订阅派发当前事实。混合批次只裁去失效项。已消费且结果未知时保持原认领，不推断执行结果。没有新增计时器、授权或自动开工路径。

测试使用 `newPlanWake` 的隔离 SQLite、实际人工更新审批执行、两项依赖、项目收件与 `dispatchProjectDialog` 消费。重开前置后直接写回成功，期间不补扫。旧收件被跳过时核对处理凭据和零模型调用。当前解除后核对新请求、实际一次模型调用、单卡计划已解除及零 Run，再重复完成和补扫。另覆盖服务重开、仅部分完成、不同卡重开、旧事件、混合批次、重开数据库和事务失败。

**适用范围** 限于当前已批准计划和可核实的重开。多个变化都落在同一观察间隔时，只核实最新就绪状态。旧版事件缺少目标状态，沿用已有游标，不从历史时间推断漏发。测试由受控 Router 读取真实工具结果，不能据此判断历史卡、生产服务或合入版的表现。

### 修前与修后原行

在 `server/internal/mindfs` 执行，节选保留各次运行的原始行号。修前用例运行在基线代码上，随后增加了对调用次数、旧事件与无关卡的断言。

```text
$ GOMAXPROCS=3 go test . -count=1 -run '^TestProjectWakePlanReopenBetweenSweeps$' -v
=== RUN   TestProjectWakePlanReopenBetweenSweeps/skipped
    project_wake_plan_reopen_test.go:46: previous readiness skipped, model calls=0
    project_wake_plan_reopen_test.go:56: dependent wake count=1 want=2
=== RUN   TestProjectWakePlanReopenBetweenSweeps/processed
    project_wake_plan_reopen_test.go:56: dependent wake count=1 want=2
=== RUN   TestProjectWakePlanReopenBetweenSweeps/restart
    project_wake_plan_reopen_test.go:46: previous readiness skipped, model calls=0
    project_wake_plan_reopen_test.go:56: dependent wake count=1 want=2
--- FAIL: TestProjectWakePlanReopenBetweenSweeps (1.45s)
FAIL	mindfs/server/internal/mindfs	1.836s
$ GOMAXPROCS=3 go test . -count=1 -run '^TestProjectWakePlanReopen(MixedBatch|Unknown|Partial|Atomic)$' -v
    project_wake_plan_reopen_test.go:107: dependent wake count=2 want=3
--- FAIL: TestProjectWakePlanReopenMixedBatch (0.35s)
    project_wake_plan_reopen_test.go:172: unrecorded transition: <nil>
--- FAIL: TestProjectWakePlanReopenAtomic (0.07s)
FAIL	mindfs/server/internal/mindfs	1.692s
$ GOMAXPROCS=3 go test . -count=1 -run '^Test(ProjectWakePlan(Reopen.*|NoOldApprovalAfterReopen)|ReopenTerminalTaskReturnsToReview|ReopenIsIdempotentOutsideTerminalStates)$' -v
--- PASS: TestProjectWakePlanNoOldApprovalAfterReopen (1.51s)
=== RUN   TestProjectWakePlanReopenBetweenSweeps/skipped
    project_wake_plan_reopen_test.go:46: previous readiness skipped, model calls=0
    project_wake_plan_reopen_test.go:78: current readiness processed once, unchanged sweeps=3
=== RUN   TestProjectWakePlanReopenBetweenSweeps/processed
    project_wake_plan_reopen_test.go:78: current readiness processed once, unchanged sweeps=3
=== RUN   TestProjectWakePlanReopenBetweenSweeps/restart
    project_wake_plan_reopen_test.go:46: previous readiness skipped, model calls=0
    project_wake_plan_reopen_test.go:78: current readiness processed once, unchanged sweeps=3
--- PASS: TestProjectWakePlanReopenBetweenSweeps (4.05s)
    --- PASS: TestProjectWakePlanReopenBetweenSweeps/skipped (0.92s)
    --- PASS: TestProjectWakePlanReopenBetweenSweeps/processed (1.71s)
    --- PASS: TestProjectWakePlanReopenBetweenSweeps/restart (1.42s)
--- PASS: TestProjectWakePlanReopenMixedBatch (1.85s)
--- PASS: TestProjectWakePlanReopenUnknown (1.23s)
--- PASS: TestProjectWakePlanReopenPartial (2.08s)
--- PASS: TestProjectWakePlanReopenIsolation (0.78s)
--- PASS: TestProjectWakePlanReopenAtomic (0.11s)
--- PASS: TestReopenTerminalTaskReturnsToReview (0.03s)
--- PASS: TestReopenIsIdempotentOutsideTerminalStates (0.03s)
ok  	mindfs/server/internal/mindfs	12.125s
```

### 第二次独审后的仓库门禁

在原独立树执行，以下三组测试均退出 0。竞态筛选覆盖 57 个顶层用例，包括本轮回归、暂停与主动延迟、审批与账户、混合收件、#304、#315 及任务头投影。全量输出保留关键包原行和全部包计数。

```text
$ set -o pipefail; GOMAXPROCS=2 go test ./server/internal/mindfs -list '^Test(Project(Wake(Plan.*|Parked.*|PartialBatchBeforeInbox|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen)|Reopen.*|Terminal(ScopeLateConfirmationCannotResealReopenedTask|SealOnlyExplicitReopenReauthorizes)|DeferredBatchDoesNotBlockAnotherTask)$' | awk '/^Test/ {n++} END {print "selected_tests="n}'
selected_tests=57
$ GOMAXPROCS=2 go test -race -count=1 -timeout=20m ./server/internal/mindfs -run '^Test(Project(Wake(Plan.*|Parked.*|PartialBatchBeforeInbox|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|OwnerWakeAfterReopen)|Reopen.*|Terminal(ScopeLateConfirmationCannotResealReopenedTask|SealOnlyExplicitReopenReauthorizes)|DeferredBatchDoesNotBlockAnotherTask)$'
ok  	mindfs/server/internal/mindfs	559.462s
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
go test ./...
ok  	mindfs/cli/cmd	2.242s
ok  	mindfs/internal/agentskills	(cached)
ok  	mindfs/server/app	77.787s
ok  	mindfs/server/internal/api	212.281s
ok  	mindfs/server/internal/mindfs	423.116s
packages_ok=56 no_test_files=11
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
ok  	mindfs/cli/cmd	0.021s
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
ok  	mindfs/server/internal/mindfs	0.419s
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.23s)
ok  	mindfs/server/internal/api	0.747s
```

### 本次增量预检

以下从任务树根执行。只读核对时 main 已包含上一版 `17bc964057d2`。虚拟合并只验证当时的文本兼容性。脚本只列出目标，重启中断与版本核验仍按文末预案执行。

```text
$ git rev-parse 8c1c345f9
8c1c345f994ebaea5c69356651221bb47bc35d0d
$ git rev-parse main
8982ced687a46f1509b6262f872c8530a6ca64a6
$ git merge-base main HEAD
17bc964057d2d5003e81d9593c596479535baa41
$ git merge-tree --write-tree --name-only main HEAD
d7df8b7a6a05cd969400dadb7143c71ad898aa4c
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
$ make check-upstream
go run ./scripts/check-upstream
· baseline = 9ab957221ee275820e7990017d9283f9fff16509（upstream/main）· 685 组

✓ 全部通过：5314 个 delta 文件被 685 组完整覆盖
```

## 首次独审后补的两条接续路径

本轮从 `33d49fedd15e3d0fac5958e6b9e9cbc599278624` 接续。继续使用原项目的 `task_change` 订阅、收件箱和消费事务。没有新增定时器、存储表、审批入口或自动启动逻辑。

### 节点已结算，任务头迟到

旧版在宽限期过后，给 `running` 和 `pending` 生成同一版本。第一条已处理时单卡仍显示 `task_projection_pending`，等到允许采取下一步时，`observeTaskWake` 又把相同节点结果过滤了。`4e27acdce` 只在投影滞后的提示上加入阶段标记。正常投影和旧游标沿用原版本，执行仍须满足原有的 `pending` 等条件。

| 任务头从 running 回到 pending 的时点 | 入箱数 | 实际后台回合 | 验证点 |
| --- | ---: | ---: | --- |
| 30 秒宽限期内 | 1 | 1 | 只有正常结算提醒 |
| 滞后提醒已入箱，尚未消费 | 2 | 1 | 原收件按过期事件结清，只有新状态进入模型 |
| 滞后提醒已处理 | 2 | 2 | 首轮只能核实投影，第二轮看到恢复后的动作或具体阻塞 |

三个时点分别覆盖成功、失败和第 7 代 blocked。测试名中的 `pending` 是停驻节点的存储状态。只更新任务头，不换 Run、节点行、执行代次或结果。重复扫描和重开存储后核对实际回合数。

### 未启动卡收到计划更新及前置完成

`managementStamp` 和 `applyProjectTaskEdit` 要求卡处于 pending、未开始且没有 Run。旧扫描只为有 Run 的卡读取项目执行事实，恰好排除了可登记依赖的卡。

- 以原管理动作和当前计划为准。核对项目绑定、代次、人工决定者、原提案、审批结果、已解决的执行认领和同事务写入的效果及计划回执。计划版本、内容和依赖集合必须相符。请求、仅认领、未知执行和控制器决定都不能代替人工执行成功。
- 每个计划版本首次发现时，若仍有阻塞，`plan_updated` 提示查看单卡。只完成一部分前置不加发。最后一项同项目依赖成功后，依赖方收到 `dependencies_ready`。首次扫描时全部已满足则合为一次。前置显式重开时不再发旧更新，再次全部完成后可以核实一次。两次扫描之间的重开见上面的第二次独审回归。
- 任务状态、用户身份、计划和依赖就绪情况在投递及消费时重新核对。已经入箱的消息若过期，只结清原收件。已消费但结果未知时维持原认领。只把计划版本和核实提示带入事件，用户选择、启动、复核、审批和停止门禁沿用原路径。
- 验证使用本机隔离 SQLite、当前 `project_task_routes` 视图、真实 `project_manage` 提案、审批生命周期、项目收件、消费和 `project_tasks` 单卡读取。两张前置卡的测试订阅均已显式取消。前置完成由隔离库的 `UpdateTaskStatus` 驱动，模型答复和扫描时点受控。测试核实依赖卡接到机会且没有创建 Run，不证明模型一定采取特定后续动作。

### 修前命令与原行

以下在 `server/internal/mindfs` 中先加失败用例。无 Run 用例最初使用兼容路由夹具，修后改用现行项目路由并显式关闭前置卡的通知。原行保留各次运行时的行号。

```text
$ GOMAXPROCS=3 go test . -count=1 -run '^TestProjectWakeTaskProjectionLag$' -v
=== RUN   TestProjectWakeTaskProjectionLag/success/processed
    project_wake_recovery_test.go:263: missing actionable pending wake after processed: messages=1 want=2
=== RUN   TestProjectWakeTaskProjectionLag/fail/processed
    project_wake_recovery_test.go:263: missing actionable pending wake after processed: messages=1 want=2
=== RUN   TestProjectWakeTaskProjectionLag/pending/processed
    project_wake_recovery_test.go:263: missing actionable pending wake after processed: messages=1 want=2
=== RUN   TestProjectWakeTaskProjectionLag/pending/inbox
    project_wake_recovery_test.go:254: superseded lag alert reached model
--- FAIL: TestProjectWakeTaskProjectionLag (2.81s)
FAIL	mindfs/server/internal/mindfs	3.052s
$ GOMAXPROCS=3 go test . -count=1 -run '^TestProjectWakePlan(Update|Dependencies)$' -v
    project_wake_plan_test.go:117: dependent wake count=0 want=1
--- FAIL: TestProjectWakePlanUpdate (0.16s)
    project_wake_plan_test.go:137: dependent wake count=0 want=1
--- FAIL: TestProjectWakePlanDependencies (0.23s)
FAIL	mindfs/server/internal/mindfs	0.614s
$ GOMAXPROCS=3 go test . -count=1 -run '^Test(ProjectWake(TaskProjectionLag|PlanBetweenSweeps)|TaskWakeGenerationLegacyCursorMigration)$' -v
    project_wake_plan_test.go:163: dependent wake count=0 want=1
--- FAIL: TestProjectWakePlanBetweenSweeps (0.13s)
--- PASS: TestProjectWakeTaskProjectionLag (3.64s)
--- PASS: TestTaskWakeGenerationLegacyCursorMigration (0.04s)
```

### 修后隔离验证

`37268c6f5` 包含第二项修复。以下命令从仓库根执行。前置重开、回执状态矛盾、原请求项目错配和消费时账户变化的追加反例也先在中间版复现，再逐项修复。审批决定和实际效果分开检查。计划替换后只看新依赖。入箱前中断、提示生成后换绑、已启动、暂停、停止、归档、主动延迟及已消费未知均有独立用例。

```text
$ GOMAXPROCS=3 go test ./server/internal/mindfs -count=1 -run '^TestProject(Wake(TaskProjectionLag|Plan.*|LateTurnToAction)|CancellationHistory)$' -v
    project_cancellation_history_test.go:66: cancel seq17 (gen2) → queued/retried seq19/20 → cancel seq21 (gen3), approval=execution_unknown claim=unknown
--- PASS: TestProjectCancellationHistory (0.44s)
    project_wake_fact_test.go:238: users=1, gen7 turn_settled processed → seq35 node_blocked → wakes=1, scheduled_check=1, turns=3
--- PASS: TestProjectWakeLateTurnToAction (1.08s)
--- PASS: TestProjectWakePlanGuards (8.89s)
--- PASS: TestProjectWakePlanRequiresExecution (0.90s)
--- PASS: TestProjectWakePlanSuperseded (1.88s)
--- PASS: TestProjectWakePlanStaleInFlight (4.58s)
--- PASS: TestProjectWakePlanNoOldApprovalAfterReopen (0.89s)
--- PASS: TestProjectWakePlanRestart (0.79s)
--- PASS: TestProjectWakePlanUnknown (0.55s)
--- PASS: TestProjectWakePlanRevalidateBeforePost (0.74s)
--- PASS: TestProjectWakePlanDeferredInitial (0.79s)
--- PASS: TestProjectWakePlanUpdate (1.15s)
=== RUN   TestProjectWakePlanDependencies/blocked
        - task_id=task-task-a reason=plan_updated number=1 evidence=plan_revision=1 核实当前计划、前置状态和原指令，不自动开工, blocked=true, receipt=processed, runs=0
        - task_id=task-task-a reason=dependencies_ready number=1 evidence=plan_revision=1 核实当前计划、前置状态和原指令，不自动开工, blocked=false, receipt=processed, runs=0
=== RUN   TestProjectWakePlanDependencies/ready
        - task_id=task-task-a reason=dependencies_ready number=1 evidence=plan_revision=1 核实当前计划、前置状态和原指令，不自动开工, blocked=false, receipt=processed, runs=0
--- PASS: TestProjectWakePlanDependencies (2.03s)
--- PASS: TestProjectWakePlanBetweenSweeps (0.67s)
=== RUN   TestProjectWakeTaskProjectionLag/success/processed
    project_wake_recovery_test.go:278: gen7 processed: messages=2 turns=2 next=inspect_owner_evidence
=== RUN   TestProjectWakeTaskProjectionLag/success/rapid
    project_wake_recovery_test.go:278: gen7 rapid: messages=1 turns=1 next=inspect_owner_evidence
=== RUN   TestProjectWakeTaskProjectionLag/success/inbox
    project_wake_recovery_test.go:278: gen7 inbox: messages=2 turns=1 next=inspect_owner_evidence
=== RUN   TestProjectWakeTaskProjectionLag/fail/processed
    project_wake_recovery_test.go:278: gen7 processed: messages=2 turns=2 next=inspect_nodes
=== RUN   TestProjectWakeTaskProjectionLag/fail/rapid
    project_wake_recovery_test.go:278: gen7 rapid: messages=1 turns=1 next=inspect_nodes
=== RUN   TestProjectWakeTaskProjectionLag/fail/inbox
    project_wake_recovery_test.go:278: gen7 inbox: messages=2 turns=1 next=inspect_nodes
=== RUN   TestProjectWakeTaskProjectionLag/pending/processed
    project_wake_recovery_test.go:278: gen7 processed: messages=2 turns=2 next=project_request_repair
=== RUN   TestProjectWakeTaskProjectionLag/pending/rapid
    project_wake_recovery_test.go:278: gen7 rapid: messages=1 turns=1 next=project_request_repair
=== RUN   TestProjectWakeTaskProjectionLag/pending/inbox
    project_wake_recovery_test.go:278: gen7 inbox: messages=2 turns=1 next=project_request_repair
--- PASS: TestProjectWakeTaskProjectionLag (12.48s)
ok  	mindfs/server/internal/mindfs	38.552s
```

### 本轮仓库门禁

在任务独立树运行，Go 全量、定向竞态和工具约定检查均退出 0。竞态用例包括重启、在途变更、前台插话、多卡隔离、旧游标兼容、取消历史和本轮两条接续路径。

```text
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
go test ./...
ok  	mindfs/cli/cmd	2.402s
ok  	mindfs/internal/agentskills	(cached)
ok  	mindfs/server/app	88.698s
ok  	mindfs/server/internal/api	174.981s
ok  	mindfs/server/internal/mindfs	392.531s
packages_ok=56 no_test_files=11
$ GOMAXPROCS=2 go test ./server/internal/mindfs -list '^Test(Project(Wake(Plan.*|Parked.*|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|AcceptanceWakeWithoutPendingSweep|BackgroundDoesNotBlockWorkspace|InterruptedRepairRecovery|ReviewOutboxKeepsOtherDeliveries|Observation)|TaskWakeGenerationLegacyCursorMigration|DeferredBatchDoesNotBlockAnotherTask)$' | awk '/^Test/ {n++} END {print "selected_tests="n}'
selected_tests=48
$ GOMAXPROCS=2 go test -race -count=1 -timeout=20m ./server/internal/mindfs -run '^Test(Project(Wake(Plan.*|Parked.*|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|TaskEdit.*|TaskWake.*|AcceptanceWakeWithoutPendingSweep|BackgroundDoesNotBlockWorkspace|InterruptedRepairRecovery|ReviewOutboxKeepsOtherDeliveries|Observation)|TaskWakeGenerationLegacyCursorMigration|DeferredBatchDoesNotBlockAnotherTask)$'
ok  	mindfs/server/internal/mindfs	485.446s
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
ok  	mindfs/cli/cmd	0.031s
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
ok  	mindfs/server/internal/mindfs	0.792s
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.21s)
ok  	mindfs/server/internal/api	0.594s
```

### 本代候选预检

本地 main 的合并记录已经包含上一版 `33d49fedd15e`。本轮只读核对，增量以该提交为基线。下方 `merge-tree` 对本轮源码生成虚拟树，不改变分支。主线和候选后续均可能变化，负责人在实际合入前仍须按当时的提交验证。

```text
$ git log --format='%H %P %s' -1 main
c45053ce7d0d958474fa81e6eff816691c04d05d e7017257da073a4eefbb14ae47cfecde1a0f362a 33d49fedd15e3d0fac5958e6b9e9cbc599278624 Merge task worktree 'task-321' into 'main'
$ git rev-parse 37268c6f5
37268c6f52b8752826625c307db50b2ef0bcf17e
$ git merge-base main 37268c6f5
33d49fedd15e3d0fac5958e6b9e9cbc599278624
$ git merge-tree --write-tree --name-only main 37268c6f5
7944433d93ea08de396e0aed897ebe7ffe2cf0ee
$ make check-upstream
go run ./scripts/check-upstream
· baseline = 9ab957221ee275820e7990017d9283f9fff16509（upstream/main）· 685 组
✓ 全部通过：5313 个 delta 文件被 685 组完整覆盖
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
```

本轮没有更改前端。下文 Web 结果和进程记录来自上一轮预检。两次修复只覆盖可核实的执行事实，未恢复缺少原始审批、计划回执或执行认领的历史卡。快速投影保留正常游标。升级前若旧版已按正常游标消费了滞后提醒，库中没有区分阶段的标记，本轮不根据时间猜测并重发。此前已批准且证据完整的未启动计划在首次补扫时可能产生一次核实提示。未测试生产库、实际服务重启或此次增量在合入版本上的行为。

## 首版候选的命令和原行

以下是本机只读检查和隔离测试的节选。时间与进程号属于本次检查，发布时重新取值。

```text
$ git rev-parse 17a559bc9
17a559bc9e946f09a6062f33184dc5a09b8c6210
$ git diff --name-only b7f9c61fe 17a559bc9
docs/upstream-customizations.yaml
web/src/app/startupRoots.ts
web/src/app/useAppInit.ts
web/src/app/useRootReads.ts
web/tests/startup-read-order.test.ts
web/tests/startup-roots.test.ts
$ git log --format='%h %s' -1 bf0c36c86
bf0c36c86 fix: 保留项目接续指令并按原动作核对控制回执
$ git log --format='%h %s' -1 4414d940b
4414d940b fix: 按执行代次接续项目任务并核对取消记录与验收提交
$ mindfs status --json | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["role"], d["version"])'
controller v0.5.7-7000-42-gb7f9c61fe
$ systemctl show mindfs -p ActiveState -p UnitFileState
ActiveState=inactive
UnitFileState=disabled
$ systemctl --user show mindfs -p ActiveState -p MainPID
ActiveState=active
MainPID=788029
$ ss -Hlnpt 'sport = :7331' | grep -F '127.0.0.1:7331 ' | grep -F 'pid=788029,'
LISTEN 0      4096   127.0.0.1:7331 0.0.0.0:* users:(("mindfs",pid=788029,fd=45))
$ grep -oE 'assets/index-[A-Za-z0-9_-]+\.js' "$HOME/.local/share/mindfs/web/index.html" | head -1
assets/index-B8fNqgBr.js
$ readlink /proc/788029/exe
/home/xiaokubao/.local/bin/mindfs
$ go version -m /proc/788029/exe | grep -E 'vcs\.|^/'
/proc/788029/exe: go1.26.5
	build	vcs.revision=b7f9c61febf12aa67743630bfe4d6e8da908a6b8
	build	vcs.time=2026-12-30T18:15:02Z
	build	vcs.modified=false
$ sha256sum /proc/788029/exe "$HOME/.local/bin/mindfs"
d45bb10f0faaef990fce2363092533cc41ed9f4e0e90d7b412faa6f65f7d3013  /proc/788029/exe
d45bb10f0faaef990fce2363092533cc41ed9f4e0e90d7b412faa6f65f7d3013  /home/xiaokubao/.local/bin/mindfs
$ MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows --list-targets
home
```

先在原实现跑新增回归，确认失败路径。下列行号属于当时的测试版本。

```text
$ cd server/internal/mindfs
$ go test . -run '^TestProjectCancellationHistory$' -count=1 -v
    project_cancellation_history_test.go:46: seq17→19/20→21: [] 当前任务还在执行中，请等这一轮结束后再发: unsettled_action (ask_7241e7eb8f1984c5): target_events_after_cancellation
$ go test . -count=1 -run '^TestProjectWake(Parked|LateTurn)' -v
    project_wake_fact_test.go:44: missing safe parked wake: []
```

修复后，以下用例使用临时磁盘任务库和受控 Router。用户输入、工具绑定、策略、返修、结算、认领、入箱、消费和预约都进入生产代码。`TestProjectWakeLateTurnToAction` 用一次既有卡指令触发真实返修，从第 6 代进入第 7 代。测试控制 Worker 返回顺序，显式驱动补扫，不等待真实的一个小时。三次回合分别处理用户、早到答复和晚到阻塞。已登记一条合法等待，不推断到期后的外部结果。

```text
$ cd server/internal/mindfs
$ GOMAXPROCS=3 go test . -count=1 -run '^TestProject(Followthrough.*|Observation|ReviewOutboxKeepsOtherDeliveries|WakeParkedUnknownAfterCrash|OwnerBlockLatestNode|WakeLateTurnToAction|CancellationHistory)$' -v
    project_cancellation_history_test.go:66: cancel seq17 (gen2) → queued/retried seq19/20 → cancel seq21 (gen3), approval=execution_unknown claim=unknown
--- PASS: TestProjectCancellationHistory (0.32s)
--- PASS: TestProjectObservation (0.14s)
--- PASS: TestProjectReviewOutboxKeepsOtherDeliveries (0.07s)
--- PASS: TestProjectOwnerBlockLatestNode (0.57s)
--- PASS: TestProjectFollowthroughPaused (0.08s)
--- PASS: TestProjectFollowthroughApprovalReceipt (0.16s)
--- PASS: TestProjectFollowthroughWaitProof (0.11s)
--- PASS: TestProjectFollowthroughOwnerWithoutReviewTable (0.03s)
    project_wake_fact_test.go:238: users=1, gen7 turn_settled processed → seq35 node_blocked → wakes=1, scheduled_check=1, turns=3
--- PASS: TestProjectWakeLateTurnToAction (0.49s)
--- PASS: TestProjectWakeParkedUnknownAfterCrash (0.40s)
PASS
ok  	mindfs/server/internal/mindfs	2.681s
```

| 独立检查 | 覆盖与反例 |
| --- | --- |
| `TestProjectWakeParkedRestart`、`Duplicate`、`Concurrent` | 磁盘库重开补发，重复结算、连续补扫及并发扫描不增加派发，下一代可再触发 |
| `TestProjectWakeParkedRevalidateBeforePost`、`DriftDuringPrompt`、`StaleAtConsumption` | 入箱中断、提示准备期间的换代、同代状态变化、换 Run、归档、暂停均不让旧项进入模型 |
| `TestProjectWakeTaskProjectionLag`、`TestProjectWakeStopScope` | 任务头落后于成功、失败和阻塞时补扫。已封停的 Run 不唤醒 |
| `TestProjectWakeParkedInterruptedBatch`、`TestProjectWakeNoCrossCardStarvation` | 混合批次中剔除暂停项。另一张卡登记失败时仍能处理有效卡 |
| `TestProjectBackgroundDoesNotBlockWorkspace`、`TestDeferredBatchDoesNotBlockAnotherTask` | 用户插话先行，按原事件与新用户版本复核，其他卡独立推进 |
| `TestProjectObservation`、`TestProjectFollowthroughWaitProof`、`TestProjectFollowthroughApprovalReceipt` | 无订阅、暂停订阅均不能建议等待。原验收审批的有效回执推进判断，错配快照不能触发 |
| `TestProjectOwnerBlockLatestNode`、`TestProjectNodeActionAfterBlocked` | 旧裁决、无新事实、直接依赖完成、建议后换代和原写入门禁 |
| `TestProjectReviewDeliveryAuditRepairsOutboxAndRecentMissingEvent`、`TestProjectReviewOutboxKeepsOtherDeliveries` | 复核通知遗漏时补送。坏回执不标为已投，另一条回执只投一次，实际进入项目收件箱 |
| `TestProjectCancellationHistoryGuards`、`TestForceCloseReverseCancelledControl` | 缺代次、错误行、错序、换会话、投递冲突、失配快照、认领和真实后续事件均拒绝 |

### 候选源码与合入预检

工程改动位于 `33039454c`、`e39a84b41` 和 `afb80f520`。以下在任务树执行，`merge-tree` 输出虚拟合并的树对象，不更新任何分支。主线相对开工时在 kanban 包增加了受管会话转交指令的提示及测试。结果只能说明此次预检没有文本冲突，合入版仍应重新验收。

```text
$ git rev-parse afb80f520
afb80f520f5dfe52b7aeec0f0d830a1a7f4fb836
$ git rev-parse main
e7017257da073a4eefbb14ae47cfecde1a0f362a
$ git merge-base main afb80f520
17a559bc9e946f09a6062f33184dc5a09b8c6210
$ git diff --name-only 17a559bc9 main -- server/internal/mindfs
server/internal/mindfs/project_action_selection.go
server/internal/mindfs/router_project_retirement_test.go
$ git merge-tree --write-tree --name-only main afb80f520
e764de21f6d21cd01e3537af8252bdf6fa82ec03
$ git diff --check 17a559bc9..HEAD && echo 'range diff check passed'
range diff check passed
$ make check-upstream
go run ./scripts/check-upstream
· baseline = 9ab957221ee275820e7990017d9283f9fff16509（upstream/main）· 685 组
✓ 全部通过：5310 个 delta 文件被 685 组完整覆盖
```

### Go 全量和竞态验证

在 `afb80f520` 上运行。全量命令保留测试原有的缓存策略，输出中节选关键包并统计全部包。定向竞态测试覆盖 26 个顶层用例，显式禁用测试结果缓存。复核通知的回归用例还等待实际入箱和异步处理结束，以免断言完成时就关闭数据库。

```text
$ GOMAXPROCS=2 go test -race -count=1 -timeout=20m ./server/internal/mindfs -run '^Test(Project(Wake(Parked.*|StopScope|TaskProjectionLag|NoCrossCardStarvation|LateTurnToAction)|CancellationHistory.*|Followthrough.*|OwnerBlockLatestNode|AcceptanceWakeWithoutPendingSweep|BackgroundDoesNotBlockWorkspace|InterruptedRepairRecovery|ReviewOutboxKeepsOtherDeliveries|Observation)|DeferredBatchDoesNotBlockAnotherTask)$'
ok  	mindfs/server/internal/mindfs	113.739s
$ set -o pipefail; GOMAXPROCS=3 GOFLAGS=-timeout=25m make test 2>&1 | awk '/^go test|^ok[[:space:]]+mindfs\/(server\/internal\/(kanban|api)|cli\/cmd|server\/app|internal\/agentskills)[[:space:]]|FAIL|panic:|^# |^    [^ ]*\.go:[0-9]+:|^make:/ {print;fflush()} /^ok[[:space:]]/{ok++} /^\?[[:space:]]/{skip++} END{print "packages_ok="ok, "no_test_files="skip}'
go test ./...
ok  	mindfs/cli/cmd	(cached)
ok  	mindfs/internal/agentskills	(cached)
ok  	mindfs/server/app	(cached)
ok  	mindfs/server/internal/api	(cached)
ok  	mindfs/server/internal/mindfs	262.798s
packages_ok=56 no_test_files=11
```

### 工具与提示约定

```text
$ GOMAXPROCS=2 go test -count=1 ./cli/cmd ./server/internal/mindfs ./server/internal/api -run '^Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|ProjectRouterPromptContract|AllGoFilesStayBelowTheHardLine)$' -v
--- PASS: TestSurfaceInventoryMatchesGolden (0.00s)
ok  	mindfs/cli/cmd	0.017s
--- PASS: TestProjectRouterPromptContract (0.00s)
--- PASS: TestRouterToolSurfaceMatchesGolden (0.00s)
ok  	mindfs/server/internal/mindfs	0.371s
--- PASS: TestAllGoFilesStayBelowTheHardLine (0.10s)
ok  	mindfs/server/internal/api	0.378s
```

### Web 门禁的路径差异

复用同一 package.json 和锁文件对应的现成依赖，单独复制到任务树的忽略目录，避免向主树写缓存。默认命令在此路径下有 4 个文件失败。仓库的 `web/vitest.config.ts` 用两条 glob 指定这四个文件用 forks。用 Vitest 2.1.9 自带的 micromatch 比较绝对路径，含 `.worktree` 时均未匹配，仅在路径字符串中去掉隐藏目录名前的点后均匹配。显式选用独立进程复跑全部文件，未修改 Web 配置或删减测试。正式发布仍须在合入版上通过默认命令。

```text
$ cd web
$ ./node_modules/.bin/tsc --noEmit -p tsconfig.json && echo 'tsc --noEmit -p tsconfig.json exit=0'
tsc --noEmit -p tsconfig.json exit=0
$ npm test
 Test Files  4 failed | 442 passed | 5 skipped (451)
      Tests  4 failed | 1804 passed | 6 skipped | 1 todo (1815)
$ node --input-type=module <<'JS'
import {e as requireMicromatch} from './node_modules/vitest/dist/chunks/resolveConfig.rBxzbVsl.js'
const m = requireMicromatch()
const patterns = ['**/login-entry-split.test.ts','**/{frontend-split,mirror-publish,quick-switch}.test.mjs']
for (const name of ['login-entry-split.test.ts','frontend-split.test.mjs','mirror-publish.test.mjs','quick-switch.test.mjs']) {
  const file = process.cwd() + '/tests/' + name
  console.log(name, m.isMatch(file, patterns), m.isMatch(file.replace('/.worktree/', '/worktree/'), patterns))
}
JS
login-entry-split.test.ts false true
frontend-split.test.mjs false true
mirror-publish.test.mjs false true
quick-switch.test.mjs false true
$ npm test -- --pool=forks --minWorkers=1 --maxWorkers=2 tests/{frontend-split.test.mjs,mirror-publish.test.mjs,quick-switch.test.mjs,login-entry-split.test.ts}
 Test Files  4 passed (4)
      Tests  19 passed (19)
$ npm test -- --pool=forks --minWorkers=1 --maxWorkers=2
 Test Files  446 passed | 5 skipped (451)
      Tests  1818 passed | 6 skipped | 1 todo (1825)
   Duration  247.06s (transform 15.35s, setup 0ms, collect 133.78s, tests 52.99s, environment 319ms, prepare 99.58s)
```

## 适用范围和未证项

- 隔离测试使用临时磁盘 SQLite、真实读写和受控的模型答复。按 #304 和 #315 的事件顺序构造执行，没有读取或修改历史卡的生产数据。具体旧库若缺少代次、会话或输出证据，仍会返回对应拒因。上线后旧停驻事实第一次被识别时可能产生一次补查。
- 验证覆盖订阅补扫、反复扫描、进程上下文和存储重开、异步投递、用户插话、未知结果保留。测试没有杀停真实服务，也未让一小时预约在生产环境到期。存储扫描要读取当前图及停驻节点的结果，未对大型项目做压力测试。
- 工程测试基于任务独立树。开发期间 main 已前进，独审、代码验收、实际合入与合入后的发布验证分别由负责人在 #321 按原回执和必要授权接续。

## 本机发布、恢复和回退预案

- 候选独审和代码验收通过后，由负责人在 #321 核对实际合并提案、审批、落地提交和本地 main。记录干净的合入 SHA、旧版进程与安装文件校验值、静态资源版本、待核实认领和当前 Run。明确重启会中断托管会话，取得本次重启授权。若系统级服务仍在管、存在未核实写入者或无必要授权，暂停发布并报告具体缺口。
- 在干净的合入版重新执行上面 `--list-targets` 预检，仅接受单行 `home`。正式发布另由负责人在获准后使用 `MINDFS_CLI_ONLY=1 bash scripts/deploy-all.sh --no-push --skip pc-wsl,hasee-wsl,fn,windows`，保留 Go、类型检查和 Web 全量门禁。只移除预检的 `--list-targets`，保留排除项和 `--no-push`。该命令会安装并重启，本次工程节点只运行列目标模式。
- 脚本用独立用户单元 `mindfs-deploy-restart.service` 执行本机重启。会话中断后，在独立终端从 `journalctl --user -u mindfs-deploy-restart.service` 和 `systemctl --user show mindfs -p ActiveState -p MainPID` 恢复证据，核对时间窗口、新 PID、7331 监听归属、`readlink /proc/$pid/exe`、运行文件和安装文件的哈希。以 `go version -m /proc/$pid/exe` 的干净 revision 对照真实合入 SHA，用 `mindfs status --json` 核实本机 controller 和服务版本。另对照 `web/dist/index.html` 与安装目录的 bundle 文件名和文件哈希，CLI 模式只能核实安装文件。脚本回执缺失时先查这些证据，禁止盲重发。
- 重新接入原卡后，按原消息、动作号、执行认领、唤醒和节点代次分别核对。已处理的请求沿用原回执，未收件的变化由原订阅补扫，已消费但未确认的请求保留未知，按原审批查 operations 或受支持的 reconcile_action。先继续其他独立项。审批、合入、服务生效和线上业务各依其自身回执判断。
- 无新增表或迁移。若生效版本不符、服务异常或新行为有回归，保留现场，停止后续发布步骤。由负责人按回退审批在持久干净工作树用已核实的上个运行版及对应静态资源重走同一 home-only 脚本和验证，不改 main 历史、不还原业务库。旧版缺少新的停驻补扫能力，回退前后逐项核对未决收件，勿把旧版本解读的历史事件当成新授权。
