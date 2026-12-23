# Project Router 与 Meta-Harness 实施计划｜2026-12-23

> Scope IDs: G-WTQ。Active · 设计收敛，待实施授权。唯一产品依据：[设计基线](../project-router.md)。以下 P0–P8 替代旧派发顺序。R20、全局智能协调、生产迁移与部署不在本轮。

**目标：** 先跑通一个项目跨节点对话、委派、纠偏、等待和交付，再扩展到长期项目管理。复用 Go、SQLite、现有 Runflow 和 React 工作台，不引入第二套执行引擎。

## 实施顺序与通过条件

路径简写：K = `server/internal/kanban`，A = `server/internal/api`。每步先用隔离夹具复现，再改实现，重跑原输入及改动包全套。下列是目标断言，不是已通过的结果。每步独立提交，迁移由一条线串行接入，未通过不得切换实际调度入口。

- [ ] **P0 隔离与基线（旧 T0）。** 对比实施时的 main 与本分支，逐项核对暂停的权限、消息、迁移改动，不直接整批合入。用独立 HOME、XDG、临时库、回环端口、假时钟与假 Harness，禁止生产凭据、线上探针和付费调用。先复核 `e2e/test_lifecycle_isolation.py`、`TestLCIsolation`，再复跑四项 `TestLCBaseline`。拆分 `lcFlipToTarget`，只在对应修复时翻转各自断言。恢复跨包编译、权限映射、迁移计数和定制锚点检查。
- [ ] **P1 项目身份与管理权（T1、T10；R01、R02、R06、R08）。** 从 K/workflow_store.go 的 scope、现有根映射和迁移演练出发，先在副本建立稳定项目关联，再让 Router 和模板共用。保留原 Task、会话、运行快照和来源。统一 agentgw、A、CLI、MCP、远端转发验权。验收同名异项目隔离、跨节点同项目唯一负责人、重复迁移零增量、归属不明不扩权、普通会话接管不产生第二负责人；保留旧绑定供回退核对。
- [ ] **P2 项目对话最小闭环（P1 后；A）。** K/router_types.go 已声明项目范围，但 router_service.go、router_turn_message.go 仍按 Task 查会话。改为按项目定位负责人、按讨论范围取上下文；旧 Task 线程只作历史来源，切换前核实积压消息与在途写者，不允许新旧调度并跑。改 K/router_prompt.md、A/router_runtime.go 和 K/router_tools.go：分开当轮原文、引用与事件，技术重开不重复业务开场，动作与自然语言答复可共存，显式回复不重复展示。补受控只读入口，生产工作交给现有内置单节点。用 #228 合成回放：用户纠偏夹在两次超时和重投之间，原文可见、未处理指示保留、已合并不再派合并，删除仍需审批。
- [ ] **P3 投递与控制（P2 后；T2–T4；R03、R04、R11、R12）。** 复用 K/message_queue.go、router_instruction_recovery.go 和 activity_route_send_interrupt.go。保存请求后核实最新约束、目标代次和回合，再限时中断、确认、投递。改 A/http_session_message.go、http_local_agent_escalate.go：按逻辑身份路由而非解除任务隔离，普通消息不强制 yield。验证同文新请求保留、重放不重复打断、结算后零误中断、重启零过期派发、跨任务 Worker 和反向打断被拒、取消后迟到回调不复活，终态管理不开工。
- [ ] **P4 持久等待与交接（P3 后；T5、T6；C、R13–R15）。** 扩展 K/router_event_lifecycle.go 预约和事件恢复，技术等待不走 NodePark 用户问题。修正 K/service_turn_settled.go 等预算跳过路径：无效事件可丢弃，有效责任延后可找回。登记时核对已发生变化，处理后核对接续证据；无变化不调用模型。将 A/usecase/session_switch_hint.go 的可选提示改为自动增量交接，session_runtime_ctx.go、CLI、MCP、内置 Skill 同步能力。模拟三作业任一完成、断网、换 Run、用户插话、通知入队后崩溃；其余观察仍有效。长对话往返切换只说「继续」，旧禁令、附件缺失、未提交文件、待回复消息均正确处理，旧写者不可继续，无重复计算。
- [ ] **P5 验收与归档（P3、P4 后；T7–T9；R16–R19）。** 修改 K/service_completion.go 与 workflow_completion_guards.go，复用证据而非固定补做。核对 service_archive.go、service_state_moves.go、workflow_executor.go 三处 maybeAutoFinishWorktree 调用，消除仅凭终态或归档触发的代码操作。翻转假待办和未合并重复阻塞基线；必要训练未结束仍不能完成。验收批量部分失败独立恢复、专属会话来源可追踪、共享会话和手动归档不受影响。
- [ ] **P6 模板与动态执行（P1 后可准备，接入依赖 P3；T10–T13；R05–R10）。** 保留 K/activity_service_dispatch.go 单节点路径，改 workflow_publish.go、workflow_store_sync.go 和 controlsync/domain_workflows.go。验收自动优先续接、禁用不扩图、指定不偷换；同一运行调整不改模板，复用不携带现场隐私；项目保存免全局审批、全局审批绑定内容、离线冲突保留双方、旧删除不复活。
- [ ] **P7 工作台与资源（P2 后可做界面，接入依赖 P4–P6；B、E、T14）。** 基于 web/src/app/useWorkspaceBoard.ts、useTaskBoard.ts、useTaskComposer.ts 共享项目消息、Task 和成果，仅增 Goal、Stage。验证首次加载、浏览不调用模型、聚焦与退出、分屏和移动端草稿。用冰晶研究合成数据验证任务全部成功但阶段目标未达、负面结果有效、改道保留基线和证据。调度端模拟两项目争同一 GPU、同一工作区和独占计时：不能重复授予，释放后再派，保留交互；不设 Worker 数量上限。额度耗尽不自动换 Harness、降级或付费；用户切 Router、Router 切 Worker。
- [ ] **P8 贯通验收（全部完成后；D、T15）。** 虚拟时钟从睡前到次晨：阶段切换、局部缺授权、独立工作继续、训练失联后恢复、额度恢复、资源释放补派、途中改向。分别验证八点汇报仍继续与八点截止不再推进，已有外部作业不被误杀。查总览能追到原始证据，每项有效委托均可定位负责人和下一步；无重复开工、越权、无变化模型巡视或失管。真实 Harness 主动调用能力需另获授权验证，模拟通过不等于真实通过。

