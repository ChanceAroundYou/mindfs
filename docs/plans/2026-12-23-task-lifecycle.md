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

## 工程拆分与接口（拟议，未实施）

每个编号是可独立派发的交付单元。先写下列同名 `TestLC` 前缀用例（Web 用 Vitest），复现失败路径后接入最小实现，再跑相关包与同一故障输入。后一个单元消费前一个已通过的契约，不凭模拟接口宣布集成完成。新表、方法名均为建议；同义能力优先扩展，禁止另建任务状态机。旧附录仅供回放，不继承其授权、并发限制或执行顺序。

### P0 — 先把旧行为和在途改动分开

- [ ] **0a 基线。** 在持久工作区核对 HEAD、main、磁盘、工作树和逐文件差异。按 `git diff` 与未跟踪清单区分 HEAD、暂停实现和新计划；不借用父环境凭据、不清理别人的改动。先跑隔离用例，确认后端环境白名单、生产路径陷阱、数据库关闭及端口释放，再用合成库跑 `BaselineSettlementMisInterrupt`、`BaselineStaleInstructionRedispatch`、`BaselinePendingFakeBlock`、`BaselineDeliveredUnmergedRepeatBlock`。记录打断、派发、补做和对话次数；旧行为绿不算修复。
- [ ] **0b 集成起点。** 对 `agentgw/policy.go`、`actionclass`、A/lifecycle_action_matrix_test.go 复核不可比较字段、工具注册查询与动作遗漏；对 controlsync 与迁移演练按实际来源逐行核对合并数，不能只改预期。先确认 `operator_identity_required` 仍受测试保护，再修 G-WQ 失配。队列草稿按 3a 核定，不把未完成的表迁移带入发布。若旧草稿阻塞编译，在持久隔离副本从已提交基线逐组移植，原件保持不动。验收：跨包可编译，已纳入的每组测试通过，未纳入项逐条映射后续编号。

### P1 — 每一类事实只认一个写入方

- [ ] **1a 项目映射。** 控制端在 `server/internal/controlsync` 增加项目关联域，复用 Store 的版本、增量与删除记录，只同步标识和必要关联，不广播对话。主控分配稳定 project_id，活动映射 `(node_id,root_id) → project_id, revision` 唯一。核对根实例未被复用；无可信关联时先作独立项目，候选只展示，不按同名、路径或同仓自动合并。关联、解绑涉及权限变化先审批，迁移不授予访问。`ProjectMap`：同根名两节点隔离、重复导入、根重建、旧版本迟到、断网解绑均不串项目。
- [ ] **1b 执行归属。** K/task_store_migrate.go 使用设备库，不能把 root 当成数据库隔离。Task、Runflow、Node、工作区和执行事件保留在原节点，引用始终带节点和根。主控维护项目负责人、工作上下文索引及项目决定版本；本地写入事务同时记待转发引用，跨库只靠稳定请求号、目标收据及断点补传，不假定分布式事务。`ProjectOwnership`：断开主控时保留已授权的本地计算和观察，可记录留言并显示尚未送达，不另选 Router、不靠旧缓存发起新项目动作。明确停止在可达目标就地验权，离线目标未确认不能报已停。
- [ ] **1c 授权。** 由服务端从受管身份解析 actor、有效委托和目标，不信任提示或客户端角色。所有入口共享同一动作校验，目标端执行前再次核对项目关联、委托代次、作用域和实际后果；审批绑定主体、目标、动作、参数及版本，重放不能二次执行。`AuthorityMatrix`：覆盖普通接管、手建任务、越界读取、伪造来源、跨节点、终态管理及 R02 七类边界。内部授权消息不等于允许外部发布。

**跨节点提交边界（1b/1c、3b 共用）。** 先做单节点闭环，再用两个独立设备库和可丢包链路验证。项目决定在主控按版本条件写入；执行节点在领取、实际开始前核对权威版本及本地停止标记。断网不能取得新授权时不开始新副作用。已获准且在途的动作不能保证瞬时撤回，停止要求先记为未确认，目标落地后回执，重连先同步禁令再消费积压。收到新要求时失效的是旧动作资格，不删除历史消息。用同一动作号查询目标收据；无法判定外部效果时冻结该项自动重发并交负责人调查。验收覆盖授权后断网、断网期间取消、普通接管与旧决定竞争。

**授权提交点。** 查询版本不是授权。目标先登记准备记录并锁定实际资源，主控在同一事务内比较决定版本、有效委托、禁令和审批，按动作号一次性提交执行许可；取消和提交按同一任务排序。取消先提交则启动次数为零；许可先提交即计入在途，不能声称已撤回。许可绑定目标、执行实例和本次连接，不能跨断线重用。目标将本地停止与启动串行化，启动前若已收到停止或发现断连则放弃并回报；已启动或不明则核对进程与结果，不能补发第二次启动。`GrantRace` 用屏障卡在准备后、许可后、进程创建后，交错撤权、断网和重启，逐处检查启动数、停止回执和资源归属。

