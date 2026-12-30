# 项目接续、执行指令与验收基线

> Scope IDs: G-WVL（claimed 2026-12-30T17:14Z）

目标是让负责人在原任务范围内按项推进，能区分新一代执行与旧回执，避免接续后整批等待。复用现有动作、工作流、隔离验证、收件和例外归档机制。

- 接续时保留原目标、明确的用户约束和写入范围。当前负责人针对执行顺序和分项核验的指令置于历史进度之后，仅在对应尝试生效。普通用户问答沿用原口径。
- 同一 Run 接续允许安排一次复查。工作流写入仍核对修订，禁止把预约转移给另一 Run。结算和唤醒按实际执行尝试去重。
- 例外处置仅处理可核实的已取消目标。保留未知事实，不重放，不改写审批结果。查询与实际归档共用校验，归档失败整体回滚。
- 用现有隔离验证指定验收提交，分别说明原树、主线、给定提交、运行版源码和线上实测的证据。相同模型档位直接说明无需变更。
- 隔离回归覆盖 #304 原节点接续和 #315 取消逆序。发布、重启及真实任务处置另行安排。

## 独立审阅与回归

Astra 复核后把预约的修订容差限定在原 Run，登记、到期和入箱消费分别核对。旧代事件完成前保留其收件记录，换代不重发原指令。认领后入箱前中断时，核对原消息、收件与认领状态，未投递的旧通知与重新观察在同一事务处理。已收到、已消费、已处理分别判断。

| 场景 | 隔离验收依据 |
|---|---|
| #304 接续 | `TestProjectOwnerRepairThenSchedule` 在同一负责人回合先返修再预约，检查第 6 代进入第 7 代、修订 14 增至 15，只有一条检查事件。换 Run 前后的旧预约分别跳过。 |
| 本代执行顺序 | `TestProjectRepairUsesGenerationBoundCorrectionAndKeepsUserAnswer` 和旧标记用例检查本代指令、用户答复和历史进度的顺序，保留明确限制。 |
| 收件和唤醒 | `TestTaskWakeSameRunNewExecutionGeneration`、`TestProjectWakeChangedBeforeInbox`、`TestProjectWakePartialBatchBeforeInbox` 与 `TestProjectWakeRechecksObservedAttemptAtPost` 检查结算重复、旧游标、入箱失败、同批卡部分归档或冻结以及观察后重试。 |
| #315 历史控制 | `TestForceCloseReverseCancelledControl` 和 `TestForceCloseReverseCancelledPriorSeal` 核查真实取消后的恢复或校正提案、原动作、审批、认领与审计。矛盾快照、存在外部投递、换代换绑和后续事件均拒绝该例外。原结果保留未知，验收项不升级。 |
| 版本与配置 | `TestProjectProfileNoChangeReceipt` 区分同值、过期修订和改变档位。`TestProjectVerifySourceThroughApproval` 走原审批和回执，另测主线漂移、非提交、替换对象和缺少构建来源。 |

本地验收不动真实任务。部署后再查 #315 的原始 operation、取消事件、决策和两次认领，只有处置预检明确列出原动作且任务空闲，才可按实际风险判断。#304 的线上实测和分项结果须由实际执行提供，历史交付与离线快照不能替代。
