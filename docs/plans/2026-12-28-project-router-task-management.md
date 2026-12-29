# Project Router 取消逐卡授权与返修治理实施方案

> Scope IDs: G-WVC（claimed 2026-12-29T01:39Z）
> 状态：Active

**目标**　任务整行只有一个详情入口。项目负责人依据当前项目身份管理任务。旧试点面板、逐卡发权、续期和负责人切换退出运行路径。同一缺陷没有新事实时，新增写入派发为零。

**范围**　这是 [生命周期计划](2026-12-23-task-lifecycle.md) 的专项实施方案。产品依据见 [项目基线](../project-router.md)。勾选表示该项本地实现和相应隔离验证完成。未勾选项包含部分实现或待现场验证的内容。使用 Go、SQLite、React、TypeScript。实施时可按 `executing-plans` 逐项推进，独立工作树可并行，接口由集成人统一维护。

## 12 月 29 日负责人验收与回执

针对项目主对话、#316 收敛记录和 #318 取证，按以下次序验收。#316 的两轮 26 项质询在设计层面收敛，独审仍要求可核验的汇报凭据。内部事件处理凭据不能补作历史出站记录。

1. 在 Codex 和 Claude 的实际发送前校验项目动态工具集合，验证只读 Shell、处置工具分类和错误绑定拒绝。只在 home 发布，保护在途写入，不重放失败消息。
2. 对照八棵保留任务树的真实提交和隔离任务登记。#315 无法还原独立范围时给节点线索。单测保留删除内容并标明超限文档。
3. 分开核对缺证与缺陷。缺陷额度耗尽后纯补证仍可单次派发，禁止重复派发和沿用旧版本。外部材料、风险、经批准的替代或终止均单独留痕。
4. 对照 F08，在当前任务及 Run 的本地 SQLite 写入事务核对复核记录，验证新反证先到时两名旧写者均不能封板。对照 F10，由持久化复核结果核对调度事件，验证没有后继事件也能识别缺口。消息回执独立区分内部回合和工作台答复。
5. 现场验收须独立确认新消息成功、原卡可读及补证后结算。保留原失败回执。跨根撤权、全来源水位、最低写版本和扩围收益仍须另行验证，不能从本地回归推断。

## 12 月 29 日项目只读 Shell

负责人主对话按当前身份绑定 `router_readonly_shell`。单条只读指令免审批，任务与节点树按读工具统一选择，每次调用重验身份。命令范围见[项目基线](../project-router.md)。隔离测试覆盖工作树切换、账户改变、非法路径、写入和脚本拒绝。任务 Router 的固定工具清单及 CLI 命令保持原样。

### 负责人消息发送回归

`83f7cf11` 只在工作台负责人回合绑定了只读 Shell，发送前共用的 `ProjectToolClass` 漏登该名称，导致整轮工具被拒绝。此前静态读写授权测试没有走到动态负责人绑定，直接调用工具的应用测试也没有经过发送检查。现用 Codex、Claude 分别运行普通读、普通写及动态工作台负责人三组完整绑定，经过 `checkProjectSend` 后实际调用一次只读目录查询。只有负责人拿到该工具，未知工具和读写分类错配继续拒绝。历史发送失败的用户消息保留原回执，不自动重投。

## 12 月 29 日验收证据修正

自动建树时任务列保存用户指定的分支，自动生成的分支在主工作树登记中。此前集成用例直接填写任务分支，漏掉了线上七张卡的空值路径。现按任务、主树路径、活动登记和 Git 实际分支交叉核对。无登记的旧任务只在已建树、同根、自动新建模式下按原建树约定还原空分支。拒绝把节点树、失效登记或不一致的显式分支当作主树。

隔离库重建登记，读取七棵现场工作树。#300、#304、#314、#316、#317 能读取提交差异。#313 的提交已合入，使用集成分支历史中唯一、第二父恰为任务提交的合并记录恢复原差异。#315 没有可独立核实的交付范围，返回 `no_distinct_delivery`，不发验收快照。该检查只验证绑定和差异读取，任务仍需按当前 Run、节点结果、原要求及复核证据分别裁决。

## 12 月 28 日实施记录

