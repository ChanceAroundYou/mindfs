# 项目任务控制简化与切换执行配置

> Scope IDs: G-WVJ（claimed 2026-12-30T14:26Z）

## 取舍与验证

按 1f02751ce 的剩余七项展开。Astra 独审指出，旧改图会唤醒工作流、冻结的模型可能覆盖下一次选择、旧控制没有事务回执。只复用验证和现有事务，不依赖回合文本，不补造历史成功。

- A 现有 project_control_run 编辑支持指定 Agent 节点和配置差量。运行中只改下次，等待、失败、阻塞、未来节点不因换档而重排。验证真实下次执行、版本冲突和冻结边界。
- B 项目能力精确查询只读目标，退役与未知工具不出现在回执中。保留有效项目工具的真实不可用原因和旧授权校验。
- C 两个已结束阻塞的独立分支按需分别继续。已有返修不占另一分支的首次接续。活动、待答、重放、来源不明及跨 Run 歧义仍受保护。
- D 预检拒绝、确定回滚和已提交动作分开核对。编辑和返修使用同事务回执。没有原子证据的历史控制保留未知，不用当前状态猜测。普通自动决策与人工批准沿用原权限。
- E 单卡显示当前节点真正可用的接续方式，历史运行占用另列。列表不对每卡模拟执行，恢复与验收不互相替代。检查实际工具注册和内嵌说明。

## 收敛后的边界

| 取消的约束 | 保留的判断 | 回归依据 |
|---|---|---|
| 换档必须重写整图、唤醒等待节点 | 单节点差量和纯配置整图共用写入。换档不改当前回合，替换适配器用新会话。启动事务拒绝旧图 | TestProjectProfileWaitingForAnswer、TestProjectProfileProtectsPendingStartAndStaleGraph、TestProjectRunProfileBlockedRepairUsesNewSession |
| 退役工具给出原因、单卡返回所有目标 | 单卡只算指定目标。没有目标时不再用第一张卡的身份报告全部卡的可用性 | TestProjectMultiDialogTargets、TestProjectCapabilitiesMixedOwnerAndDelegation |
| 任一开放节点都阻挡其他分支 | 无待答的独立阻塞分支按节点选择。正在执行、已排队、相互依赖及旧 Run 仍有 Worker 时继续等待 | TestProjectRepairIndependentConcurrentOnlyOne、TestProjectHistoricalOccupancy |
| 全卡共用首次接续 | 同一 Run 中原先已存在的独立分支各自核对历史。改名、事后添加节点、没有匹配依据的旧回执不构成豁免 | TestProjectRepairIndependentPriorFacts、TestProjectRepairIndependentSerialContinuation |
| 只要执行异常就长期等待 | 新版编辑和返修按同事务回执结清，人工审批与自动决策即时核对。已生效不重派，确认未落库可直接报告失败 | TestProjectEditReceiptAndPolicy、TestProjectRepairRollbackAndCommit、TestProjectRepairHTTPResolvesInterruptedWrite |
| 依靠模型猜测接续入口 | 目标摘要只为通过当前预检的阻塞节点给出具体操作。列表不逐卡预检。静默、旧执行和未知动作不能据此宣告完成 | TestProjectNodeActionAfterBlocked、TestProjectHistoricalOccupancy |
| 用户需要理解试点或历史委托名称 | 能力表使用实际策略说明。旧协议字段及历史工具注册表供兼容、测试、原动作核验使用，不作为项目能力来源 | TestProjectCapabilitiesVisibleUnboundTask、TestLegacyControlIsNeverAssumedRolledBack |

## 独立复核后的修订

Astra 二次核对提出的场景已覆盖到预检或事务。换模型和结构调整分开，混写不得清空问题。已成功节点不可改，同值配置不推进版本。要求与适配器能力冲突时提前报错。人工批准后失去执行结果时立即核验原动作。归属不明的历史动作和外部中断仍保留未知，不能凭当前任务空闲或错误文字清理。没有新建调度服务、状态表或额外助手。
