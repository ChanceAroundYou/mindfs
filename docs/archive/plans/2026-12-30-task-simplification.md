# 任务执行和项目调度简化

> Scope IDs: G-WVI（claimed 2026-12-30T13:47Z）
> 状态：本地实现与隔离验证

## 取舍

依据[全系统状态设计原则](../../project-router.md#全系统状态设计原则)，任务保留待处理、执行中、成功、取消四种状态。工作流负责依赖和节点执行，项目负责人判断如何推进，验收负责判定交付。人工续聊结束只说明这一轮会话结束。提交可作为证据，不能单独把节点改成成功。

以冰晶智能 #298 的汇报为复现线索。按本地代码构造 implement 阻塞、人工续聊、提前独审、下游 probe 未启动的样本。现场版本与完整动作历史未核实。下表文件除注明外位于 server/internal/mindfs。

## 已合并的重复判断与修正

| 问题 | 处理 | 核对入口 |
|---|---|---|
| 人工回合结束对账两次，两次都把有未结束节点当成有人工作 | 回合结算只清一次标记、对账一次。巡检复用同一释放逻辑。核对当前 Run、执行会话、节点、可执行分支及外部占用后再释放名额 | service_turn_settled.go、service_task_runtime_status.go、router_task_health.go |
| 任务摘要把有阻塞结果的节点当作排队，旧验收可能误导下一步 | 列表和单卡区分阻塞与排队。有在途动作、独审或待答时优先处理，空闲阻塞时先核对节点 | project_task_progress.go、project_task_summary.go |
| 交付未结束时提前复核失败，首次接续也被拦下 | 用现有 project_request_repair 接续已结束且无待答的阻塞尝试。失败复核下仅放行没有负责人裁决或已记 supplement 的首次无来源接续。保留原复核和防重 | project_repair_fact.go、project_review_refresh.go |
| 编辑预检允许、写入才拒绝，换档被当成改结构 | 预检与写入共用冻结检查。允许为阻塞节点设置下一次 agent、model、effort，禁止改动已冻结结构 | project_run_control.go、task_store_workflow_runflow.go、runflow_edit.go |
| 同次改图反复读节点，开放节点与可取消节点查询完全相同 | 预览和写入各自在自己的快照内复用节点行，合并相同查询，删除无调用的旧修改规则 | task_store_workflow_patch.go、task_store_workflow_runtime.go、workflow_runflow_edit_attempt.go |
| 每张卡恢复订阅都读全项目观察者 | 已有有效订阅直接返回。安装订阅时在同一事务只查本卡继承游标和未完成投递 | project_task_wake.go、task_wake.go |
| 项目能力表混入退役工具，诱导模型把不可用工具解释为缺权限 | 从项目绑定和适配器实际可用性生成。移除旧注册表占位，保留项目工具的真实不可用原因 | project_observation.go、内嵌 mindfs-project-router 指引 |

## 仍有耦合，按影响排序

| 优先级 | 证据和影响 | 建议简化及验收边界 |
|---|---|---|
| 高 | project_closeout_resume.go 将进入执行后的各类错误统一记为结果未知。旧失败可能一直挡住下一步 | 只在能证明没有副作用时给出确定失败。写入后连接中断仍需原回执对账。不能只凭错误文案清历史记录 |
| 高 | project_repair_fact.go 把历史纠偏、恢复和返修合计为全卡次数。一次无关纠偏可能影响另一个节点。project_closeout_defaults.go 自动推断返修来源 | 用原节点、原尝试和可验证的新事实判断是否重派。重复发同一指令、重命名节点或换 Run 不能重置防重。不要把混合复核自动转成补证 |
| 高 | project_control_node.go 的 resume、project_repair.go 的继续工作、project_run_control.go 的恢复暂停容易混用。多个阻塞节点仍会触发单开放节点限制 | 单卡摘要按节点直接给出可执行的动作和阻塞原因。沿用现有动作。并行分支应单独验证互不重跑、待答不丢、共享写入不冲突 |
| 中 | service_task_runtime_status.go 的活跃查询覆盖历史 Run，project_task_progress.go 只看当前 Run。service_recover_out_of_band.go 另有重启后 30 分钟兜底 | 当前执行和旧执行占用分别展示。旧写入未停止前保留资源保护。重启丢标记与正常回合结束分别回归 |
| 中 | project_observation.go 指定单卡仍逐卡求目标策略。project_task_summary.go 精查会读取验收和复核信息 | 默认只算目标卡，单独保留需要全量目标的调用。先迁移依赖完整 targets 的测试和调用者，再测多卡查询数与时延 |
| 中 | project_dialog_action.go 把项目默认管理、遗留委托和撤销检查放在同一套 Pilot 判断里 | 日常路径只呈现能否执行及具体原因。旧授权记录集中用于兼容读取，保留撤销和跨项目核验。名称残留不能证明每次都需要授权 |
| 低 | router_tools_specs.go 仍维护旧注册表。12 月 19 日计划已被替代，仍保留历史迁接用例 | 按实际引用迁移共享构造器和历史用例后退役。新功能以项目实际绑定为准，避免沿用旧表扩展 |

## 验收依据

- TestManualTurnOnParkedNode 验证人工结算、历史巡检和反例。有活动会话、并行执行、排队认领、外部作业、可执行兄弟分支或无法探测会话时保留占用。
- TestParkedGraphEditPreflightMatchesCommit 对比模型配置与结构编辑。TestManualTurnOnParkedWorkflowContinuesOnce 经过项目工具参数解析、预检和真实工作流驱动，使用脚本 Worker 核对执行次序、次数和配置。TestParkedReviewOwnerDecision 单测负责人裁决保护。
- TestProjectTaskNextStepPriority、TestProjectMultiRegistration、TestProjectCapabilitiesMixedOwnerAndDelegation 核对摘要优先级、普通和项目观察者共存、真实绑定和不同策略。
- ordinary_recovery.go 的普通首发、project_exec_gate.go 的并发限制、显式停止、风险审批和独立复核结论保持原语义。未引入额外助手、调度表或新的控制入口。
