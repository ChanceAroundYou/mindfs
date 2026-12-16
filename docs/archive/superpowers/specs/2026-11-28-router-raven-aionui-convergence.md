# Router 负责人化与 Raven / AionUi 吸收计划收敛稿

- 状态：已收口（2026-12-01）—— 阶段 A–D 由 `docs/superpowers/plans/2026-11-29-dynamic-workflow-run-trajectory.md` 实施完成；§9 的协议问题在该计划 Task 1–11 内定案，§12 的 Run 展示取「当前 Run 展开、历史 Run 折叠」；技能/长期记忆（§13.4）与阶段 E 仍是明确排除的后续范围
- 日期：2026-11-28
- 工作区：`task/router-message-advancement`
- 目的：确认已批准设计、实现计划和外部项目吸收项的关系，形成下一轮讨论的边界
- 执行状态：原讨论边界保留作历史记录；实际执行与验收见上述计划及 `docs/plans/PLAN_HISTORY.md`

## 1. 三份材料各自负责什么

### 1.1 `router-task-owner-design.md`

这是产品和架构设计基线，状态为“已批准”。它回答 Router 应该承担什么职责，以及任务契约、状态机、恢复、验收、记忆、消息、工具权限和 B2 审批边界如何组合。

它确定了这些长期约束：

- Router 从调度器升级为任务负责人。
- 任务有一等契约，Run 启动时形成冻结快照。
- `turn_settled`、`run_settled` 等事件是触发源，Router 可以根据证据继续推进。
- 消息按增量和用户价值发送，summary 只承担真正收口。
- 长任务在 30 分钟没有用户可见消息时主动探针。
- 验收由 machine、verification、user 三类证据组成一个报告。
- 记忆按任务、项目、用户分层，实时状态继续实时查询。
- Router 只能使用工作区只读、白名单命令和专属 Router 文件夹写权限，B2 动作必须经过硬门。

它是设计真相源，不应被一个局部实现计划替代。

### 1.2 `router-message-and-advancement.md`

这是已批准设计中的第一段实现切片，覆盖当前最紧迫的消息与推进缺口：

- Task 0 认领 Scope 并登记定制。
- Task 1 允许检查点回合继续推进，同时校验任务状态、活动执行和旧 Run。
- Task 2 将 summary 限制在显式总结或终态 Run 结算。
- Task 3 增加 `turn_heartbeat`，复用 `router_events`。
- Task 4 处理跨触发进度去重和消息细节分层。

它的输入来自设计文档，输出是可独立提交的代码和测试。计划中的“不在本期范围”是有意留下的后续边界，尤其包括任务契约、完整状态机、记忆、用户偏好、Router 文件工具和前端契约。

它不能重新定义设计文档中的状态机、契约、验收或记忆语义。实现过程中发现设计层矛盾时，应回到设计文档讨论，而不是在任务里就地扩张。

### 1.3 `raven-aionui-mindfs.md`

这是外部项目调研和候选能力清单。它提供参考方向，不是已批准的 MindFS 需求，也没有覆盖 MindFS 的节点、账户、审批和数据面约束。

其中候选能力与 Router 设计的对应关系如下：

| 外部候选 | 对应 Router 设计 | 与当前 5 个任务的关系 |
|---|---|---|
| Run / Step 轨迹 | 状态机、Run 快照、证据报告、事件触发 | 未来扩展。当前任务只需保留可关联的事件和运行标识 |
| Team Mode | Router 负责人、worker 跟踪、继续推进、失败重试 | 未来扩展。不能在当前 Task 1 中偷偷引入团队编排 |
| Agent Connector 能力矩阵 | Router 派活、Agent Pool、工具和权限选择 | 未来扩展。当前计划不改 Agent 配置模型 |
| DAG 工作流与失败续跑 | 状态机、workflow completion、Run 结算 | 未来扩展。当前任务只消费既有 workflow 语义 |
| 技能注册表与项目记忆 | 设计 5.8 记忆、Router 文件夹、会话工具 | 当前明确排除，需单独设计作用域和权限 |
| 调度历史与结构化通知 | 长看护、heartbeat、scheduled run | 可由当前事件模型承接，具体产品化另立计划 |
| Agent 评估与 harness 版本化 | 验收报告、capability probe、回归样例 | 未来治理能力，不进入当前 Router 行为改动 |