## 验证与交付

逐步运行 `go test -count=1 ./server/internal/kanban -run '^TestLC' -v` 和对应包测试；集成运行 `go test -count=1 ./server/internal/{agentgw,api,controlsync,kanban} ./cli/cmd`、`npm --prefix web test`、隔离实例的 `.venv/bin/python -m pytest -q e2e/test_lifecycle_isolation.py e2e/test_kanban_archive.py` 及新增场景。核对实际用例数、事件与副作用次数。变更工具面同步两份 surface golden、文档与定制清单，提交后跑 `make check-upstream`。逐项核销旧 §18–19、§23–24 和下方 T0–T15 的验收覆盖，更新源码引用后再归档旧计划。回退先封调度并核对在途副作用，不重放旧指令，不回滚用户成果。

---

## 历史附录：原 T0–T15 复现与测试线索

以下全文保留旧编号、命令和当时的执行记录，供代码引用。旧分工、步骤、接口设想及审批口径不再作为实施指令。

**Goal:** 普通会话都能接管授权范围内的任务。执行错误优先在原会话纠正，完成只看约定交付，归档不会触发代码操作。

**Architecture:** Task 保存目标和最终结果；Runflow 保存本轮独立执行图；Node 持有当前会话绑定；Workflow 只提供可复用定义。Router 判断意图，服务端裁定权限、执行条件、消息归属和并发；Web、CLI、MCP 共用业务入口。

**Tech Stack:** Go、SQLite、React/TypeScript、Vitest、隔离 E2E。