- 方案经 Astra 独立检查后修订（`51bd6d5a`）。Luna 将列表改为单一普通详情入口。Terra 分别处理终态一致性与返修防重。集成侧完成原生项目归属、迁移和工具接线。第二轮独立复核补查了任务查询、重新绑定、历史暂停、跨项目用户消息和建卡中断。
- `ef60a1d3`、`826b69dc` 及 `f68d8c4b` 将项目任务路由改为由当前项目、负责人和任务上下文派生的视图。绑定校验与建卡同事务，外部索引、工作树、投递在提交后核实。项目对话按原消息和拆分序号复用任务，模拟提案持久化后中断，三次请求累计只提交一次提案。旧 CLI 的待派发字段和历史动作签名仍用于兼容回执。
- `2166cf97`、`186a2d47`、`d95508de` 将节点交付与整卡终态分开。在临时库注入终态写入失败、迟到确认和并发恢复。未核实的停止决定保留原卡和具体原因，重启不会自动重派。历史冻结按普通暂停处理，显式撤销与无法区分撤销的历史停止保持停止。
- `5ddf20b8`、`7eac81a9` 核对原消息、依赖结果、反例和前阶段验收。返修、恢复、排队续聊及新 Run 在实际写入点复查事实。无来源纠偏仅允许在本卡尚无纠偏记录时执行一次。依赖接续单独计数。报告缺页、工具故障应先查原件和回执，当前没有独立可信的补证或工具故障来源，若直接要求写入返修，仍受缺陷预算限制。人工监督及配额重试沿用原策略。
- 在集成树执行 `TMPDIR=/dev/shm GOMAXPROCS=4 go test -p=3 -json -timeout=25m ./...`，56 个测试包通过，含子测试共 8601 条通过、16 条跳过。覆盖旧表升级触发器、并发恢复、同一事实反复派发、跨项目隔离、三类唤醒以及原请求重放。旧协议用例先验证无新指令拒绝重启，再追加真实任务指令，断言已执行动作仍被拦截且新指令可被后续独立动作使用。
- 前端全量通过 1662 项，跳过 6 项。类型检查通过。隔离浏览器在 390×844、1280×800 验证点击状态、键盘操作、单次打开回调和无额外工作台写入。实际详情页、原卡往返及线上模型行为留待现场验证。
- CLI 和 Router 的工具名清单分别按根命令和工具名生成，本次删除的是子命令与参数选项。两份 golden 内容无需改写。历史控制入口只在旧协议测试夹具中构造，旧表只由迁移代码读取。

## 现场与工作树

2026-12-28 20:27–20:31（北京时间），home 服务 `7f210228`，调查期间本地 main 从 `b45e1aa9` 前进到 `5aac15fe`。检查了本仓 .worktree 下 72 个工作树的分支差异和未提交文件，重点比对六张未归档卡及候选树。其他会话的工作台、输入排队和会话引导改动独立保留。未读取生产库，未操作这些卡。

| 卡 | 任务 / Run 与证据 | 返修事件 / 未结算认领 | 工作树与处置 |
|---|---|---:|---|
| #315 | running / pending，唯一 candidate 节点 cancelled | 2 / 1 | 任务树 `b0d0583b` 不含候选。节点树 `task-315-193f9103@870853b5` 另有一次 project_resume。先复现终态冲突，不再续派 candidate |
| #313 | pending / success，证据读取修复 | 2 / 2 | `55798cd6` 与 #315 节点树的 server 树同为 `37b0f289`。只取一次工作树路径校验和正反例。重写依赖 pilot 身份的实现，不把两个分支当两份独立验证 |
| #316 | pending / success，5 个节点均成功 | 7 / 1 | `19e430d4` 只有设计与验证文档。复用需求、缺陷和证据关联方法，不引入新的移交、续签、冻结流程 |
| #314 | pending / success，docs_sync 重开 7 次 | 7 / 2 | `420cf8ec` 修改项目基线、工具矩阵和生命周期计划。保留经核实的工具事实，按新契约作一次差异合并，不逐轮重写文档 |
| #300 | pending，两条 Run 分别 fail / success | 8 / 9 | `26cb8bd8` 相对分叉点仅有验证文档。按当前 Run 校验附件工具实际绑定、同消息读回与页面证据，旧 Run 只作历史 |
| #304 | pending / pending，P8 汇总 | 1 / 0 | `64d6043e` 是证据清单。前置缺口有变化才更新，不为等待其他卡反复重跑汇总 |

