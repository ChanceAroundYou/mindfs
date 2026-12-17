# Router、Workflow 与 Node 资源模型设计

## 意图

消除 direct 执行模式，以 Workflow 定义与 Runflow 运行实例统一承载普通对话、工作流执行、内部收尾和监督重试。Router 可在当前 Task/root 范围内自由编排定义、运行图、节点、会话与工作树；系统只守明确的身份、安全和一致性边界。

## 已确认决策

- 用户可见的静态定义称 **Workflow**，运行实例称 **Runflow**；底层现有 Go 类型/表名可在实现中按迁移成本决定是否同步改名，但 API、CLI/UI 与 Router 语义必须统一用这两个名称。
- Workflow 可原位编辑并保存，也可另存为新 Workflow。原位修改只影响被编辑的定义；另存创建新 ID，不记录来源关系，不提供继承语义。
- Runflow 创建时复制 Workflow 图。Runflow 编辑只针对未完成节点；运行中的目标节点必须先停止，编辑成功后自动持久化并继续调度，不设 apply/switch 操作。已完成节点及其执行结果不能被修改或重跑。
- 可彻底改用另一个明确指定的 Workflow 启动全新 Runflow；新 Runflow 不继承旧 Runflow 的完成状态、NodeRun、Session 绑定或 Worktree 绑定。
- Runflow 图可经单独请求另存为 Workflow；CLI/UI 用户批准前不创建定义。批准绑定 Runflow revision；revision 已变化则请求失效，须重新审批。Router 没有批准自己的请求的工具/权限。
- 每个可运行节点（Agent 节点）必须且只能绑定一个 Session；不同节点可以绑定同一 Session。Session 来源可为新建、指定既有会话或 Runflow 主会话。Task 主 Session 由首个可运行节点的实际 Session 建立；后续普通对话 Runflow 默认继续使用 Task 主 Session。节点显式选择新 Session 不自动改变 Task 主 Session；显式变更 Task 主 Session 由 Router 操作并持久化。解绑只解除当前绑定，历史 Session 仍可查看。
- 节点默认并行；默认 harness/model 为 `claude`/`sonnet`。会话、harness、model 均可按节点指定。
- Worktree 默认使用 Runflow 主 Worktree；未启用 Worktree 时使用 main。Router 可因并行写入等隔离需求按节点创建 Worktree；每个 NodeRun 至多绑定一个 Worktree，一个 Runflow 可有多个。
- Runflow 的运行中节点通常通过向其 Session 追加消息来指导；改图前必须先停止目标节点。
- 普通直聊与“不用 workflow”都通过固定内置 Workflow 创建 Runflow。为保留现有连续对话体验，内置 Agent 节点默认绑定 Task 主 Session：首次创建时建立，后续 Runflow 继续复用；若用户/Router 显式选新 Session，则按节点配置使用新会话。
- worktree 自动收尾、supervision retry 等内部执行也接入 Runflow/NodeRunner；迁移完成后删除 `directExecutor`。系统不保留 direct fallback。

- 每个 Task 至多一个活动 Runflow。已有活动 Runflow 时，Router 可自行决定如何处理；若要另起 Runflow，必须先明确停止/结束旧 Runflow，再启动新 Runflow，不允许隐式终止或并行推进。
- **主 Session**：Task 主 Session 取首个可运行节点实际绑定的 Session；后续普通对话 Runflow 默认继续使用它。节点显式选择新 Session 只改变该节点绑定，不自动更换 Task 主 Session；更换主 Session 必须由 Router 明确指定并持久化。
- **共享 Session**：多个节点可以绑定同一 Session，但同一 Session 的 agent turn 严格排队串行。排队期间被取消/停止的请求不执行；执行结果归属发起该轮的 NodeRun。停止一个节点不停止其他节点对同一 Session 的排队请求。
- **编辑后的 NodeRun**：停止运行中节点后，编辑未完成节点必须创建新的 NodeRun attempt；旧 attempt、Session 与执行记录保留。失败节点可修改后重试；已完成节点及结果不可改写或重跑。
- **执行状态**：`running` 必须对应真实 NodeRun/进程事实，不得只存一个“运行中”意图状态而无执行实体。`unknown` 是需收敛的暂态；`retry_node` 必须检查 Session 与执行结果后将节点恢复、重试或明确失败，不得让 unknown 长期挂存。
- **状态操作矩阵**：为 queued/running/waiting/unknown/failed/cancelled/completed 等现存状态定义 retry、restore、cancel、interrupt、skip、set-status 的可用性、持久化转移和执行副作用，并以统一矩阵测试钉住。
- **工具占位符恢复**：识别 DeferredToolPlaceholder/未知工具名/错误参数等无效调用，返回可见诊断与真实 schema 获取指引；不空参盲调、不无限重试。Router prompt 按对象分组并明确动作选择判据。
- **审批隔离**：Router registry 只含 `request_save_workflow_from_runflow`，不含批准/拒绝处理器；CLI/UI 通过独立鉴权端点决议。通过的请求幂等，同一审批重复提交返回相同 Workflow 结果；拒绝、撤销、过期不创建定义。
- **节点类型范围**：本轮不新增条件节点执行语义；Session 必需性按现有可运行 Agent 节点与非 Agent 的门控/循环节点类型判定。
- **升级数据口径**：无旧格式兼容不等于删除数据。先清点 Draft、Version、Publish、tombstone、同步元数据与 Run 历史；能转换的转为 Workflow/Runflow，不能转换的保留原记录并报告。失败时原子回滚；任何未来物理删除须另行确认具体范围。