**Spec:** [Project Router 与普通任务生命周期](../project-router.md)。[原计划](2026-12-19-router-led-lifecycle.md) 第 18、19、23、24 章仅作历史与验收参考。R20 定时任务暂缓，S13 另行授权。

## Global Constraints

- 不加主控角色、任务状态或看板分类。只用 pending、running、success、cancelled。只要系统仍可自主推进，包括等待训练、资源或网络，保持 running。等待用户是有效待办的展示，不是新状态。
- 用户明确的范围和禁止事项跨重启、换绑、转交有效。禁止重跑不能被旧消息、恢复或换会话绕过。请求重送、会话续接、重新计算是三个不同操作。
- 项目内可逆动作按授权直接执行；身份、归属、当前轮次、状态、证据和写入互斥始终检查。不可逆操作、丢弃成果、权限/账户/密钥变更、停服务、付费和外发等保留用户决定权，Agent 不代批。
- 一个持久独立工作树，开工记录路径、HEAD、`git worktree list --porcelain` 和磁盘余量。共享文件单一写者。生产数据不作测试夹具；不操作线上服务，不推送，不部署。模拟外部作业和模型，不发真实付费请求。
- 保留 WS 单读异步派发、中断超时、控制面与数据面分离、跨节点增量合并。接口退役须先迁移消费者；历史兼容只在读入和迁移边界。

## Review Focus

1. 重启重投旧指令与新禁止条件竞争：不得启动旧计算（T3）。
2. 中断时原回合自然结束或换绑：新消息不丢、不误伤下一回合（T4）。
3. 用户取消后迟到成功、心跳和恢复同时到达：不复活（T2）。
4. 验收期间新增要求或仍有写者：避免过早完成，也不因旧消息反复退回（T7）。
5. 离线旧副本携带过期批准重连：不能覆盖全局、跨项目泄漏或复活已撤下定义（T12）。

---

## 起点、分工与执行顺序

以 `6dffd9be` 为定位基线，不回退更新的实现。已有 `RouterArchiveCurrentTask` 内层测试、队列幂等键、心跳抑制、会话绑定、PendingAsk、完成报告、Workflow 同步与迁移演练；这些是复用点，不代表端到端验收通过。旧行为须调整：忙时中断先于可靠保存、终态管理被挡、归档触发收尾、完成守卫无条件检查合并、项目保存沿用发布审批。新增重点是可恢复的中断投递、指令失效、归档来源、项目映射和批处理。

| 批次 | 交付 | 依赖 |
|---|---|---|
| 0 | T0 基线与隔离 | S0、S11 先行 |
| 1 | T1 权限、T3 消息、T10 项目身份 | T0 后分线；共享迁移由主线按顺序接入 |
| 2 | T2 生命周期、T4 纠偏、T5 恢复、T6 待办 | T1→T2；T1+T3→T4；T2+T4→T5→T6 |
| 3 | T7 验收、T8 收尾、T9 归档与批量 | T6→T7→T8→T9 |
| 并行线 | T11 保存、T12 同步、T13 复用 | T1+T10→T11；T11+T6→T12；T11+T5→T13 |
| 集成 | T14 全入口、T15 全链路 | 普通任务线与 Workflow 线均通过后汇合 |

以下 `K` = `server/internal/kanban/`，`A` = `server/internal/api/`，`C` = `server/internal/controlsync/`，`W` = `web/src/components/task/`。接口名为拟新增或收敛的内部契约，不要求复制已有同义实现。

**每个 T 的执行规则**：先在所列主包的 `lifecycle_<主题>_test.go` 新增所列测试，跨包另测真实入口；再运行 `go test -count=1 ./server/internal/kanban -run '^TestLC' -v`，其他包替换为对应包路径。确认目标断言先红，已有能力先绿则记录复用并补缺口，不故意破坏。最小实现后重跑同一测试和改动包全套，必须看见目标测试执行且 PASS。Web 每项在 `web/tests/` 增加对应主题的 Vitest 用例，运行 `cd web && npm test -- <测试文件>`。每项绿后记录测试、提交和剩余问题，显式路径独立提交，中文 Conventional Commits + `Scope: G-WTQ`，同步登记新增路径与回归锚点。不得以命令退出 0 但无匹配用例代替验证。