六卡预检均为 project / active / eligible。共 27 条 `workflow_node_retried(reason=project_repair)`、另 1 条 project_resume。15 条未结算认领只代表 claimed 或 unknown 的合计，无法仅凭这个计数判断失联、待批、重复执行或哪项应清理。#316 的节点次数为 draft_v1 1、revise_v2 1、challenge_1 2、converge 3。最后保留的指令涉及解除依赖、技术裁决、补记录。不能认定七次同一缺陷，也不能认定最后一次交付已经通过。#314 多次更改 check_report 描述和 #300 多次补证更适合作为防循环反例。

**复查方式**　使用 `mindfs task list --root mindfs --archived exclude`，按原卡 ID 取 `mindfs task get`、`mindfs task runs`，对照 `mindfs project status --root mindfs`。旧版只读预检用于迁移取样。在 Git 中分别比较任务树、节点树和 main 的 server 树对象、分叉点差异及合入关系。勿据分支存在、提交标题或页面绿标推断上线。

## 为什么会复发

1. `c71dbe71` 把手动面板迁到项目侧，`d109a106` 改为持续管理。近期 `60844fd9`、`869bb15a` 改了列表展示，仍保留两个按钮。标题走 `openWorkspaceTaskDetail`，状态走 `onRecovery`。项目计划还保留第二入口。旧测试专门保护这套交互。
2. `http_project_workspace.go:takeNewTask` 仍在创建上下文后依次冻结、切换、登记。登记和项目绑定分开持久化。工具、唤醒、审批、验收取证使用的身份来源也不一致。仅删弹窗会留下半接管任务。
3. `f1f6a808` 允许已阻塞节点接续，但走的是返修。已有 `MaxRepairs` 属于完成契约；`project_repair.go` 检查可执行性，`project_closeout.go` 绑定当前代次，`task_store_node_reopen.go` 防同代重复写。它们没有共同判断上一次交付是否还存在同一个已证实缺陷。换一个动作号、改写指令或换代后仍可再次重排。提示词已有“禁止循环返修”，约束需落在执行层。
4. #315 于 19:16:43 留下 Worker 的 task.complete 审计，说明中明确整卡仍受阻。19:18:41 发生第三代 resume，节点随后因 `stop scope: terminal:<task>` 取消。审计表明申请通过策略检查，不能证明完成已提交。完成路径先封终态再写状态，重新运行只解除非终态停止范围。要用故障注入确认具体交错，不能据时间先后直接解除终态保护。

## Astra 独立复核后的修订

- 第一次创建任务、并发占用和补位使用同一项目归属。替换 project_exec_gate.go 与 task_execution_engine_projection.go 里旧表判断，验证空库、迁移库上并发上限为 1，新任务与返修争位，重启只补位一次。核实唯一任务上下文及当前 owner、节点、目录实例、版本。歧义不得靠 LIMIT 1 选取。
- router_coordinate_cutover.go 的 pendingScopedEvents、projectSettlementReceived 和 prepareScheduledCutoverEvent 必须同时切换。普通、scheduled 和 run_settled 事件分别按原号消费一次，保留 inbox 和执行回执的关联。旧归档触发器与主动撤销同写 revoked，按可信记录区分，不能借迁移复活撤销。
- 返修防重覆盖控制节点的 send、resume 和重新派发。按原始要求、受影响对象和反证来源识别问题。新审阅编号、Run、节点代次、工具名和后续报告编号不能单独证明新事实。

## 实施顺序与验收

首轮并行做 A、B、C 的只读复现及 D 的事件样例。A 可先适配现网只读摘要，C 确定新接口后删兼容字段。B、D 共用重排事务，由同一人串行合入。E 负责迁移、集成和验收。每项先跑失败用例，再改实现、重跑并单独提交。未满足 E 前不把局部 UI 改动作为完整退役发布。

### A　从 Router 打开普通任务