## 目标

- 执行身份链为 Task → Runflow → NodeRun；Workflow 是可保存定义，Runflow 是其可变运行快照。
- Workflow 与 Runflow 提供同构的 `inspect` / `edit` 核心操作，但对象、校验和保存语义不同：Workflow edit 保存到该定义或另存新定义；Runflow edit 只改本次运行图并自动保存。
- 图编辑使用明确的完整图或原子图操作，携带目标 ID 和期望 revision；CAS 冲突时拒绝并返回当前 revision，不静默覆盖。
- Runflow edit 不得改变已完成节点、其历史结果或已完成节点的语义/依赖；若编辑影响完成节点，拒绝并列出受影响节点。
- Runflow 启动/编辑后按图依赖并行调度可运行 Agent 节点；每个可运行节点恰有一个 Session 绑定，现有非 Agent 门控/循环节点不强制绑定 Session。本轮不新增条件节点语义。
- NodeRun 操作包含其 Session 投递/读取/绑定与其 Worktree create/switch/merge/finish；节点收尾只处理自身资源。
- Router 工具按 Task、Workflow、Runflow、NodeRun、User 分组；Session/Worktree 是 NodeRun 的子能力。canonical registry 驱动 prompt、SDK binding、schema、dispatch 和一致性测试，不保留旧名称 alias。

## 非目标

- 不新增独立 Worker 实体或 Worker CRUD。
- 不允许单个 NodeRun 绑定多个 Session 或多个 Worktree；多个 NodeRun 共享 Session 是允许的。
- Runflow 编辑不自动创建或更新 Workflow 定义；只有经用户批准的另存请求才创建 Workflow。
- 不提供 Draft/Publish/Version/继承语义，也不保留旧工具名 alias。
- 本设计不包含部署、分发或服务重启。

## 现状与约束

- WorkflowStore 当前以 Draft + immutable Versions + Meta 表达已保存 Workflow；发布产生版本，元数据包含版本同步与 tombstone 语义。
- WorkflowRun 持久化自身图快照；`patch_run` 直接修改当前 Run 图并持久化，因此重载后仍有效，但不回写 WorkflowStore 定义。
- NodeRun 已分别保存 `SessionKey` 与 `WorktreeID/Path/Branch`，重试会新建 NodeRun。
- ActivityService 当前保留 `directExecutor` 路径；Workflow 执行由 ActivityWorkflowExecutor 唤醒 driver，Agent 节点由 WorkflowNodeRunner 执行。现有工作尚未证明单节点内置 Workflow 在所有运行配置中都能接到实际 runner。
- Router tool specs 目前在注册时规范化新旧名称；提示词仍手写旧名称，SDK 绑定是否接受 alias 也尚未完成一致性实现。

## 方案与取舍

### A. 保留 Draft/Version 并在外层包装 Workflow

迁移面较小，但与破坏性升级、不再保留版本概念的要求冲突，排除。

### B. Workflow 定义 + Runflow 可变运行快照（采用）

Workflow 与 Runflow 是两个清晰对象。Workflow 可保存或另存；Runflow 从指定 Workflow 启动、编辑时自动保存并继续调度。Runflow 另存 Workflow 是独立的、经用户审批的动作。两类对象共享 inspect/edit 的工具结构，但各自校验与写入独立。

### C. 每次 Runflow 编辑都另存 Workflow

会把运行态意外变成定义，产生大量无意的新 Workflow，且违背 Runflow 自动保存但不固化的要求，排除。

## 工具与权限边界