## 2. 应如何保留三份材料

保留三份材料的层级关系：

```text
router-task-owner-design.md
        │  已批准的目标、边界、统一语义
        ├── router-message-and-advancement.md
        │       当前实现切片，Task 0–4
        └── 后续 Active plans
                Run / Step、Team、Connector、DAG、技能记忆、调度、评估

raven-aionui-mindfs.md
        └── 后续 Active plans 的候选来源和外部证据
```

`raven-aionui-mindfs.md` 保留为调研总表。它不应直接承担实现契约。每个候选进入 Active plan 前，必须补充具体文件、数据模型、API、迁移、失败测试、节点部署影响和 upstream Scope 登记。

`router-message-and-advancement.md` 保持只有 Task 0–4。Raven/AionUi 的候选项不直接追加为 Task 5 以后，避免把讨论中的方向误标成当前批准范围。

如需“合并”计划，应新建一个总路线或后续计划索引，把当前 Router 切片与后续候选按依赖顺序串起来，不能把多个不同成熟度的计划揉成一个可直接执行的实现计划。

## 3. 当前实现计划需要调整的地方

当前计划的功能范围可以保留，但需要在执行前补充三类接口约束。它们不是提前实现 Raven/AionUi，而是为后续演进保留稳定接缝。

### 3.1 为 Run / Step 轨迹保留关联键

Task 1、Task 2、Task 3、Task 4 涉及的事件和活动记录应继续携带或能稳定推导：

- `task_id`
- `run_id` 或现有 Run 标识
- `session_key`
- `node_id`
- 触发事件类型
- 事件时间
- action / purpose
- hidden reason（如有）

当前计划只需要确认这些字段不被新逻辑丢弃。是否建立独立 `Step` 表、是否保存完整输入输出，留给 Run / Step 计划决定。

### 3.2 为未来 Team Mode 保持责任边界

Task 1 的“继续推进”只能表示 Router 对当前任务或当前 Run 做出一次合法动作。它不能被解释成 Leader 动态创建 Teammate、修改共享目录或越过审批。未来 Team Mode 应在此语义之上增加 Team、mailbox 和 teammate 生命周期。

Task 4 的去重键也要避免只使用自然语言正文。未来同一段消息可能来自不同 teammate、Run 或节点，去重至少要能区分任务、Run、触发上下文和 purpose。

### 3.3 为技能、记忆和 Connector 保持事件可追溯

当前计划不实现技能注册表、长期记忆或 Connector 能力矩阵，但 Router event 和活动记录应保留 Agent、模型、节点和 action 的现有信息。后续才能回答“哪个 Agent 用了什么技能，在什么 Run 中产生了什么结果”。

这只要求检查现有记录字段和序列化兼容性，不要求现在增加新的记忆表或配置中心。

## 4. 当前计划中不应做的扩张

以下内容属于后续讨论，不应在 Task 0–4 中顺手加入：

- 独立 Run / Step 持久化模型或完整 waterfall UI。
- Leader / Teammate / mailbox / 共享产物模型。
- Agent Connector 能力矩阵和基于能力的 Router 选择。
- 新的 DAG 编排器或失败节点续跑协议。
- 技能注册表、远程技能源和技能评估。
- 项目 / 用户长期记忆表、向量检索和自动写入。
- 新聊天渠道及其账号、回调和权限体系。
- Agent 自动改写 harness 或自我演化。

这些方向可以在当前事件和消息语义稳定后分别立项。

## 5. 后续合并路线

### 阶段 A：当前 Router 消息与推进切片

执行对象是 `router-message-and-advancement.md` 的 Task 0–4。阶段目标是让检查点能继续推进，summary 有明确语义，长任务有心跳，重复进度被抑制，消息细节分层。

### 阶段 B：Run / Step 轨迹

首先把已有事件、活动和 Run 关系统一起来，建立时间线和步骤详情。这个阶段应先定义事件账本和跨节点合并规则，再决定是否落独立表。

### 阶段 C：Team Mode 与 Connector

