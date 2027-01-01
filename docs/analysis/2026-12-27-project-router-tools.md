# Project Router 工具：源码契约与目标操作映射

> 证据范围：本地派发基线 `28530643` 的源码、CLI help 和仓库 golden。该基线没有线上核验。本页把可定位的当前注册与 12 月 31 日目标操作分开；`目标`栏不是当前可调用 API。
>
> 产品原则见[Project Router 基线](../project-router.md)，分阶段工作见[生命周期计划](../plans/2026-12-23-task-lifecycle.md#p0–p5-目标路线与退出条件)。

## 12 月 31 日执行分支增量

以下入口更新至 1 月 1 日的本地候选，供更新后的项目主对话使用。按回合查询 `router_capabilities`，旧客户端沿用下文基线。普通会话的 CLI 和 MCP 保留原来的任务入口，不注册负责人写工具。

| 需求 | 调用与后续核查 |
|---|---|
| 读项目进度 | `project_inspect(view="overview")` 按编号列出每页 20 张未归档卡及依赖。续页带回 `after_task_number` 和 `snapshot_task_number`。编号上界固定，状态随读取时刻变化，已归档项退出。续页的两个编号须能在本项目查到，越界时从首页重读。首屏汇总未归档任务的容量、并发、工作树冲突、待批与 Worker 问题。`running_tasks` 统计任务头，`running_workers` 只计当前运行记录，`unknown_tasks` 单列无法确认的任务。历史用量与逐卡细节用 `project_inspect(view="resources")`。计划表尚未建立时 `planning.state=not_initialized`，已有表但没有计划时全景显示 `none`，查询失败显示 `unavailable`。 |
| 回看主对话 | `project_inspect(view="history",query="范围")` 按当前绑定查工作台用户原文与有收据的答复。续页用 `snapshot_seq` 和 `before_seq`。按 `task` 找原始拆卡消息与邻文，`around` 可选 1 到 4 条，未指定或为 0 时取两条，精确单卡的 `original_request` 提供引用。也可用 RFC3339 的 `after_time`（含）与 `before_time`（不含）筛选。失效快照或错误偏移需重读。按原文定位时传 `message_id`，`around` 取 0 到 4。长消息的正文与答复分别按返回的字符偏移传 `body_offset` 和 `answer_offset`，与按字节读取证据的接口分开。 |
| 普通任务独审 | 已知完整范围时首轮传 `delivery_files` 和 `dependency_files`。复核器可读本代唯一成功执行者的脱敏摘要和可选验证记录。摘要不替代文件、正式报告或送达回执。整树 `owner_evidence` 还要求完整工作区干净且交付范围可证。项目根直接用 `router_git_inspect`，仅查独立工作树时传 `task_id`。 |
| 复核缺证 | 实物满足目标、仅缺验收凭据时，独审只在 `evidence_missing` 填缺口，返回 `uncertain`、`findings=[]`、`missing=[]`、`defect=null`。旧双列回执仍要求两列一致。负责人从 `project_inspect(view="review")` 读取实际的 `review_missing` 来源，核对原卡与版本后再补证。混合问题不能作为纯缺证自动补派。 |
| 查后台交付 | 从工作台用户消息拆出的任务，经 `project_complete_task` 正常完成、后台提出的 `project_archive_task` 实际归档后，原主对话可见一条独立回复。历史中 `source=task_delivery`、`role=router`，工作台中 `kind=delivery`、正文在 `answer`。以完成动作去重，无须新增收件或唤醒。例外收口和无可核对原始请求的任务不发此回复。 |
| 直接派发 | 负责人在工作台用户回合可用 `project_create_task(name="核实交付",task_seq=0,launch="ordinary")`。支持 agent、model、effort 和 create_worktree。请求重试保留序号及全部参数，核查实际执行记录。省略 launch 保持原有建卡语义。 |
| 接续或对账 | 本轮精确 `project_tasks` 返回 `summary.single_worker` 时，`project_control_node` 可省执行行。目标变更先重读，多节点需显式指定。批量对账用 `project_manage(management={op:"reconcile_actions",actions:[{task:"#315",approval_id:"原审批号"}]})`，每批最多 10 项，逐项读 result.status。只核原动作，未知项不重发。 |
| 批量完成与归档 | `project_manage` 的 `management={op:"batch_write",writes:[{request_id:"finish-1",task:"#1",op:"complete_task",summary:"核验依据"},{request_id:"archive-1",task:"#1",op:"archive_task"}]}`。每批 1 至 10 项，逐项执行原有策略。先查每项 state，再查 result.state，只有 processed 表示已处理。跨回合以原号和原参数查结果，同号异参冲突。本批同卡的完成请求未决时，阻止换号完成和归档。原号仍可查，明确失败后可纠正，其他卡独立处理。归档后用原号和原参数只读核对回执，不恢复写入能力。跨批次也应按原号查证，禁止换号重试未知动作。 |
| 直接改文档 | Linux 上负责人在工作台用户回合用 `router_read_file` 读取项目主树文档首段，拿到 version 后给 `project_edit_document` 传 path、version、old_text、new_text。限普通 md、txt、rst 文档，原文唯一。新建传 `version="absent"`、`old_text=""`，不覆盖已存在的路径。重读并核对差异，结果未知用 `project_inspect(view="document_receipt",request_id=原号)`。没收到号则用原 message_id 与 path 查同回合记录，按 next_offset 续页并检查版本，不能据此重发。 |
| 跨项目 | 同账户已登记项目使用 `project_peer_status`、`project_peer_create_task` 和按用户要求的 `project_peer_select`。工作台用户回合给 status 带 node、root 和 path，读取本机或已连接节点的普通文档，限 16384 字节。用 `project_peer_edit_document` 在同一目标传 path、version、old_text、new_text。新建规则与本项目相同。跨回合使用 `project_peer_status` 携原 node、root、path 及 `document_request_id`（原用户消息号）查询目标回执，核对 expected_version 与文件，未知结果禁止重发。 |
| 审阅回信 | `project_session_review` 可指定本机普通会话或同项目当前 Worker 的精确会话号。由原接收会话用 `mindfs project review-reply --request <请求号> --reply <内容>` 回信。不可另选收件人。跨节点限显式映射到同一项目的活动 Worker。用 `project_session_review_status` 按原号查询，分清来源状态、远端 `peer_delivery`、回信和实际操作。 |
| 资料申请 | Linux Claude 的受限文件执行模式可用 `worker_resource`。负责人收到事件后，用 `project_manage` 传 task 和 management 的 op（allow_resource、deny_resource 或 revoke_resource）、request_id 和理由 entry。仅限同机已登记、与工作区不重叠的资料目录中的现有普通文档。Worker 先 read 取 version，write 带完整内容与唯一 operation_id，未知用 status 核原号。published 只表示已发布，verified 表示读回一致。带同一 request_id、path 和 version 用 action=check 校验。Linux bubblewrap 仅向子进程传递该文件快照，check 可用 `wc -c`、`wc -w`、`git hash-object` 或 `git diff --check`。后者核对全文空白，不包含其他文件。撤销或隔离失败时停止。 |

## 读工具时的规则

1. 先读当前回合绑定的 schema。普通 Router、项目主对话和公共 CLI/MCP 分别核对下文三份清单。CLI 以 `mindfs task --help`、`mindfs project --help` 为准。网页和其他客户端有各自版本。
2. 注册表存在只证明源码包含该工具，不证明某节点已部署或当前会话有权限。`project_inspect` 空结果只代表对应视图无记录；错误/缺表必须显示不可用。
3. 先核对对象、项目/任务、来源和权限，再读完整历史或执行操作。跨节点请求用稳定 key；受理、送达、执行和结果分别查回执。
4. 离线 trace、只读页面分析和隔离真实 Browser 是三种不同能力。`router_browser_inspect` 一类 trace 读取不代表已连接真实浏览器。

## 当前源码可定位入口

| 当前入口/工具族 | 当前能证明的事 | 不能从名称推出的事 | 主要实现/注册 |
|---|---|---|---|
| Router canonical registry | 任务、Workflow、Runflow、Node、User 以及只读检查的工具 schema 和 handler 在一处注册；旧名不保证有 alias | 不是对象化项目全景 API，也不是所有项目工具都在此表 | `server/internal/mindfs/router_tools_specs.go`、`router_tools.go` |
| Task: inspect/rename/complete/archive | 当前任务可检查、改名、完成或归档等；操作要按当轮边界授权 | 完成和归档不是“验收成功”的同义词；归档不代表部署或合入 | router registry；普通 CLI 为 `task get`, `task complete`, `task archive` 等 |
| Workflow / Runflow | 可列读/改 Workflow、检查/启动/暂停或编辑运行副本；复杂图的实际节点执行有持久记录 | 普通 Task 不应被迫先手工组织 Workflow/Runflow；工具存在不等于普通任务默认使用它 | registry、`workflow_builtin`、Runflow runtime |
| Node / Session | 检查节点、读关联会话、发送指令、答复及选择配置等受限操作 | Worker 自报、消息排队或 Node 状态不能单独证明交付 | registry、`project_dialog_*`、执行回执 |
| 只读项目/代码证据 | 项目检查视图、文件/日志/Git/资源查询等可查当前有权限的范围 | 只读命令不等于任意 Shell；分页没读完不能称完整历史 | `project_observation.go`、`router_tools_*`、read boundary |
| 项目 CLI | `mindfs project status --root <id> [--node <node>]`；`select`；`create-task` 支持 `--worktree`，仅指定 `--node` 时接受 `--task-key`。还有 `review-reply` | 受管普通会话本机建卡限当前项目。跨节点读权限不能推导建卡权限 | `cli/cmd/agent_cli_project.go`，以 `mindfs project --help` 为准 |
| 普通任务 CLI | `task create` 有 agent/model/effort/defer/worktree/Workflow 选项；`task get/runs/list` 查任务与执行，`task message` 写入留言或进度报告 | 默认直接执行不能被误述成 Router 先规划；命令受理不能当 Worker 启动回执 | `cli/cmd/agent_cli_task.go`，以 `mindfs task --help` 为准 |
| 项目专用工具/peer | 项目建卡、项目检查和 peer 状态/选择/建卡有独立处理路径 | 不假设任一项目操作能跨项目、跨节点写入或自动通过审批 | `project_native_intake.go`、`project_exec_gate.go`、项目 API/工具；具体 schema 逐版本看注册 |

当前项目回合还会动态绑定一组非 `router_tools_specs.go` 工具。源码可定位名包括只读 `project_tasks`、`project_inspect`、`project_find_files`、`router_capabilities` 和 `project_peer_status`，以及写入 `project_create_task`、`project_peer_select`、`project_peer_create_task`、`project_manage`、`project_record_acceptance`、`project_request_repair`、`project_complete_task`、`project_archive_task`、`project_control_node`、`project_control_run` 与 `project_review`。可见集合按回合来源和能力动态缩小；此清单是源码名，不是任一部署或调用方的完整可用清单。

三份 golden 分别钉住不同工具面，不能互相替代：`server/internal/mindfs/testdata/router_surface.json` + `TestRouterToolSurfaceMatchesGolden` 是普通 Router registry；`server/internal/mindfs/testdata/project_router_surface.json` 由 API `project_surface_test.go` 的 `checkOwnerSurface` 读取，`TestProjectDialogActualBindingsAdmission` 与 Codex `TestProjectRouterWireTools` 核对项目回合实际绑定；`cli/cmd/testdata/surface_inventory.json` + `TestSurfaceInventoryMatchesGolden` 是 CLI/MCP 动词。增加、删除或改名必须同步实际受影响的 golden 与使用文档。验证命令为：

```sh
go test ./server/internal/mindfs -run '^TestRouterToolSurfaceMatchesGolden$' -count=1
go test ./server/internal/api -run '^TestProjectDialogActualBindingsAdmission$' -count=1
go test ./server/internal/agent/codex -run '^TestProjectRouterWireTools$' -count=1
go test ./cli/cmd -run '^TestSurfaceInventoryMatchesGolden$' -count=1
mindfs task --help
mindfs project --help
```

上述是复现路径；本卡是否执行测试按实施核验记录报告。帮助命令展示本机安装版本，不自动代表源码二进制或其他节点。

### 按问题选择现有入口

以下为派发基线的角色与工具。普通会话先查 `mindfs-controller`，执行者查 `mindfs-worker`，项目对话使用运行时注入的 `mindfs-project-router`。公共 MCP 的 `task_create` 和 CLI 的 `task create` 共享普通建卡请求。项目工具参数见 `server/internal/mindfs/project_observation.go`。

| 问题 | 读取顺序 | 如何解释 |
|---|---|---|
| 这张卡谁在做 | `project_tasks` 确定对象，`project_inspect` 传 `task`，依次看 `diagnosis`、`runs`、`nodes`，必要时读对应会话 | 当前绑定、执行行和最后产出一起判断。任务头不能证明执行者活跃 |
| 预约有没有接续 | 看 `schedules`、`routing` 和 `wake`，用内部消息号查 `message_receipt`，再对 `operations` 和 `receipts` | `skipped` 要读原因。旧调度让位于项目侧、过期 Run、内部无动作都可能呈现跳过。消息号、事件号和请求号不可互换 |
| Worker 在等谁回答 | `project_inspect` 指定 `view=pending` 和任务，从 `worker_questions` 取当前问题。用原任务的 `project_control_run` 传 `run_id`，在 `control` 中传 `mode=answer`、`revision`、`reason`、`ask_id` 和 `answers` | 只答权限内的技术问题。账户审批另看 `items`，不能用答题代批。旧问题失效时先刷新，分别核对答复送达与实际接续 |
| 为什么没有反馈 | 核对内部回合、动作回执和工作台答复。独审投递按 `review_next_before` 续到 `review_before` | `internal_turn_only` 表示内部处理；答复存档、终端送达和用户批准分别举证 |
| 证据读全了吗 | `owner_evidence` 指定任务和当前 Run，按返回的 `next_offset` 顺序读到 `snapshot`。默认每页 12000 字节，`page_size` 范围 1–48000 | 不用字符数推偏移。游标停滞或版本变化要查原因。完整快照只证明这次证据读取，仍需核对所需原件 |
| 需要项目负责人修正原卡 | 普通受管会话按[原卡指南](../features/conversation-driven-tasks.md)使用 `task message`，同账户主控可指定远端项目。源码见 `project_peer_message.go` | 目标端核对受管任务、来源、停止和撤销。复用原请求，入队后查实际动作。该文字入口不允许夹带工作流、模型或审批 |
| Worker 有新发现 | 同项目用 CLI `task message` 或公共 MCP `task_message` 报告。项目审阅请求由收到请求的本机会话用 `project review-reply` 原号回复 | 进度报告和审阅回复都不产生授权。P4 只允许 Worker 主动联系本项目 Router 或沿已有请求回信 |

## 目标操作映射

下表的名字只表示项目对话的**拟议职责**，不要当作现有命令或必须新增的工具清单。以对象和独立意图命名，优先沿用已有实现。常用操作常驻，高级能力按需加载。若两项操作的权限、失败处理或结果不同，保留各自语义。公共 MCP 已有的名称和参数不随项目工具重命名。

| 拟议入口 | 典型请求与结果 | 当前复用点 |
|---|---|---|
| `project_overview` | 一次看目标、变化、依赖、阻塞、可用资源、待答和成果。携上次游标只返回变化及来源。某节点读失败，保留其他节点与失败原因 | `project_tasks`、`project_inspect` 的 plan、resources、pending、operations 及工作台 |
| `project_history` | 按关键词、时间和关联任务定位讨论，凭消息号读取原文、邻近问答和下一页，区分用户裁决与模型建议 | 既有项目对话存档、答复账本，补足 `message_receipt` 的截断限制 |
| `task_inspect` | 一次读取指定任务的原始目标、当前执行者、会话、进展、问题、证据和下一页引用。待决动作与实际执行并列 | diagnosis、events、runs、nodes、receipts、acceptance、worktrees |
| `task_dispatch` | 指定新目标或已有卡，带执行偏好及请求号。给出实际到达的阶段、对象 ID 和后续核对入口。保留只建卡选项 | `project_create_task` 只建卡，普通执行走 `ordinary_launch`，统一首发 |
| `task_resume`、`task_repair` | 用原卡及读取时的版本引用接续，返修附具体反例或缺口。已换代则要求重读 | `project_control_node`、`project_request_repair`、`project_manage` |
| `worker_inspect`、`worker_answer` | 查原问题、执行上下文和代次，直接答复。问题已过期则返回现状，不让用户代传 | `project_inspect(view=pending)`、`router_read_node_session`、`project_control_run` 的 `control.mode=answer` |
| `peer_project_inspect`、`peer_task_dispatch` | 同账户 Router 显式指定节点和项目，可直接协调、读写，无需目标 Router 代批。Worker 只可向本项目 Router 主动请求，或按已有请求回信 | `project_peer_status`、`project_peer_create_task`、会话审阅及收据。现有入口各有范围 |
| `task_evidence`、`task_review`、`task_decide` | 核对同一成果版本、测试与风险。证据不全先补读，有实质反例才返修，必要独审单独留证 | owner_evidence、`project_review`、`project_record_acceptance` |
| `task_close`、`task_disposition` | 条件满足时一次请求完成日常收尾，各步有独立回执。例外处置和正常验收分开，合入、回收和发布按原范围判断 | `project_complete_task`、`project_archive_task`、`project_disposition` |
| `action_reconcile` | 按原动作号核对结果。无法判断时只停止该动作的重放，继续无依赖事项 | operations、`project_manage` 的对账能力 |

**组合示例**　用户要同时查三张卡时，批量拉取独立事实，逐卡列结果和错误。用户要求完成并归档时，若完成已生效但归档失败，保留已完成证据，只处理归档。批量读取与连续写入的失败处理不同。显式 Workflow、附件以及 Harness 原生能力按场景使用，不塞进通用管理入口。

## 协议与恢复要求

- **逐项回执**：批量操作逐项有请求 ID、对象 ID、状态、错误类别、目标端回执和后续查询指针。不能用批次整体 200 覆盖部分失败。
- **幂等与未知**：相同请求 ID 和相同参数复用原结果或给出核对原回执的入口；参数冲突报冲突。启动后若缺少效果证据，状态为 unknown，先按原请求号对账，不建新请求重放。
- **版本与迟到回调**：绑定、Task/Run 代次、配置快照和交付版本共同约束写入。过期或迟到结果可记入历史供查证，不能改当前投影或复活终态。
- **历史与压缩**：项目概要说明水位、最近变化和待看项；原文/附件/事件按需读取，分页有稳定游标。摘要必须保留来源引用，压缩和恢复不创建新的业务事实。
- **权限**：目标节点再次核对调用者、项目实例、当前绑定、用户限制和停止/撤销。收到消息或认识同一账户不等于获得写权限。必须用户决定的操作保持审批待办，不代批。
- **失败分类**：读取失败、工具 schema 错、超时、远端不可达、权限拒绝、业务缺陷和结果未知应区分。修复工具通道不能伪装成产品缺陷；队列 accepted 不算执行完成。

## 性能与端到端比较

按[量化验收](../project-router.md#量化验收)做同场对照。分别测项目全景、单卡诊断、派发、技术答疑、收尾、批量读取、跨节点失败恢复。记录从用户输入到首个有效答复、Worker 实际启动、结束后负责人接续的时间。工具调用数与底层查询次数一起报，防止把多次串行等待藏到一个接口里。离线 trace、隔离测试与真实设备分别统计。无完整数据时标待测。

## 保留的历史与隔离材料

本文件此前的工具矩阵按 12 月 27 日候选视角记录了授权策略、旧工具缺口、双端客户端测试与隔离用例。历史数字和测试边界继续保留在对应报告与 task-lifecycle 计划的实施记录中；它们不能直接作为 `28530643` 当前线上能力或本次方案完成证据。旧 Task Router/试点入口只用于迁移定位，不是今天推荐的用户操作方式。

---

## 2026-12-27 原矩阵（历史记录）

以下原文保留当日的候选工具、审批规则和隔离验收材料。字段、工具可见性和节点能力均按当时上下文描述；用于追溯历史裁决，不覆盖上文的 2026-12-31 源码分层，也不证明当前线上行为。
历史原文把旧 Task Router 的 `router_surface.json` 与项目主对话工具混写；现行项目绑定必须按上文的 `project_router_surface.json` 及其实际绑定测试核对。

# 项目负责人实际工具与验收矩阵

2026-12-27。本文回答三个问题：本轮实际能调用什么、每个写入动作由谁决定、结果怎么查和怎么恢复。产品口径见[策略放行与人工确认](../project-router.md#策略放行与人工确认)，实施进度与验收记录见[接管计划](../plans/2026-12-23-task-lifecycle.md#接管与退役验收)。

**证据分级。** 「双端实调」指真实客户端连接隔离的模拟模型服务调用指定工具并取得业务返回；「双端入参」指在该客户端模型请求中见到工具定义；「Go 实调」指服务级验证，不推断已完成线上模型调用；「测试断言」指本基线代码中的隔离用例；「历史联测」指接管计划里记录的此前运行结果，本轮未重跑。**下表历史测试的基线是本地 main `88de86ca` 的源码与隔离测试，不代表线上部署状态。** 部署与线上现场按接管计划单列核实。

**接口状态（2026-12-28）**：下方调用样本和运行时字段记录已发布旧版基线；G-WUV 的新 UI/API 形状是本地候选，尚未部署。候选工作台 JSON 以 `managed_tasks?: { task_id: string; review?: { run_id: string; state: string } }[]` 取代 `pilots`，不再包含 `occupied`、`pilot_task` 或读取续期字段。真实卡片列表仍按任务自身的 `project_managed`、节点、根目录和归档状态筛选。候选 `project_inspect` 移除 `preflight` 视图，`router_capabilities` 移除 `pilot_task` / `eligible`，目标条目使用 `task_id` / `available_for_task: boolean`。这项改名和删除均不代表现网已切换。

### G-WUV 本地工具变化

| 入口 | 使用与验收 |
|---|---|
| `project_tasks`、`project_inspect` | 在筛选与翻页前核对项目范围。用 `receipts` 查询节点事件的 Run 与序号，用 `owner_evidence` 逐页核对任务工作树 |
| `project_create_task` | 任务、首条留言、项目绑定在同一事务落库。按原消息和 `task_seq` 重试可复用原卡和已投递提案 |
| `project_request_repair`、`project_control_node` | 再次返修、恢复或排队续聊需核对 `repair_source`。支持原用户消息、直接前置结果与结构化反例，见[来源校验](../project-router.md#项目任务的验收返修和归档) |
| `router_start_runflow` | 已有工作流时核查新的本卡指令或前一阶段有效验收，换图和普通项目闲聊不能触发重复执行 |

12 月 28 日增量核对以 home 的 `f1f6a808` 为准。#310 的原节点已收到负责人答复。#312 在依赖解除且没有待答问题后，经显式接续进入原 Run 第 3 代。二者均有实际执行记录。原节点接续与交付复核分别核对。

按运行时输入核对时先调用 `router_capabilities({})`。返回清单来自本轮注入审批工具之后的最终绑定，当前工具的受理条件仍由服务在调用时重查。模型端没有成功建会话时无法从会话内自查，需要查看适配器错误。

## 已发布旧版工具能力：approval_policy 实测基线

`router_capabilities` 每项返回 `registered`、`bound`、`available`、`reason`、`approval_required` 和 `approval_policy`。这条分界是机器可读的，不靠模型或文档推断：

| 字段 | 取值 | 含义 |
|---|---|---|
| 动作工具 `approval_policy` | `owner_routine_auto; high_risk_requires_approval; timed_delegation_requires_approval` | 常规动作由负责人策略放行；高风险动作和限时委托仍需人工审批 |
| `project_review` 追加 | `direct_reply_requires_approval` | 纯回复复核的范围确认必须由用户作出 |
| 目标级 `approval_policy` | `owner_policy` / `timed_delegation` / `unavailable` | 当前卡落在长期负责人、限时委托还是不可用 |
| `approval_required` | 布尔 | 只在该动作确实落在人工侧时为真 |

两条容易误读的事实：

- **长期负责人绑定不要求人工审批组件在线。** 绑定有效即可执行日常动作；到期时间只属于限时委托或执行租约。
- **限时委托必须有审批通道且未过期。** 到期即失效，续期由用户作出；旧批准不能延长到原期限之外，也不能转给新负责人。

`reason` 单项取值是本表旧版实测字段：`task_router_only`、`pilot_required`、`pilot_ineligible`、`approval_channel_missing`、`workspace_user_turn_required`、`transcript_port_missing`、`not_bound_this_turn`、`not_registered`、`adapter_image_result_unsupported`。其中 `pilot_required`、`pilot_ineligible` 属于待退役的逐卡试点原因；候选目标资格统一由 `available_for_task` 表示。未通过入口授权时不会向模型下发自查工具。`decision_version_changed` 由外部上下文先改动计划引起，**只把写入与可变更工具标为不可用**，读取与观察仍然可用；在新回合核对变化后再继续写入。

## 读取与查证工具

下表中「任务」指旧 Task Router 的静态注册表，实际回合还受 turn gates 限制。项目的事件回合按主对话契约处理。

| 项目工具 | 任务 | 主对话何时可用 | Codex / Claude 证据 | 调用与限制 |
|---|---|---|---|---|
| `router_capabilities` | 无 | 读取授权 | 双端入参，Go 实调 | 注册、实际绑定、不可用原因、`approval_policy`、提案通道、当轮请求与下轮配置。指定 name 查 Schema。无法确认供应商最终路由 |
| `project_tasks` | 无 | 读取授权 | 双端实调 | 精确 ID 或编号，含归档。列表按 offset 翻页。旧字段仅兼容解码 |
| `project_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 本根只读视图，审批额外核对主账户。按事件及执行行取证 |
| `router_list_attachments` | 无 | 读取授权 | 双端入参，Go 实调 | 按当前项目主对话的已消费或已答复消息查引用，排除已停止消息 |
| `router_read_attachment` | 无 | 读取授权 | 双端入参，Go 实调 | UTF-8、DOCX 正文及带文本层的 PDF，按字符分页 |
| `router_view_image` | 无 | 当前项目读取权限 | Codex 客户端向模拟服务返回 input_image，Claude Code 实际 CLI 向模拟模型服务返回可解码的原生 JPEG，上传附件另经 SDK 验证 | 用户图片、工作树截图和 Playwright 录屏帧。沿用项目读取范围与图片大小限制。适配器不支持图片结果时返回 `adapter_image_result_unsupported` |
| `router_read_resource` | 同名不同操作 | 读取授权 | 双端入参，Go 实调 | 项目侧按相对路径读报告，旧 Task Router 的 scope、task 和 worktree 操作不会转接 |
| `router_browser_inspect` | 无 | 读取授权 | 双端入参，真实 Playwright 录制包离线验证 | 只读录制的 DOM 片段、控制台警告和错误、页面异常及帧号 |
| `project_find_files` | 无 | 读取授权 | 双端入参，Go 实调 | 目录和文件名查询 |
| `router_search_code` | 无 | 读取授权 | 双端入参，Go 实调 | 字面量和文件名 glob，返回行号、上下文、截断与后续 offset。单文件 1 MiB，每次最多 2 万项、64 MiB。scan_incomplete 时缩小目录 |
| `router_git_inspect` | 无 | 读取授权 | 双端入参，Go 实调 | 默认查分支、HEAD、脏文件与统计。history 或 commit 二选一，不接受任意选项 |
| `router_read_archive` | 无 | 本项目主对话的当轮读取授权、Live Compact 已开启 | Codex 与 Claude 客户端连接本地模拟上游，验证折叠、分段回读和统计 | 只接受当轮折叠卡的 `archive_id`。可选 `offset` 和 `max_bytes` 以 UTF-8 字节计，每次最多 16 KiB，按 `next_offset` 续读。回合结束后编号失效 |
| `router_read_file` | 有 | 读取授权 | 双端实调 | 文件范围，拒绝敏感路径和链接 |
| `router_read_log`、`router_read_git_diff` | 有 | 读取授权 | 双端入参 | 既有日志尾部与单文件差异能力 |
| `router_validate_runflow` | 无 | 读取授权 | 双端入参，Go 实调 | 预检内联图的结构与节点参数，不申请审批或启动执行 |
| `project_peer_status` | 无 | 主控项目主对话的有效读取回合 | 回合、收据与目标端校验测试 | 只读查询已连接节点项目，重新核对两端绑定及来源权限 |
| `project_peer_select`、`project_peer_create_task` | 无 | 主控项目主对话的用户工作台回合 | 双端模拟中继、目标选型、幂等建卡及回合失效测试 | 目标项目重新核验绑定和停止状态，不改变目标端权限 |
| `project_create_task` | 无 | 原始工作台用户消息、有效绑定和审批账户 | Codex 实调，Claude 名称校验 | 建卡回执与 Worker 执行是不同证据；旧版移交失败处理只作历史 |
| `router_read_node_session` | 有 | 当前项目任务范围、读取委托和会话读取端口 | Go 执行行校验 | 仅当前 Run 的执行行和已关联会话。查询文本、最近已完成工具类型与状态。无工具参数，不声称正在执行 |

## 写入动作：谁决定、记在哪、怎么恢复

**常规动作不经过用户审批队列。** 服务把策略决定与执行认领一次写入同一账本，署名是控制器而非虚构的用户批准。因此下面这些动作的可用条件不是「有一张待批卡」，而是绑定有效、目标属于本轮、执行前提仍成立。

| 动作 | 适用授权 | 决策者 | 记录 | 回执 | 恢复路径 |
|---|---|---|---|---|---|
| `router_start_runflow`（常规图） | 长期负责人绑定或有效限时委托；图内只含 agent / notify / human_gate / condition，嵌套 loop 递归同样判定 | 负责人策略 | `pending_asks` 行 `decided_by=controller`、`decision_note=project-owner-policy-v1`、`execution_claimed_by` 同一标识、`expires_at` 为空 | `started` + `action_id` + `run_id` | 重复请求按原动作号返回同一 Run；结果未知先查原卡与节点执行代次，不换号重发 |
| `project_record_acceptance`、`project_request_repair`、`project_complete_task`、`project_archive_task` | 同上；另需任务阶段、当前 Run 与执行代次匹配 | 负责人策略 | 同上；回执与业务写入同事务提交 | `processed` + 原 `action_id` | 同一回合重复调用返回原动作号；中断后按原认领和持久回执对账，缺证保持未知 |
| `project_schedule_check`、`project_control_node`、`project_control_run`（pause / resume / answer） | 同上；`edit` 只在图常规时放行 | 负责人策略 | 同上 | 原动作号与状态 | 代次或版本变化后旧动作失效，重新核对再提交 |
| `project_review`（限定 `delivery_files` / `dependency_files`，或整份提交） | 同上；复核者按批准时冻结的配置 | 负责人策略 | 同上；复核结论另存 `review` 视图 | `review_running` / `review_reused` / `review_failed` / `review_unknown` | 核对旧回执后，负责人可在授权内按当前版本直接发起新的只读复核。已有复核运行时等待原结果。后台不自动重投 |
| `project_review`（`direct_reply=true`） | 有效绑定 | **用户** | 原审批卡，`decided_by` 为空直到用户决定；执行后只认用户决定 | `approval_requested` | 用户批准后由服务重查身份、绑定、代次和申请内容；重复回调只核对原结果 |
| 无 Run 历史对话交付（省略 `run_id`，`direct_files`） | 有效绑定；核对历史原文与已完成回复 | **用户** | 原审批卡 + `evidence_ref` | `approval_requested` | 新增要求、内容变化或出现 Run 都使旧审批失效 |
| 限时委托下的任何动作 | 未过期的限时委托 + 审批通道在线 | **用户** | 原审批卡与到期时间 | `approval_requested` 或原结果 | 到期即失效；续期由用户作出，不能沿用旧批准 |
| 图内含非常规步骤或嵌套步骤超出常规集合 | 需要审批通道 | **用户** | 无审批通道时不落任何认领记录 | `approval_requested`，或拒绝执行 | 缺通道即拒绝，不静默降级为直连执行 |
| R02 七类（删数据、停服、花钱、对外发消息、改产品方向、建或轮换密钥、改权限）及合入、发布、拆工作区、永久删除 | 用户当次批准 | **用户** | 原审批卡 | `approval_requested` | 批准只应用一次，不能延长到原期限之外 |

**记录怎么读。** `project_inspect` 的 `approvals` 视图返回 `decided_by`、`decided_at`、`executed_at`、`execution_unknown_at` 与从执行结果取出的 `action_id`、`result_run_id`，用于区分用户决定与控制器策略记录。策略标识 `project-owner-policy-v1` 写在 `decision_note`，该视图不返回此列，需要时另查账本。CLI 发起的写入另在本机 `cli-receipts.db` 登记作用域、动作摘要和请求号，只记 HTTP 结果，不存正文与令牌。**控制器署名的记录不得展示或汇报成用户批准。**

## 复现与对账

- 用 `project_tasks({"task":"task_d83d19ce2859f201"})` 或 `project_tasks({"task":"#295"})`。两个选择值不会在同一 Schema 出现。Codex Responses 显式发送 `strict:false`，保留服务端严格解码。真实客户端测试以独立数据库复刻同一编号，生产任务另用 CLI 只读回查。
- **旧版历史用法**：`project_inspect({"view":"preflight"})` 曾返回归属、代次、冻结、未决认领、主对话绑定和阻塞原因。G-WUV 候选不再提供该逐卡视图；任务事实从 `project_tasks`、`events`、`runs`、`nodes`、`receipts`、`acceptance` 等现有视图核对。候选尚未发布，旧版运行时行为以部署版本为准。
- 用 `router_list_attachments({})` 查询附件，按 `next_before` 传给 `before` 翻页。当前消息第一张图片可用 `router_view_image({"order":1})`，历史附件另带 `message_id`。工具从工作台用户原文中识别独立成行的上传引用，每条最多 32 个，兼容本根旧的绝对上传路径。消息保留引用，读取时使用当时磁盘上的文件，不保证文件未被替换。
- 上传正文用 `router_read_attachment({"order":1})`。报告用 `router_read_resource({"path":"reports/check.docx"})`，可以加 task_id 和 worktree_id。原文件上限 12 MiB。文本最多 2 MiB，按 4000 字符分页。PDF 依赖节点的 pdftotext，不做 OCR。图片限 PNG、JPEG、GIF 首帧，最多 1600 万像素，重编码为 JPEG，单图上限 3 MiB。图片像素无法自动脱敏。
- 查看测试记录可用 `router_browser_inspect({"path":"reports/trace.zip"})`。也可传 order 和可选 message_id 检查上传包。用 `router_view_image({"path":"reports/trace.zip","frame":1})` 查看截图。DOM 增量引用用 […] 标出，结果不包含网络记录和表单值，不连接浏览器或访问站点。
- 用 `project_inspect({"task":"#295","view":"events"})` 查任务历史。用 `routing` 查调度事件，`wake` 查当前项目实例主收件箱的 received、consumed、processed 时间，不读取普通聊天订阅。旧任务没有此种回执时不可据此判定未送达。查询不执行重投或自动接续。
- `pending` 是待处理审批和问题。另用 `approvals` 查原审批状态、决定和执行回执，`runs` 看版本与引擎绑定，`nodes` 看执行行和最近输出，`receipts` 查节点事件，`acceptance` 查验收证据，`worktrees` 查工作树。缺表或查询异常报不可用，空结果只代表对应视图无记录。分页是当前快照，跨页期间发生更新时按稳定 ID 去重。
- 用 `router_search_code({"query":"project_tasks","path":"server","glob":"*.go","limit":10,"context_lines":2})` 查注册与调用。文件、搜索、日志和 Git 读操作都可带 task_id 选择项目内的任务工作树，另可传已登记的 worktree_id。核验本根任务、目录实际位置、注册与分支，无法证明时拒绝。项目外工作树暂不开放。

用 `mindfs task runs <id>` 查看节点执行行。审批中、未确认启动、执行中与结果未知在工作台分别展示。队列消息号不能充当 Run 收据。

主账户启动时检查已批准且未领取的项目动作。仅在账户、有效期、绑定、代次、原审批快照和执行前提仍匹配时续接。也可由原账户用相同决定和备注重试，执行仍须原子领取。已领取、未知或结算的操作不能通过该入口重放。服务启动先将中断的 `executing` 标为未知，再以原决定、认领和持久回执对账复核发起与任务完成。无凭据的操作继续保留未知。**旧版历史字段**：`router_capabilities.pilot_task` 反映本轮绑定的任务，`targets` 中的 `eligible` 表示逐卡试点资格。候选目标项使用 `task_id` 和 `available_for_task`，不再暴露这两个试点字段；候选尚未上线，查询时先按真实 `router_capabilities` 响应处理。

工作流可在 agent 节点 `params.project_check_report` 登记相对路径。以 `project_inspect({"view":"check_report","task":"#296","run_id":"…","node_id":"…"})` 查看已批准原图对应、已完成且会话唯一的节点报告，并持久化观测记录。限 1 MiB 内的 JUnit XML，需核对已提交的 Git 版本。用相同参数改为 `check_status` 查快照是否已失效。报告内容属于外部输入，`reported_pass` 只描述 Worker 报告，不能代替独立复核。Git 项目中的原根交付和独立工作树都必须绑定通过复核的提交。

旧入口工具及运行时留言移交机制是旧版兼容行为。候选契约按当前项目身份解析任务范围，留言与 Worker 事件仍按原消息、任务和收据对账；旧版服务尚未随本地候选退役。

## 旧入口 35 项与缺口

[工具清单](../../server/internal/mindfs/testdata/router_surface.json) 覆盖旧入口 35 项工具及项目主对话专用的 `router_read_archive`。以下工具在旧 Task Router 已注册，在项目入口未直接绑定，两种适配器均不应当据此推断可调用。

`router_answer_ask`、`router_archive_task`、`router_ask_user`、`router_cancel_node`、`router_complete_task`、`router_edit_runflow`、`router_edit_workflow`、`router_finish_worktree`、`router_inspect_node`、`router_inspect_runflow`、`router_inspect_task`、`router_inspect_workflow`、`router_inspect_worktree`、`router_interrupt_node`、`router_list_workflows`、`router_manage_worktree`、`router_message_user`、`router_reconcile_node`、`router_request_approval`、`router_resume_node`、`router_save_as_workflow`、`router_schedule_check`、`router_send_to_node`、`router_set_node_session`、`router_stay_silent`、`router_stop_runflow`、`router_unarchive_task`、`router_update_node`、`router_update_task`。

## 验收证据与边界

**本基线已执行的隔离用例**（本地 main `88de86ca`，`server/internal/mindfs`，`-count=1 -p=1`，14 项顶层用例全部通过）：

| 用例 | 钉住的行为 |
|---|---|
| `TestProjectOwnerPolicyStartsOriginalRun` | 常规启动直接执行；用例装 DB 触发器，常规动作一旦进审批队列（状态非 executing、无认领令牌或有到期时间）即中止。有无人工审批通道两种配置均通过 |
| `TestProjectOwnerPolicyCloseoutLifecycle` | 无审批通道时验收登记 → 完成 → 归档一轮跑通，重复调用返回原动作号 |
| `TestProjectOwnerMultiStartSameTurn` | 同一轮启动两张卡，得到两个不同 Run |
| `TestProjectOwnerClaimConcurrentReplay` | 八个并发认领只得一个，全部控制器署名 |
| `TestProjectOwnerClaimPreservesUserCard` | 已有待批和已拒的用户卡不被转换，ID 与状态不变 |
| `TestOwnerPolicyDoesNotConvertLegacyApprovals` | 限时委托不升级为常规；未知节点类型不算常规；R02 类动作不在常规集合 |
| `TestProjectOwnerNonroutineWithoutApprovalChannel` | 嵌套非常规步骤无通道时拒绝执行，`pending_asks` 零行 |
| `TestProjectOwnerReplyReviewNeedsUser` | `direct_reply` 复核生成原审批卡，`decided_by` 为空且无认领令牌 |
| `TestProjectActionGrantCurrent` | 无期限绑定长期有效；到期时间过期即失效 |
| `TestProjectOwnerLegacyRevisionPreservesOldApprovals` | 过期旧批准不被复活；撤权和其他主体均被拒 |
| `TestProjectOwnerRejectsUndatedLegacyPilot` | 无期限的旧试点登记不获得负责人身份，注入的身份被拒 |

复核范围、复用与中断对账另有 `TestProjectReviewScopeAndReuse`、`TestProjectReviewReads`、`TestProjectCompletionItems`、`TestProjectInterruptedCompletionReconciliation` 和 `TestProjectDirectCloseoutWithoutRun`；本轮只读取用例存在性，未重跑。

**仍未验证的部分。** 真实设备断线重连、真实隔夜运行、真实浏览器与模型请求、`#296` 原卡收尾、跨节点实际搬迁和线上部署版本，都不由上表证明，按接管计划单列。计划里记录的此前联测数字属于历史联测，本轮未复现。