### T0 基线与隔离｜S0、S2、S11

- [ ] 跑 `go test -count=1 ./server/internal/kanban -run 'Test(TaskHealthSweep|RecordRouterStep|RouterArchiveCurrentTask|LegacyMigrationDrill|RunflowPatchCondition)' -v`。按旧矩阵 A–E、G 标出已覆盖、失败、缺测；检查当前分支与 main 差异，不重复开发已有修复。
- [ ] `K/legacy_migration_drill_test.go`、`K/router_s1_lifecycle_test.go`：补 `TestLCIsolation`，断言源库只读、禁止生产路径、重复执行无新增残留。隔离 HOME/XDG、端口、临时根和凭据，关闭 DB、监听和后台协程后再释放夹具。
- [ ] 用合成事件复现：结算误中断、重启重算、pending 假阻塞、未合并反复阻塞。保留模拟时钟、虚拟作业和调用计数，后续用同一输入复测。基线失败与新回归分列。

#### T0 核查记录（2026-12-23）

从 `bae32d65` 开工，工作树 `/home/xiaokubao/projects/mindfs/.worktree/lifecycle-1223`，分支 `feat/lifecycle-1223`，初始可用 18 GiB。与 main 分叉后 main 另有节点绑定面板和 Live Compact 改动，T14 集成时保留。以上基线命令通过；另跑 S12、MessageQueue、PendingAsk 合计 55 个顶层测试通过。以下仅列实测覆盖，其余编号待 T15 逐条核销。

| 原矩阵 | 已验证的基线 | 缺口与后续 |
|---|---|---|
| A | 未启动、迟到成功、条件修复、孤儿收敛 | 外部等待仍进行中，取消竞态 → T2/T6 |
| B | FIFO、同会话串行、绑定版本、队列重启 | 过期指令与中断窗口 → T3/T4 |
| C | 多节点合并提问、断线恢复、执行未知防重放 | 已失效待办与跨轮接管 → T1/T6 |
| D | 无变化心跳、终态 Step、关闭会话 | 预算保留与纠偏优先 → T4/T5 |
| E | 注册表路径恢复 | 未合并仍阻塞交付 → T7/T8 |
| G | 只读副本迁移、断点续迁、拒绝链接覆盖 | E2E 进程继承凭据已由 `7502a012` 修复；两级定义迁移与资源复测 → T10/T15 |

### T1 权限与跨会话接管｜R01、R02 · S6、S10

- [ ] `server/internal/agentgw/policy_test.go`：`TestLCActionMatrix` 表驱动比较普通会话、当前任务 Router、范围内外 Worker、远端转发；同一保护动作不得因角色免审，未知写操作测试失败、运行时拒绝。
- [ ] 在 `server/internal/agentgw/policy.go` 及 `K/router_action_authority.go` 复用同一操作分类，权限判断与合法性检查分开。`A/http_local_agent_tasks.go` 返回 `actions[]:{kind,allowed,approval_required,blockers,next}`，提交时重查而非信任查询快照。
- [ ] 验证 A 创建、B 读目标/决策/成果并调整、C 验收，无需抢占原执行。两个客户端持旧版本修改，后提交者刷新而非覆盖。跨账户拒绝，跨节点本身不加审批。

### T2 终态管理与取消｜R03、R04 · S2、S3

- [ ] `TestLCTerminalRound` 走完整用户回合：完成或取消后归档、取消归档、总结、修改标题标签均启动 0 个节点；只有明确继续才开新执行轮。`TestLCCancelFence` 注入迟到结果、重复取消、未响应进程。
- [ ] `K/activity_route_apply.go`、`K/task_store_router_guards.go`、`K/workflow_runtime_router_cancel.go`、`K/router_prompt.md`：限定终态管理动作白名单。区分节点中断、停止本轮、取消任务；取消事务先封调度并推进轮次，再有界中断和对账。未确认停止的进程单列说明，保留所有成果。
- [ ] 验证只停一个节点不影响独立节点，停止本轮仍可安排下一轮；用户和 Router 同时取消只生效一次。