在 Router 能稳定看护单个 Run 后，引入 Leader / Teammate 和 Agent capability profile。Team 的每次派活、汇报、汇总和审批都应落到阶段 B 的轨迹上。

### 阶段 D：DAG、技能、记忆与调度产品化

DAG 复用阶段 B 的 Run / Step，技能和记忆复用设计文档中的 Router 文件夹和权限边界，调度与通知复用 heartbeat 和结构化事件。

### 阶段 E：评估和 harness 版本化

最后再建立 Agent 回归任务、能力统计、配置 diff、批准和回滚。Raven 的自我演化只在治理闭环成立后继续讨论。

## 6. 当前需要讨论并收敛的决策

1. 是否接受“设计文档是语义真相源，当前计划是第一实现切片，调研文档是候选来源”的三层关系。
2. Task 0–4 的事件记录是否已经足以保留 `task_id`、Run、session、node 和 trigger 关联键。
3. 是否把“为后续 Run / Step 保留关联键”写入当前计划的全局约束和 Task 1–4 验收项。
4. Run / Step 阶段先采用现有 `router_events` 扩展，还是直接设计独立账本。
5. Team Mode 是否要求第一版显式 Leader / Teammate，还是先实现单 Run 的多 Agent 轨迹。
6. 技能与记忆是否沿用设计文档的 Router 文件夹方案，再决定 SQLite / Markdown / 向量索引。
7. 是否建立一个总路线索引文件，把当前实现计划和后续 Active plans 串起来。

## 7. 暂定收敛意见

在上述决策完成前，当前批准计划维持 Task 0–4 的原范围。只在计划中增加“保留后续轨迹关联键、不得丢失现有事件上下文”的验收约束。Raven/AionUi 的其余吸收项继续保留在调研文档和本收敛稿中，等 Run / Step 讨论结束后再分别立项。

## 8. 已讨论决定

以下决定由讨论确认，作为后续 Run / Step、Team Mode 和 DAG 设计的约束。

### 8.1 事件账本和投影

- 先扩展 `router_events`，再投影为 Run / Step。
- 采用两层轨迹结构。Run 下先有 Agent Turn，Agent Turn 下展开工具、文件、审批和回复事件。
- 使用显式三层标识：`run_id`、`turn_id`、`event_id`。子事件可以通过 `parent_event_id` 保留局部父子关系。
- 事件采用分层保存。结构化元数据和短摘要始终保留，详细内容使用受限摘要或外部引用，原始内容继续由 session、文件和工具记录承载。
- `router_events` 是唯一事件账本。Run / Agent Turn 保存索引和聚合状态，异常时可以从事件重新投影。
- 节点本地写入事件，事件带 `node_id`。查询层按 `run_id` 和节点事件增量合并。
- 跨节点任务使用一个全局逻辑 Run，每个节点产生自己的 execution segment，segment 下挂 Agent Turn 和子事件。

### 8.2 单 Run 多 Agent 轨迹

- Claude、Codex、Gemini 以及 subagent 都作为独立 Agent Turn。
- subagent 通过 `parent_turn_id` 关联发起它的 Agent Turn。
- 第一阶段先解决完整执行关系、耗时、失败和产物的可追踪性，再增加 Team 角色和生命周期。

### 8.3 Run 结算

- 所有未取消的 Agent Turn 结束后，Run 才进入统一结算。
- 主 Agent 提前结束不会自动结束 Run。
- Router 汇总活动、证据和失败结果，统一决定完成、失败、继续或询问用户。

### 8.4 Team 权限

- 第一版由 Leader 负责拆解、派发、重试、汇总和最终结算。
- Teammate 负责执行和汇报，可以使用自己的 Agent、工具和 worktree。
- Teammate 不创建新的 teammate，也不修改 Team 计划。
- 递归子 Agent 派发另立能力，不进入第一版 Team。

### 8.5 DAG 生效规则

- 普通任务由 Router 生成 DAG 并执行。
- 命中 B2、高成本、跨项目或不可逆动作时，先请求用户确认。
- 用户可以查看和修改尚未执行的节点。
- DAG 开始执行后，已启动节点冻结。后续修改生成新版本。

## 9. 仍待讨论的主要问题

这些问题属于下一轮设计细化，不影响上面的方向决定：