- [ ] **1d Worker 执行边界（2c、3c 前置）。** 对 `server/internal/agent` 各适配器逐项实测原生 Shell、文件、网络、凭据、MCP、子代理和后台进程。管理接口验权不覆盖原生工具。受管写入限定在隔离工作区，宿主敏感路径、外发、服务控制和计费凭据默认不可直达；需审批的真实操作经受控入口，不能仅靠命令文本识别。子进程继承相同或更窄的能力，按委托追踪写者，撤权时关入口、隔离旧写者并核实，无法证明隔离前不得换绑写入。`WorkerBoundary` 用临时文件、假外发与假审批验证原生工具和子代理不能绕行。按适配器实际配置和职责验收：只读通过、写入未通过时只派只读工作；连只读都无法保障时不派受管工作。配置变化后重新核验受影响的职责，未验证前不得沿用旧结论。

### P2 — 一位负责人，多条可独立恢复的对话

- [ ] **2a 上下文与工具。** K/service_router.go 当前按 root 找服务，router_session_store.go 冲突键为 `(scope,owner_id)`。主控按 project_id 唯一定位负责人；项目范围的 owner_id 使用稳定上下文键（项目主对话或项目内工作范围），另有项目归属索引，不给每个 Task 新建负责人。K/router_service_sessions.go 的 turnGate、A/router_runtime.go 的 session key、工具绑定、闲置回收和转录查找一起改键。每个上下文串行，跨上下文可并行；工具绑定捕获本次 turn 和授权范围，过期调用拒绝。`ContextIsolation`：同时讨论甲、验收乙、接收丙纠偏，工具、回复、归档互不串线；两个上下文都修改甲时只接受仍符合最新版本的动作。
- [ ] **2b 消息与答复。** A/http_task_messages.go → K/task_message.go 保留既有入口，项目主对话不造空 Task。保存原文及附件引用，去空白只用于校验；按来源和顺序关联多条时间线，不复制为新指令。将 K/router_turn_message.go 的业务开场与技术重建分开；A/RunRouterTurn 分离当前用户输入和带来源的背景，超长内容可分段核对，不静默截掉未处理要求。K/router_tools.go 及用户、事件、修复回合分开落答复与动作，用回复标识消除同一次显式发送的重复投影，保留同文新回复。`Router228`：工具成功而回复超时只补缺项；事件静默不制造空决策循环，用户问题未答不得被事件覆盖。
- [ ] **2c 只读与委派。** 扩展 K/router_tools_specs.go：按授权对象读取文件片段、Git 差异、日志、会话和资源，限制根、符号链接、大小、敏感内容及跨项目引用。仅开放固定只读操作和管理工具，禁止任意命令、写文件及以通用会话转发绕过。逐适配器验证工具策略、工作目录、内置工具及外接工具；不能执行同等限制则不开放该 Router 配置。`RouterReadBoundary`：授权日志可读，越界和任意写被拒，正式撰写经单节点 Worker 完成。

### P3 — 投递与动作分开确认

- [ ] **3a 队列。** K/message_queue_store.go 已有任务级幂等与 ConfirmConsumed。复用事务入口；无 Task 的项目或普通会话按授权会话范围建立收件索引，不伪造 task_id。请求号由发起端生成，重传沿用；同号不同内容拒绝。接收端入库后才回执；记录送入哪个 turn，消费与实际处理分别取证。离线重发前查收据。`MessageReplay`：发送成功但回执丢失、回复先于等待登记、跨节点重复投递、旧目标换绑、终态撤权均不重开工。积压 unknown 逐项查原记录，不能一律转用户待办。
- [ ] **3b 顺序与打断。** 项目端先记用户变化序号；有较新未解释的相关要求时，先交 Router 判断，再允许冲突动作。目标端按任务核对预期版本、绑定代次和有效决定，普通会话操作也推进版本。动作以决定号和动作序号记录；外部效果不明先查证，不能靠换请求号重试。K/activity_route_send_interrupt.go 在持久保存后核对当前回合，限时中断，等待结算后复核再投；区分持久 turn_id 和进程内代次。`InterruptRace`：自然结束、换绑、旧指令重放、用户强制排队、Worker 反向打断分别断言调用次数。
- [ ] **3c 取消。** 在 K/service_state_moves.go 与 workflow_executor.go 的调度入口先封对应范围，撤销未发起的动作，再核实已在途效果。取消 Task 同时撤销 Worker 身份、等待投递和写权限；外部计算未停止则保留事实和资源占用，不唤回旧 Worker。`StopScope`：分别测试中断、取消节点、停止本轮、取消任务、外部作业控制，迟到完成不能复活，管理动作不重启。

