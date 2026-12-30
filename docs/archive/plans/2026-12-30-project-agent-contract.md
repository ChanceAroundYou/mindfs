# 项目负责人、普通主控与 Worker 的调用约定

> Scope IDs: G-WVH（claimed 2026-12-30T12:32Z）
> 状态：完成本地实现与隔离验证

## 目标和决策

普通建卡按结构化选项首发，默认单个 Worker。显式项目建卡才由负责人规划。项目负责人在前台和后台使用同一份随二进制编译的操作说明。公共 MCP 与负责人内部工具分别校验。

Astra 复核指出，复用会话可能残留上一轮任务信息，留言来源必须由服务端决定，恢复扫描不能把汇报当成用户指令。按随后确认的范围，汇报只需目标任务 ID 和正文。负责人从项目主对话查找。缺少 Run、发送者未绑定任务、当前目标未登记调度或旧委托到期均不阻止同项目汇报。工作流信息只用于需要实际控制执行的操作。

## 实现与验收

- [x] A 项目联络。复用主对话发现逻辑，验证未绑定任务、节点结束与多个候选。负责人暂时未知时仍可留言，不能猜测会话或承诺送达。
- [x] B 汇报与恢复。受管进程通道、兼容通道和本机网关共用项目范围检查。服务记录 Worker 来源并忽略执行参数。项目收件、去重和处理中断后的恢复与用户指令分开，旧操作保留原回执。跨项目、显式撤销、停止及与汇报无关的操作仍单独核验。
- [x] C 结构化派发。CLI 和 MCP 共用建卡请求构造，覆盖工作流版本、模型、思考档位、工作树、延迟、错误类型和返回字段。
- [x] D 角色说明。公共索引、普通主控、Worker 和项目负责人共四份内嵌 Skill。项目负责人正文只注入一次，与角色提示共同参与会话恢复版本校验。外部旧共享手册不作为运行依赖。
- [x] E 真实绑定。按 Codex 和 Claude 对话请求核对负责人可选工具齐全时的 35 项清单及分类，另以本地二进制检查 CLI 和 18 个公共 MCP 工具。

## 回归依据

- `TestProjectCLIHandOff` 验证只读状态查询无初始化副作用，首次项目写入自动建立主对话。在节点显示名与固定编号不同的环境中，向任务发进度并核实真实项目收件记录。
- `TestManagedChannelReportWithoutRun`、`TestWorkerProjectProgressWithoutRun`、`TestWorkerReportProjectRecheck`、`TestWorkerReportPreservesProjectStop` 覆盖通道、重试、跨卡和停止。
- `TestWorkerReportNeedsOnlyProjectInbox`、`TestWorkerReportRecoveryWhileLaneBusy` 覆盖无调度绑定、繁忙时送达、消费确认和恢复时不生成用户指令。
- `TestTaskCreateCLIAndMCPEmitSameRequestBody`、`TestProjectRouterSkillIdentity`、`TestProjectDialogActualBindingsAdmission` 及两份工具快照检查保证说明与调用一致。
- 验证使用隔离库、本地 CLI 和适配器测试，不产生线上任务、外部模型请求或发布。