1. `router_events` 的具体事件类型和版本化方式。
2. 全局 Run、execution segment、Agent Turn 的状态转移和幂等规则。
3. 全局 `run_id`、节点事件 ID 和跨节点合并的生成方式。
4. Agent Turn 结束但子 Agent 仍在运行时，父 Turn 的状态表达。
5. Leader 汇总所读取的证据范围和失败传播规则。
6. DAG 节点输入、输出、产物引用和副作用声明。
7. Team 共享目录与 worktree 的选择条件。
8. Run / Step 轨迹在前端任务卡中的首版展示范围。

## 10. 协议决策委托

内部协议由实现阶段按兼容性、可重放、跨节点合并和已有 MindFS 约束自行确定，讨论不再逐项请求用户选择。已确定的默认方案如下：

- `router_events` 使用生命周期、动作、证据三类顶层事件。
- 事件使用固定顶层类别和可扩展 `subtype`。
- 事件采用信封版本和 subtype payload 版本两层版本号。
- 事件账本、投影、索引、迁移、兼容和重放规则由实现计划负责细化。

后续只在以下事项上请求产品决策：用户可见的任务卡和轨迹形态、Team 的交互方式、审批与权限体验、任务创建和修改流程、通知渠道、默认自动化行为，以及会改变产品范围的功能取舍。

## 11. 产品形态决定：复用任务卡与 RunTimeline

Run / Step 轨迹复用现有任务卡设计，不另起一套观测界面：

- `TaskCardRows` 继续承载标题、状态、Agent、提醒、worktree、操作按钮和结果摘要。
- `RunViewEntry` / `RunTimeline` 扩展为 Run / Agent Turn 时间线，现有 workflow 节点作为一种 Step 来源。
- 直连 Agent、subagent、heartbeat、审批和文件事件进入同一时间线。
- 会话跳转、HumanGate 和结果摘要继续复用现有入口。
- 工作台卡片显示当前 Run 摘要和活动 Agent，项目看板负责展开本轮轨迹。
- 展开轨迹时默认显示 Agent Turn，工具、文件和审批事件保持折叠，用户按需展开细节。

## 12. 产品形态待讨论

下一项需要决定历史 Run 在任务卡中的展示方式。

## 13. 产品决定：动态 Workflow 取代独立 Team 编排

Team 不作为与现有 Workflow 并列的独立编排系统。它表现为 Router 按需生成的临时 Dynamic Workflow Run：

- Router 根据任务契约、当前证据和 Agent 能力按需生成动态执行图。
- 动态图可以包含 Agent、并行、汇总、审批、重试和通知节点。
- Leader 是 Router 在该 Run 中承担的协调角色，Teammate 是动态图中的 Agent 节点。
- 用户不需要在任务创建时选择 Team Mode。
- 动态 Workflow 默认生成并执行，执行过程继续受任务契约、工作区权限、节点权限和 B2 硬门约束。
- 已启动节点冻结，尚未启动节点可以由 Router 根据运行结果调整。
- 动态计划、节点、Agent Turn、产物和汇总结果全部进入统一 Run / Step 轨迹。
- Run 结束后询问用户是否将该动态 Workflow 保存为可复用的 Workflow 草稿。
- 保存动作只生成草稿，不直接修改已发布 Workflow。

后续产品讨论聚焦于保存时保留哪些节点、依赖、Agent 选择、权限要求、输入输出契约和人工确认点。

### 13.1 保存策略补充

- 用户确认后，动态 Workflow 直接保存为可复用的已发布 Workflow。
- 用户可以进入现有 Workflow 编辑器修改。
- 首次生成内容保留为来源版本，后续修改生成新版本，不覆盖原始 Run / Step 轨迹。
- 保存时记录来源 `run_id`、生成 Agent、节点选择依据和必要的权限要求。

### 13.2 Workflow 复用策略补充

- 动态 Workflow 默认保存到当前项目，用户可以提升为全局 Workflow。
- 保存时自动识别项目路径、分支、文件名、环境和任务输入等变量并参数化。
- 复用时填充参数后直接运行，命中 B2、高成本、跨项目或不可逆动作时按硬门暂停确认。

### 13.3 Workflow 失败演进