### T3 可靠消息与请求去重｜R11、R12 · S2、S4

- [ ] `TestLCIntentReplay`：同请求三项动作前两项已成功，只续未完成项；同文两次新请求执行两次。重启前新增「只交付、禁止重算」，重启后旧派发计数为 0。
- [ ] `K/message_queue.go`、`K/message_queue_store.go`、`K/router_tool_replay.go`：复用 `Enqueue(ctx, QueuedMessage)`；稳定键取任务、执行轮、请求 ID、逻辑动作和目标，重投不换键。同一请求中合并重复等价动作，不按正文跨请求合并。记录最新约束、取代关系、绑定代次及结果依据，旧记录无可靠归属先核实。
- [ ] `K/message_queue_delivery.go`：领取、发送前、回执落库时核对版本。已完成返回旧结果；未知先查接收端与实际产出，不能确认不重放。确认已收不等于已处理。验证发送后崩溃、离线恢复、同会话串行和多目标独立回执。

### T4 不中断正常工作，及时纠偏｜R12 · S4、S9

- [ ] `TestLCInterruptDelivery`：假传输驱动真实中断，覆盖自然结束、超时、换绑、中断后崩溃、明确停止与正常训练并行。断言只打断目标回合，纠偏先于旧工作，外部作业未被误停。
- [ ] `A/http_task_messages.go`、`A/ws_task_messages.go`、`K/activity_route_send_interrupt.go`：统一 `mode: auto | interrupt | queue`，默认 auto。任务留言交 Router，可指定单个或多个节点。明确控制走优先通道，不等模型；对象不明先定位。auto 按延迟损失与中断代价决定：查询自己回答、普通补充及时追加或排队、错误方向尽快纠偏。不可中断写入先挡后续动作，到安全点交接。
- [ ] 先保存再核验目标，限时中断、确认、原会话优先投递。已自然结束直接送达；已换绑核实接替者；未知保留消息对账，不能盲发两次。无可靠追加回执不得旁路重复发送。结算事件只修正投影，不凭 running 打断。
- [ ] `W/TaskMessageInput.tsx`、`web/src/hooks/useTaskMessageSend.ts`、`W/ConversationView.tsx`：主按钮「发送」，菜单「打断并发送」「排队发送」。消息旁显示已排队、已送达、已接收处理或投递失败；证据不足不显示处理成功。验证刷新、断线、部分目标失败和快捷发送。

### T5 续接、救援、重启｜R11、R13、R14 · S1、S3、S5

- [ ] `TestLCResumeInPlace`：十组已完成八组，恢复仅做剩余两组；禁重跑时同一约束跨重启与换绑。`TestLCRecoveryRace`：旧写者未退不接管，旧回调不能覆盖新结果。
- [ ] `K/workflow_session_binding.go`、`K/workflow_recovery_recheck.go`、`K/router_turn_recovery.go`：统一 `resume_node`。先查会话、实际进程、外部作业和产出；已完成补结算，活跃则接管或等待，原会话能用就发继续或调整要求。原会话不可恢复才凭恢复点换绑，保留历史；仅成果无效或无法复用且授权允许时重做必要部分。空会话核实无消息、附件和绑定后仅可回收。
- [ ] `K/router_task_health.go`、`K/router_event_store.go`、`K/router_brief_cap.go`：无变化退避且模型调用为 0，新证据或预约到期唤醒；预算耗尽保留有效事件。验证配额耗尽不空转、重复中断事件只处理一次、终态不复跑、简报不重复携带全量历史。

### T6 进度与用户待办｜R15 · S3、S6、S9

