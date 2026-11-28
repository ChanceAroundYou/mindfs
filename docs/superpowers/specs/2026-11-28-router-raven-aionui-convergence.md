# Router 负责人化与 Raven / AionUi 吸收计划收敛稿

- 状态：讨论稿
- 日期：2026-11-28
- 工作区：`task/router-message-advancement`
- 目的：确认已批准设计、实现计划和外部项目吸收项的关系，形成下一轮讨论的边界
- 执行状态：本稿只用于理解和收敛，不启动任一计划的实现任务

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