- 已保存 Workflow 运行失败后，Router 根据失败事件、证据和轨迹生成修改建议。
- 用户确认后才生成新版本。
- 失败运行本身和修改建议保留在原 Workflow 的运行历史中。

### 13.4 当前阶段暂缓技能与记忆管理

- 当前阶段不做用户可见的技能管理功能。
- 当前阶段不做项目 / 用户长期记忆管理功能。
- 不在任务卡增加技能和记忆配置入口。
- 后续可以保留事件引用和扩展接口，但不将技能或记忆注入作为当前产品能力。

### 13.5 轨迹第一阶段

- 第一阶段提供可诊断的 Run / Step 时间线。
- 时间线展示 Agent Turn、工具、文件、审批和错误事件。
- 支持从明确失败节点继续执行。
- 完整运行回放和任意节点重放暂不纳入当前阶段。

### 13.6 失败续跑入口

- 失败节点提供继续按钮。
- 任务卡顶部提供继续按钮，用于快速恢复当前 Run。
- 两个入口都指向同一套续跑校验和硬门逻辑。

### 13.7 远程展示范围

- 当前阶段不做远程任务轨迹展示。
- 当前阶段不做远程通知操作按钮。
- 查看、批准、继续和停止集中在现有 Web 任务卡与 Run / Step 轨迹界面。

### 13.8 Agent Connector 范围

- Agent capability matrix 只作为 Router 内部选择依据。
- 不新增 Agent 能力管理界面。
- Router 可根据任务契约和节点需求判断取消、流式输出、MCP、会话恢复、附件和无人值守等能力。
- 用户继续使用现有 Agent 配置和选择入口。

### 13.9 Harness / Model 绑定

- 一个节点在一次执行期间只使用一个 `harness + model` 组合。
- 同一 Run 的不同节点可以使用不同的 `harness + model` 组合。
- 节点选择和实际执行组合进入 Run / Step 轨迹。
- Workflow 保存时保留节点的组合要求和实际来源，具体参数化与可用性检查由实现阶段细化。

### 13.10 组合不可用时的复用

- Workflow 运行前检查节点要求与当前可用 Agent 组合。
- 原 `harness + model` 不可用时，Router 自动选择满足能力要求的兼容组合。
- 实际选择在任务卡或 Run / Step 轨迹中可见。
- 无满足要求的组合时进入现有暂停 / 失败处理，不静默执行不兼容节点。

### 13.11 动态计划可见性

- 动态 Workflow 生成后立即显示在任务卡中。
- 计划展示与执行同步开始，不增加统一的执行前确认步骤。
- 用户可以查看节点、依赖、Agent 组合和当前执行状态。
- B2、高成本、跨项目和不可逆动作仍按硬门暂停。

### 13.12 运行中编辑

- 动态 Workflow 执行中只允许编辑尚未启动的节点。
- 已启动节点及其事件、产物和 Agent 组合冻结。
- 修改尚未启动节点时产生新的动态计划版本，后续节点按新版本执行。

### 13.13 版本历史沿用现有 Workflow 设计

- 动态 Workflow 不新增独立的版本历史或回滚产品。
- 保存、编辑、发布和版本关系沿用 MindFS 现有 Workflow 设计。
- 动态运行只记录来源 Run、节点和执行轨迹，避免建立第二套 Workflow 版本体系。

### 13.14 调度与动态 Workflow

- 定时任务复用已保存的 Workflow。
- 动态 Workflow 生成只在手动任务中启用。
- 无人值守运行使用稳定、可审阅的 Workflow，不在每次触发时重新生成执行图。

### 13.15 动态 Workflow 触发条件

- Router 判断任务存在可并行工作、不同 Agent 能力需求或明确依赖时，自动生成动态 Workflow。
- 简单任务继续使用单 Agent Run。
- 用户不需要在创建任务时选择 Team 或动态 Workflow 模式。

### 13.16 动态 Workflow 保存条件

- 只有成功完成的动态 Workflow Run 才进入保存确认。
- 失败、取消或未完成的 Run 保留在 Run / Step 轨迹中，用于诊断和失败续跑。
- 失败运行中的节点结构和修改建议不自动进入可复用 Workflow。