- [ ] `TestLCProgressNotAsk`：训练、GPU 等待、网络恢复、技术调查均 `running` 且用户待办 0；同一进度不重复发送。用户决定或授权确实必需才展示「等待用户」。
- [ ] `K/task_pending_list.go`、`K/workflow_recovery_projection.go`、`W/TaskPendingAskCard.tsx`：技术求助交 Router，进展仅写任务对话。取消、换轮、方案变更后核实待办有效性并保留失效原因；已领取执行先查结果。验证用户和 Router 同答只生效一次，断线后有效卡片仍在。

### T7 目标导向验收｜R16 · S8

- [ ] `TestLCGoalCompletion`：只读结论、负面研究结果、替代方案、已验证修复可完成；只要求启动训练与要求训练报告分开测。必要作业未完、关键错误、有效新要求、未受控写者必须阻塞。
- [ ] `K/workflow_completion.go`、`K/workflow_completion_guards.go`、`K/service_completion.go`、`K/service_completion_verifier_turn.go`：先读当前约定、成果、转录及匹配版本的测试结果；已有结论由 Router 转述，缺摘要自行整理，状态滞后先校正。过期消息、旧失败、非必要节点不阻塞。无明确要求不追加格式、报告、重复测试或独立复核。
- [ ] `K/service_completion_event.go`：同一实质缺口且无新证据不重复派单。提交完成前复核目标版本、消息游标和写入事实；新要求先处理。验证 pending 假阻塞自动消除，必要交付确实缺失才补做。

### T8 独立代码收尾｜R16、R17 · S8

- [ ] `TestLCFinishIndependent`：已保存且通过测试的开发任务可在未合并时完成；明示合并或部署则必须验证目标事实。合并成功但拆除失败不反转完成，不重复合并。
- [ ] `K/workflow_completion_guards.go`、`K/service_worktree_auto_finish.go`、`K/service_worktree_merge.go`：移除无条件合并门。按执行结束事件和既有授权独立收尾，核对 Git 事实，保护未提交成果及他人改动；已合并、干净、无写者且不会再调度才允许自动拆除。沿用 Close→搬文件→换绑定并推进游标→清归属。冲突或暂不可处理写对话，不新增状态。

### T9 归档、恢复与批量管理｜R18、R19、R17 · S8、S9

- [ ] `TestLCArchiveOwnership`：批量归档六项产生 0 次 Git 操作；仅任务专属 Router/Worker 联动。手动归档、共享、普通管理会话保持不变，重复及部分失败可恢复。
- [ ] `K/service_archive.go`、`K/task_store_archive.go`：人工和自动归档均不调收尾。持久化来源、会话和归档批次；取消归档仅撤销对应联动，重新核对手动变化，不恢复执行。缺旧来源不猜测。
- [ ] `W/TaskBoardToolbar.tsx`、`W/TaskBoardView.tsx`、`W/useTaskDetailPanel.ts`：多选与自然语言共用固定清单 `(node,project,task_id,action)`。归档、取消归档、取消各自校验；运行中归档跳过。验证跨节点同号、离线、重试仅失败项、已归档深链和成功节点增量刷新。

### T10 项目身份与旧定义迁移｜R06、R08 · S2、S7

- [ ] `TestLCWorkflowIdentity`：同名异项目隔离、异路径同项目共享、改名迁移不丢失；缺映射仅来源可见，不解释为空根全局。
- [ ] `C/domain_workflows.go`、`K/workflow_publish.go`、`K/legacy_migration_drill.go`：用稳定项目 ID 映射节点本地根，显式区分 project/global。迁移保留单份、合并相同内容；草稿不同则保留可用定义并生成独立项目副本，来源不明仅原所有者可见。保留历史及运行快照，不自动提升全局。
- [ ] 在副本上中断续迁、重复迁移，逐条比对来源映射、内容、历史可读性与副本数；发现歧义停止传播，不覆盖源库。

### T11 保存与全局审核｜R05、R09 · S6、S7

- [ ] `TestLCWorkflowSave`：项目新建、修改、重命名、另存立即可用；同名不静默覆盖，另存生成新 ID。全局复制到项目不改原件，反向写批准前不可见。
- [ ] `A/http_local_agent_workflows.go`、`K/activity_route_workflow_publish.go`、`K/pending_ask_workflow_publish.go`：按目标作用域统一分派。全局新增、修改、提升、撤下绑定来源、目标、内容摘要和基线，显示差异及影响面。拒绝不变，过期不能写，重复批准只写一次。导入和改名走相同检查，本项目隐藏全局引用不撤下原件。