- [ ] **3d 用户直接干预。** A/http_session_message.go 与 WebSocket 的人类消息入口共用受管会话检查；直接发给 Worker 的原文只保存一次，关联 Task、委托代次与用户身份，同事务记 Router 待通知引用并推进本地输入版本。保留原会话对话，Router 获知干预而非再次派发原文。明确停止立即走控制路径；其他消息待判断影响范围时拦住冲突的新动作，不阻塞独立工作。`DirectIntervention`：断线期间用户禁止重跑，旧派发先到本地也被挡，重连补送一次，纯咨询不改变委托。

### P4 — 同一套接续证据覆盖重启与换 Harness

- [ ] **4a 等待。** 在责任所属节点持久化等待号、责任引用、观察源与 Run 标识、条件、已见位置及后续目标。登记先保存再查当前快照并补读登记窗口，不能漏掉即时完成。复用 K/router_event_lifecycle.go 的认领、到期与回收；条件命中和待投递引用同事务，按等待号、源和变化版本去重。任一触发只结算对应条件，全部满足跨重启累计。消息可不等，短等退出不撤销持久等待。`WaitSet`：假时钟覆盖同时完成、先完成后登记、重复事件、提前异常、暂停期间变化和取消后迟到。
- [ ] **4b 观察与恢复。** 本地任务用事件，外部状态用授权只读适配器及低频退避核实，不能仅凭 PID、空文件或失联判成功。区分心跳过期、观察器故障、检查点、Run 变化和明确失败。恢复时核对 K/router_event_store.go 的补偿路径、service_turn_settled.go 的预算与 workflow_node_quota_hold.go：只重投缺失环节，原动作号不变。`ResponsibilityGap`：注入写入后、认领后、送达后、动作后四处崩溃；扫描未结委托和到期未处理记录，无责任人时交项目 Router 核实，普通会话回原授权会话，不跨权接管。无变化模型调用为零。
- [ ] **4c 交接。** A/usecase/session_prompt.go、session_switch_hint.go 和 session_turn_registry.go 在启动、压缩、切换时组合当前权威事实、近期原文、未处理消息与历史索引，游标不代替已加载证据。换绑先阻止旧会话新动作，核实未提交改动、私有后台进程及写者，确认安全后推进代次再投递；等待指向逻辑责任而非旧线程。原生恢复失败不改 Harness。`HandoffRoundTrip`：普通会话、Router、Worker 分别跨 200 个正文块往返，覆盖附件缺失、旧线程不可达、切换间收到结果、禁止重跑与额度耗尽；检查实际输入、历史读取量和输出动作，不迁移凭据或私密推理。
- [ ] **4d 能力发现。** A/usecase/session_runtime_ctx.go 按身份列真实可用入口和时机，CLI `agent_cli_session.go`、`agent_cli_mcp.go` 与内置 mindfs-core 共用参数和错误语义。`CapabilityUse`：不给工具提示的场景题中验证能找到负责人、发送后继续工作、登记多作业等待和取回结果。假适配器只验证协议；各真实适配器另列实测结果。

### P5–P7 — 在同一执行链上扩展

- [ ] **5a 交付。** K/service_completion.go 读取最新目标版本、未处理指示、必要交付与写者事实，Router 解释证据并作结论。提交结论时再次核对版本；新增要求使旧验收失效。技术错误先调查，旧 Ask 核对来源后失效。`CompletionEvidence`：负面结论和只读交付可完成；漏掉新指示、必要训练未完不可完成；同一缺口无新证据不重复补做。
- [ ] **5b 归档。** 对照上表三处收尾入口移除隐式联动；专属会话以归档来源关联，撤销只移除该来源。`ArchiveSources`：手动与任务归档交错、跨节点部分失败、已归档深链、独立重试；验证 Git 写、合并、部署及工作区删除调用均为零。
- [ ] **6a 模板。** K/workflow_store.go、workflow_publish.go 与 controlsync/domain_workflows.go 按项目映射和内容版本区分项目保存与全局批准；迁移先生成来源到目标清单，按规范化内容核实相等，不以名称合并。`TemplateSync`：双端离线编辑、删除后重连、审批后基线变化、重复导入，比较原件、历史快照与冲突双方。
- [ ] **6b 执行。** K/activity_service_dispatch.go、activity_route_apply.go、workflow_builtin.go 共用 Runflow；动态修改按预期图版本校验依赖无环、已执行节点不重启、指定模板不暗换。`RunflowChoice`：三种入口分别走 Web、CLI、MCP，复用时只导出允许字段，缺失能力不静默替换。
- [ ] **7a 工作台。** 主控项目记录存 Goal、Stage、依赖、计划版本和用户查看位置，Task 通过带节点的引用可选关联。基线只随用户确认推进，当前计划留原因与来源。前端沿 FileTreePanel、SessionMainContent 和现有 board hooks 接入；控制面 `controlPath`、数据面 `appPath/appURL + nodeId`，仅合并成功节点。`project-workspace.test.ts`：首次登录、单节点断网不清其他项目、浏览不调模型、聚焦恢复、移动端切换、两用户独立未读、证据追溯。查看位置只随已展示的变更推进。
- [ ] **7b 资源。** 扩展 K/writer_gate.go 的工作区保护，资源所在节点按实际设备标识原子核占，归属工作绑定，执行结束核实后释放；失联先对账，不能因租期过了就重复分配。`ResourceOwnership`：同时申请同卡只启动一个，独占计时串行，普通调查可并发，已占资源不被抢停。模型额度不足时保留现场与外部监管，禁止自动切换。跨项目只排资源，不共享业务上下文。