- [ ] 修改 `web/tests/managed-task-list.test.ts` 和 `project-workspace-layout.test.mjs`。先用现有列表验证点击状态会误开弹窗。增加桌面、窄屏、键盘、返回和远端同号卡场景。保留折叠区标题只负责展开。
- [x] 在 `web/src/components/task/ManagedTaskList.tsx` 将编号、名称、空白、状态和箭头放进唯一按钮。统一调用 `onOpenTask(task)`，复用 `TaskBoardView.tsx` 的 `openWorkspaceTaskDetail`。传原节点、根和任务 ID，返回保留 Router 草稿、滚动和展开状态。无真实待答或审批时不显示等待用户。
- [x] 删除 `ProjectWorkspace.tsx`、`ProjectPlanRow.tsx` 的恢复入口与状态，删除 `ProjectTaskRecovery.tsx`、`useTaskRecovery.ts`、`web/src/services/task/projectPilot.ts`、对应中英文文案、过期提示和专属样式。把有效的复核摘要改为普通状态文案。清理 task.queue.handoff、pr.partial 等引导。旧测试改为断言无恢复入口、无预检请求。
- [x] 同步 `managedTasks.ts`、`useProjectWorkspace.ts` 和 `web/src/services/task/projectWorkspace.ts`，按节点、根、任务 ID 和归档状态展示。以原任务列表为准，不能只显示旧登记表里的卡。复核仅匹配当前 Run 和交付版本。验收时每个点击点只打开一次同一个任务详情，不出现权限弹窗或裸 ID。

### B　先修复执行与终态矛盾

- [ ] 在 `server/internal/kanban/stop_scope_worker_test.go`、`project_repair_test.go` 和本机网关测试重放 #315 的 Worker 阶段交付、操作员完成、写终态失败、迟到回复和 resume 交错。覆盖进程重启。检查任务、Run、节点、实际会话和回执五方。
- [x] 核对 `http_local_agent_tasks.go`、`service_run_moves.go:Complete`、`workflow_runtime.go:finishRunflowByOperator`。项目 Worker 只能交付当前节点结果，不能把阶段性交付当整卡人工完成。项目负责人走验收收尾入口，用户显式完成和取消保留。
- [x] 在 `service_state_moves.go`、`stop_scope_execution.go`、`project_control_node.go` 及重排提交点共用终态检查。终态已生效则补齐投影，禁止重派。封板后未提交则按原操作对账；只有证明未生效、旧执行已隔离且不存在更新的停止决定，才可恢复原卡。证据矛盾时保留待核实原因，不能显示假运行或定时重试。禁止按时间清空认领。
- [ ] 断言并发两次恢复最多启动一个执行，已取消、已完成、已归档任务零重启，隔壁任务能继续。没有活动节点、排队项或已确认执行时，卡片不得无限显示 running。

### C　删除逐卡发权、切换和续期