工具按 Task、Workflow、Runflow、NodeRun、User 五组组织；Session 与 Worktree 是 NodeRun 的子能力，不单列调度层。canonical registry 同时驱动名称、对象层、可变性、输入 schema、prompt 分组、SDK binding 与 action dispatch；不保留旧名称 alias。

Router 在当前 Task/root 范围内自行决定启动、恢复、投递、编辑图、操作 NodeRun 及其 Session/Worktree、与用户沟通。系统只拒绝跨 Task/root、身份伪造、凭证隔离绕过、CAS/持久化不一致，以及未经用户确认的不可逆删除、对外发布或其他高影响外部操作。Runflow→Workflow 另存必须通过 CLI/UI 用户审批；审批工具不暴露给 Router。除这些禁区外，不用细粒度流程白名单、动作次数限制或重复审批限制 Router 的流程选择。

### Task

任务生命周期、命名、验收记录、人工交接与任务级暂停/恢复/取消。

### Workflow

定义列表/检查、创建、原位编辑保存、另存为新定义、删除。编辑以当前完整定义为基准，使用 revision/CAS；原位保存更新同一 Workflow 的当前内容，另存生成新 ID 且不保留来源关系。删除为不可逆操作，需用户确认。

### Runflow

指定 Workflow 启动新 Runflow；inspect/edit 当前运行图；修改自动保存并继续调度；彻底换用另一个 Workflow 必须启动全新 Runflow，不带入旧 Runflow 的运行状态。允许从 Runflow 图发起另存 Workflow 的审批请求，但只有 CLI/UI 用户批准后才创建定义，且批准绑定精确 revision。

### NodeRun 与资源子能力

状态、重试/恢复/取消/打断/跳过、模型/Harness/Session 绑定、会话投递与读取，以及 Worktree 创建、切换、合并、收尾。运行中节点优先通过 Session 追加消息；修改其图内容前必须停止目标节点。每个可运行 Agent 节点恰有一个 Session 绑定，不同节点允许共享 Session；现有非 Agent 门控/循环节点不要求 Session。每个 NodeRun 至多一个 Worktree；Runflow 可含多个 NodeRun，因此可有多个 Worktree。NodeRun 收尾只处理自身 Worktree。

### User

回复、提问、通知、审批。User 是沟通对象，不是执行层级。

## 内置单节点 Workflow 与统一执行

固定内置 Workflow 有系统保留 ID 和稳定单 Agent 节点结构，不进入用户 Workflow 集合，不接受编辑或删除。普通消息与“不用 workflow”均启动该 Workflow 对应的新 Runflow，并执行 Agent NodeRun。该节点默认绑定 Task 主 Session：首次从首个可运行节点的实际 Session 建立，后续普通消息 Runflow 默认继续复用；显式选择新 Session 只改变该节点绑定，不自动改变 Task 主 Session。Agent/model/tier、Harness、Session 与 Worktree 策略作为本次 Runflow/NodeRun 参数，不修改内置定义。

worktree 自动收尾、supervision retry 等内部执行也接入 Runflow/NodeRunner；迁移完成后删除 `directExecutor`。系统不保留 direct fallback。

## 持久化与破坏性升级

- Workflow 是当前定义内容；revision 只用于 CAS/并发控制，不作为用户可见版本链，不提供 Draft/Publish/继承。
- Runflow 启动时保存 Workflow 图快照，后续 Workflow 编辑不改变已有 Runflow。
- Runflow edit 采用目标 Runflow ID、期望 revision 和原子图操作（或完整图）；成功后 revision 前进、自动持久化并继续调度。CAS 冲突不覆盖更新内容。
- 完成节点及其结果不可编辑/重跑；变更若会改变完成节点的意义或依赖，拒绝并报告受影响节点。运行中节点先停止，再修改；一般通过向其 Session 追加消息解决，不建议频繁改图。
- Runflow 另存 Workflow 的审批请求包含 Runflow ID、revision 和图摘要；审批时校验 revision 未变。批准后创建新 Workflow ID；拒绝、撤销、过期均不产生定义。
- 新 Runflow 必须明确指定 Workflow；不继承旧 Runflow 的节点状态和资源绑定。节点配置决定会话来源、Harness/model 与 Worktree 选择。
- 彻底破坏性升级：移除 Draft/Version/Publish 及旧 Router 工具 alias 和旧执行入口。升级方案必须明示旧数据处理：转换哪些现存记录、保留/报告哪些无法转换记录、升级失败如何原子回滚；不静默丢弃数据，任何物理删除须先确认具体范围。

## 验收