- [ ] **5c 终态统一收口（3c、5a 后）。** K/service_completion.go 所有成功入口和取消入口共用封调度与撤权逻辑。在目标库同事务写终态、推进委托代次、封旧投递并记录跨节点撤权通知，旧 Worker 不能领取、发消息或继续写。成功提交前确认写者已退出或隔离；取消时未确认的占用继续核实。明确恢复后重新授权，优先续接原会话。`TerminalFence`：两种终态分别注入迟到回复、原生写入、重启和恢复，断言旧身份一直无效，项目 Router 不被撤销。
- [ ] **7c 容量调度（7b 后）。** 在模型调用入口分开 Router 和 Worker 容量，按可用并发预留交互槽，单槽时优先下一次交互，不抢停在途工作。紧急控制不进模型队列。后台按用户优先级和项目轮转，久候验收或异常提级；资源释放按最新约束重验再派。`DispatchPressure`：持续注入后台请求，模拟满载和单槽，验证控制不等待、交互先于新后台、同优先级项目和久候验收均能得到机会，资源释放不重复派发。
- [ ] **7d 目标接续（4b、5c、7a、7c 后）。** 复用项目工作记忆保存持续委托的目标、有效限制、截止与汇报时间、最近处理的证据位置，不强制建 Goal。交付、方案失效、资源恢复和新证据触发项目端核对，即使没有活跃 Task；启动时对照来源补漏。按委托和变化版本合并重复触发，Router 对照目标决定补派、改道、等待或结束。落实决定前再核授权、用户暂停、预算和截止。`ContinueWithoutTasks`：最后一项 Task 成功但阶段仍有差距，重启后仅补派一次；未授权分支不动，独立分支继续；目标达成或无新证据不再调用模型，汇报预约不延长授权。

### P8 — 交付顺序和切换演练

- [ ] **8a 集成。** 顺序为 0a→0b→1a→1b/1c→1d→2a→2b/2c→3a→3b→3c/3d→4a→4b；4c 可在 P3 后准备，4d 联调依赖 4b/4c。5a/5b 在 P4 后，5c 等 5a；6a 在 P1 后、6b 等 P3 与 6a；7a 在 P2 后用合成数据，7b 在 P3 后准备，7c 等 7b，7d 等 4b、5c、7a、7c。全部汇合再跑 P8。同一文件只交一条线，跨包契约、迁移、工具清单由主线串行集成。每个单元记录改动路径、输入、实际断言、退出码及未覆盖项。
- [ ] **8b 迁移。** 在隔离双节点副本按旧版本读入→新增可空字段和索引→分批回填来源与游标→只读对照→封旧派发→核实在途工作→启用单项目新入口→对账的顺序演练。比较项目、Task、消息、附件、未完成委托、审批、等待、模板版本与原始哈希；重复两遍不得新增副本。旧节点不识别代次时不可接收新写委托。回退演练保留新记录，先停新派发、核对效果，再仅对可兼容且无未决写者的项目恢复旧入口；不兼容时只读保全，不双写调度。真实迁移另批。
- [ ] **8c 场景。** 新增 `e2e/test_project_router.py`，每个浏览器场景独立进程。用假节点、假 Harness、虚拟时钟组合 #228、冰晶目标偏差、往返交接、整夜推进四条路径；比较用户看到的消息和真实业务动作，而非只看队列行。分别在断网、重启、失联、额度耗尽与改向处注入故障，记录每条责任的下一步，重复回放确认无新增副作用。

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