- [ ] 先为新卡、旧卡、跨节点同号卡、项目解绑重绑、真实撤销、暂停、在途交付、归档后迟到事件和旧客户端补测试。空库不得创建试点登记。存量库迁移两次、重启两次，任务、消息、待答、审批、已生效动作号与工作树归属保持一致。
- [x] 以当前账户可访问的项目实例、项目负责人绑定和任务归属为唯一来源。通过 `project_task_routes` 和 `resolveTaskBinding` 解析项目与任务当前关联。读、写、审核回放、唤醒和收尾在实际执行点重新核对范围。负责人换代使旧写入失效，普通计划更新不影响读取。不能通过请求参数指定负责人。删除长期负责人对临时读票、逐卡代次和到期时间的依赖。
- [x] 改写 `server/internal/api/http_project_workspace.go` 的建卡及工具建卡路径，创建任务、绑定项目、保存首条消息和待投递意图一致提交。任务不经过 legacy → freeze → switch → register。提交后再派发；崩溃重试凭原请求恢复同一张卡。保留工作流选择、延迟启动、跨节点来源和原始选型。
- [x] 在 `server/app/project_pilot_control.go`、`project_pilot_initialize.go` 提取仍需要的项目身份、工作台与模型选择功能。迁移 `project_multi.go`、`project_dialog_action.go`、`project_observation.go`、`project_task_wake.go`、`project_owner_policy.go` 和 `project_closeout_owner_evidence.go`。沿用 #313 验证过的目标根、已绑定工作树路径与跨项目拒绝测试。项目身份与工作区账户由同一权威来源关联，不再把 pilot.ActorID 当第二个凭据。
- [x] 移除 `ProjectPilotPreflight`、`ProjectPilotControl` 的试点职责和 `project_cutover_transitions.go` 的冻结、切换、回退状态机。删除 `http_routes.go`、`http_local.go` 和 `http_local_agent_project.go` 的试点路由及处理器，同步 `cli/cmd/agent_cli_project.go`、MCP、工具说明、提示词与帮助。移除 renew-read、renew-task、task-preflight、takeover-task 和 project-pilot 两个接口。旧调用在执行前终止，不可转到通用写入口。状态接口不再暴露 pilots、occupied、续期和接管字段。保留真正的能力查询和动作结果。
- [x] 按 [数据迁移约定](../agent/rules/backend/data-ownership.md) 在隔离库演练。存量表仅由一次性迁移读取，旧 `project_pilot_registration`、`project_task_cutover` 不参与运行，不双写、不重建、不让旧归档触发器继续维护授权。核对显式撤销和项目解绑，保留停止事实，旧冻结映射为普通暂停。历史登记缺失不默认授予旧身份权限。有效项目内旧卡无须人工续签。身份确实冲突则隔离对应卡并报告项目绑定问题，不阻断其他卡。
- [ ] 将 `project_task_cutover_claims` 中对消息、工作流、审核和收尾仍有业务意义的原动作号、结果与执行证据接入现有动作回执查询，去掉旧侧别和切换资格判断。按效果逐项对账，已生效复用、确认未执行才续接、结果未知时先查执行端。覆盖 `project_action_selection.go`、`project_checks.go`、`project_wake_{route,drain}.go` 和 `project_closeout_recovery.go`。没有回执或有其他未决记录不能授权重发，单卡未知不冻结整个项目。
- [x] 退役范围只含项目逐卡管理机制。保持普通会话和跨账户权限、用户显式停止、工作树边界、同一任务单写者、原审批与高风险操作授权。保留普通暂停或恢复能力，不把“冻结调度”改个名字继续做负责人切换。

### D　将返修与接续分开，禁止同一问题循环派发

| 原因 | 首选动作 | 可再次执行的条件 |
|---|---|---|
| 依赖或负责人裁决已有结果 | 原会话接续 | 依赖结果版本已变化，同一解除事件仅消费一次 |
| 证据缺页、报告截断、清单漏项 | 负责人先读已有提交、报告和回执，能自动补齐就补 | 确实缺原始证据才发一次限定补证；不用重做已经通过的实现 |
| 超时、格式错、读取失败、权限故障、结果未知 | 核对原审阅，修复取证通道 | 确认原执行已结束，故障条件已变化才重试；不能当作产品缺陷 |
| 明确违反原要求、可复现 | 按要求合并同批发现，向原写者发一次具体修复 | 修后对同一反例复验；继续失败进入负责人裁决，不能仅重写指令再次派发 |
| 新要求、新缺陷或新增反证 | 核对来源、影响及已验范围 | 有可追溯新事实才重开必要部分，保留未受影响的结果 |

- [ ] 在 `project_closeout.go` 的原工具参数中加入原因类别和来源引用，由服务端解析原要求、节点输出、复核发现或解除依赖事件。最小依据为原任务与 Run、要求项、证据来源和受影响对象。禁止仅凭模型给出的自由文本、动作号、最新提交号或新执行代次建立新的缺陷。新旧工具调用都经过同一判定。真实缺陷、补证、接续、执行故障分别记录。
- [x] 在 `project_repair.go` 的预检和 `task_store_node_reopen.go` 的写事务内复核上一轮结论与证据。复用原动作记录和执行代次，重排、额度、原因与效果原子落库。重复请求返回原回执及下一步，不新增执行代次、队列项或唤醒。覆盖项目侧 `project_control_node.go` 的 resume、send、新 Run 和换节点重试，不能换通道重置同一问题。独立人工监督不纳入自动返修。并发两个不同动作号对同一事实最多产生一次写入。
- [ ] 沿用已有完成契约的 `MaxRepairs` 作为额外上限，不新增用户开关。对某一事实默认一次自动派发。补证与接续不计作缺陷修复，各自也按来源防重。上限到达后由负责人汇总未解项、已有核验和替代路线。能自行补证、修改方案、判定误报或拆出独立缺陷就直接处理。真正缺业务决定时只提出一次合并问题。禁止为清空队列强行通过，也禁止以换任务、换名称、刷新日期或重做同份报告绕过限制。
- [ ] 修改 `project_closeout_owner_decision.go`、`project_closeout_owner_evidence.go`、`project_acceptance_recovery.go`、`project_router_prompt.md`。裁决按要求项和当前交付差异核实。过期结论只能作历史，实质问题须有对应验证。未解决的强制审查、用户明确要求的独立复核仍生效。完整证据可用时由负责人连续验收、完成和归档，保留每步回执。
- [ ] 用 #316 的依赖接续、#314 的连续文档修订、#300 的取证缺口做脱敏回放。至少测试重复原文、不同措辞、无关提交、重启、并发、跨节点、换 Run、真新反例、原执行尚未结束、补证失败、断线后收到迟到结果。观察真实 Worker 启动数、模型请求数、事件和回执，不能只检查页面标签。相同事实第二次起写入派发为零。稳定等待期间无空转请求，其他卡仍推进。