### T12 离线同步与冲突｜R07、R09 · S7

- [ ] `C/domain_workflows_test.go` 新增 `TestLCWorkflowReconnect`：离线双写、撤下后旧节点重连、过期批准、重复投递、不同项目同名。断言无静默覆盖、无越权同步、无复活。
- [ ] `C/domain_workflows.go`：保存后自动分发，离线保留本项目变更，重连按定义 ID、基线与删除标记对账。保留双方内容，可证明独立的变更合并后再验证，互斥业务选择交用户；全局修改一律重走内容审核。区分已保存、待同步、冲突，仅显示在定义处。授权节点同步不再询问。

### T13 Runflow 复用与动态编辑｜R10 · S3、S7

- [ ] `TestLCPortableRunflow`：另存后在新任务运行，检查图、职责、分支、重试约束、验收与能力要求保留；嵌套参数、提示词均不得夹带凭据、会话、结果、私有数据和机器路径。
- [ ] `K/workflow_runflow_save.go`、`K/runflow_edit.go`、`K/router_tools_specs_runflow_save.go`：白名单提取并参数化，无法安全剥离则阻止保存并指出字段。复用 T11。启动前校验模型、工具、目录、资源，缺项列替代方案。运行图独立快照，调整条件和依赖先校验环与版本，切图阻止旧调度，不反写定义。

### T14 全入口一致｜S9、S10

- [ ] `TestLCSurfaceParity`：同组授权、恢复、消息、保存和批量用例通过 Web API、CLI、MCP、Router、远端转发比较实际效果。覆盖无 TTY、过期身份、占位工具名、废弃参数及越权目标。
- [ ] `cli/cmd/agent_cli_task.go`、`cli/cmd/agent_cli_workflow.go`、`K/router_tools_specs.go`、`K/router_prompt.md`、`W/WorkflowDraftEditor.tsx`、`W/WorkflowOptionList.tsx`：同步新契约、内嵌 skill 与帮助，普通任务隐藏内置执行细节；用户只见保存、另存、使用及两级范围。更新两份 surface golden，审查差异后移除旧运行入口。
- [ ] `go test -count=1 ./cli/cmd ./server/internal/kanban -run 'Test(SurfaceInventoryMatchesGolden|RouterToolSurfaceMatchesGolden|LCSurfaceParity)' -v` 三项均实际执行通过。

### T15 集成验收与交付｜S11、S12

- [ ] 在隔离实例按旧 §19 全部六组逐行核销，A04 以 running 为准，B04 只恢复有效消息，E 组不默认要求合并。记录每个编号对应测试、结果、阻碍，不能仅凭单测推断跨端通过。
- [ ] 新增 `e2e/test_task_lifecycle.py`，逐例独立执行：模糊目标拆解完成、动态改图续接、多节点只问一个业务问题、重开原节点原会话修复、成功流程跨任务复用。另测跨会话接管→纠偏中断→重启禁重算→验收→批量归档恢复，检查真实消息顺序、会话 ID、作业次数、任务状态和 Git 事实。
- [ ] `go test -race -count=1 ./server/internal/kanban ./server/internal/controlsync -run TestLC`；`go test -count=1 ./...`；`cd web && npx tsc --noEmit && npm test`；仓库根 `python3 -m pytest e2e/test_task_lifecycle.py`、`git diff --check`、`make check-upstream`。逐项检查退出码、跳过及失败，复跑原复现路径，核对临时空间无持续增长。
- [ ] 汇总 S0–S12 和 R01–R19 的提交与验收证据。仍有实现缺口保留 Active；实现全部完成后按目录约定归档，更新路径、锚点及 PLAN_HISTORY。生产迁移、部署与 `e2e/live/` 线上核对单列授权，隔离结果不等于线上生效。