1. 普通对话、“不用 workflow”、内部收尾与监督重试均经 Workflow/Runflow/NodeRunner 执行，无 direct fallback 或 `directExecutor`。
2. 每个可运行 NodeRun 有且仅有一个 Session 绑定；多个节点可共享同一 Session；门控/循环节点按现有类型不要求 Session。
3. 新 Runflow 按指定 Workflow 启动，图为启动快照；Workflow 保存变化不影响既有 Runflow。
4. Workflow 可原位保存或另存新 ID；Runflow edit 自动保存并继续调度，完成节点不变，运行节点先停再改；revision 冲突拒绝覆盖。
5. Runflow 另存 Workflow 要经 CLI/UI 批准且绑定 revision；Router 无 approve 能力；重复批准幂等。
6. 默认并行调度、`claude/sonnet`、Task 主 Session 与 Runflow 主 Worktree 规则均被行为测试覆盖；共享 Session 排队、取消及 NodeRun 结果归属均有测试。
7. NodeRun Worktree create/switch/merge/finish 有越界、一致性和冲突保留测试。
8. canonical registry、prompt、SDK binding、schema 与 dispatch 一致；旧名称不接受，未经授权的 approve 调用失败。
9. `running` 始终对应真实执行事实；unknown 的 retry 收敛；NodeRun 状态/动作/迁移矩阵测试完整。
10. 无效/占位符工具调用有可见诊断与有限恢复；prompt 不含流程白名单和动作上限约束。
11. 破坏性升级数据清单明确，迁移具有原子失败回滚；不保留旧 Draft/Version/direct 兼容执行路径，也不未经确认物理删除旧数据。
12. `go test ./server/...`、surface inventory、`make check-upstream` 全通过。

## 实施阶段

1. 完成现有半成品清理；Task 1–3 已提交的工具 metadata/别名/权限改动纳入最终 surface 重构基线，不重复实现。
2. 先建立 Workflow 与 Runflow 的存储/API 契约和升级盘点：Workflow 原位保存/另存；Runflow 快照、edit 自动保存、CAS、单活动 Runflow。明确旧数据库记录转换/清理清单、失败回滚及 UI/CLI 更新范围；任何实际不可逆数据删除前单独确认范围。
3. 先写行为测试，再接通固定内置 Workflow 的真实 NodeRunner 执行、Session 继续和每轮 Agent/Harness/model 参数；普通留言与“不用 workflow”不再走 direct。
4. 接通 Runflow 编辑与运行状态控制：完成节点保护、运行中节点停止后编辑、原子保存并继续调度；加入从指定 Workflow 启动全新 Runflow 的行为。
5. 建立 NodeRun 单 Session 绑定、节点间 Session 共享/投递序列化、主 Session 和主 Worktree 规则；提供 NodeRun Worktree create/switch/merge/finish。
6. 将内部 Worktree 收尾与 supervision retry 迁移到 Runflow/NodeRunner，并删除 `directExecutor` 与旧 direct 新写入口。
7. 实现 Runflow→Workflow 另存审批（CLI/UI 批准、revision 绑定、幂等）；没有用户批准不得产生定义。
8. 完成 Router 工具 canonical registry、Task/Workflow/Runflow/NodeRun/User 分组、prompt/SDK/schema/dispatch 一致性和负向硬边界；删除旧 alias 与旧名称。
9. 更新 scope/customization 登记与历史裁决；跑全量测试、surface inventory、`make check-upstream` 和独立审查。不部署、不推送。

## 已知实现风险

- 现有 `ActivityService` 仍有 directExecutor 和旧 choice 字段；删除必须覆盖普通消息、内部收尾、retry 和直接执行器所有调用点。
- Workflow 与 Runflow 当前类型、存储结构耦合 Draft/Version/Publish；破坏性迁移须盘点数据库/同步/CLI/UI 使用者，给出明确的数据转换/清理清单和原子回滚策略。
- 当前每任务至多一个非终态 Runflow 的约束作为产品不变量保留；Router 需要另起时必须显式停止/结束当前 Runflow，再创建新 Runflow。
- Runflow 主会话/主 Worktree 的选择、节点显式绑定、共享 Session 并发投递必须有统一的数据模型和序列化机制。
- Runflow edit 要区分调度图编辑与已完成节点结果；活动节点停止、原子保存、恢复调度的状态转移须可重放。
- Runflow→Workflow 用户审批要防 revision 漂移和重复批准。
- Router tool surface 横跨 kanban、api SDK、prompt、CLI/UI 和 golden inventory；破坏性重命名要同步删除旧断言，而非留 alias。