### E　集成与退出条件

- [x] 单独处理 `94ab4bc7` 给 themeMeadow.css 和 themeMoss.css 增加的两个菜单底色。把两处准确差异纳入 `web/tests/css-entry-hub.test.mjs` 的预期，保留其余全量比对。禁止把该失败归因给 #313 或 #315。
- [x] 更新 `docs/project-router.md`、生命周期计划、工具矩阵、CLI 文档与定制清单。按实际工具清单验证两份 golden，同步替换 G-WTQ 中钉住旧试点、切换与权限面板的断言。检查网页、帮助、服务路由、模型工具表、启动恢复与存储调用，旧概念仅允许留在历史和迁移用例。
- [ ] 在临时测试库完成空库、旧库、第二次迁移、断电恢复、旧客户端和混合节点版本回归。运行 Go 全量、前端全量、类型与定制检查。浏览器从 Router 点任务进入普通详情并返回。验证无新增权限网络请求，原卡对话、附件、工作树、选型、未读及来源均正确。
- [ ] 真实发布另行安排。上线后先只读对账六张原卡，单列每个未决效果的实际结果。对 #300、#304、#313、#315 验证负责人完整分页到末页及跨项目拒绝。先恢复 #315 的一致性，再按当前证据处置 #316、#314、#300，#304 最后汇总。审阅和归档必须有真实交付记录，不能用测试结果代替原卡验收。
- [ ] 回退演练保留原任务、Run、审批、消息、工作树和已确认执行。迁移前记录基线，旧版本不得在新库上自动恢复逐卡发权或重派已生效动作。发生版本不兼容先停止对应派发并对账，禁止通过删除历史数据回退。

## 调查基线与复查命令

以下结果来自方案编写时的代码，保留为改造前对照；通过不代表已完成改造。

- main 上 18 个 Go 定向测试通过，覆盖重排、旧代次防护、暂停、取消、认领及双卡隔离。已有测试不覆盖同一缺陷换措辞跨代重排与 #315 交错。
- #315 节点树中 `TestProjectOwnerEvidenceReadBinding` 与 `TestProjectOwnerEvidenceWorkspace` 通过。该候选未在运行版本生效。
- main 前端五个文件合计 62 项通过、1 项失败。唯一失败是 CSS 拼接基线。四个 Router 文件中的旧交互断言会随 A 改写。

```sh
go test -count=1 ./server/internal/kanban -run '^(TestProjectRepair.*|TestProjectDualRepair|TestLCProjectCloseoutRepair|TestVerifierSettleKeepsRepairBudget|TestProjectTaskWakeDoesNotReplaceUnsettledClaim|TestLCStopScope.*)$'
(cd .worktree/task-315-193f9103 && go test -count=1 ./server/internal/kanban ./server/app -run '^TestProjectOwnerEvidence(ReadBinding|Workspace)$')
(cd web && ./node_modules/.bin/vitest run tests/css-entry-hub.test.mjs tests/managed-task-list.test.ts tests/project-acceptance-recovery.test.ts tests/task-project-pilot.test.ts tests/project-workspace-layout.test.mjs)
make check-upstream
```
