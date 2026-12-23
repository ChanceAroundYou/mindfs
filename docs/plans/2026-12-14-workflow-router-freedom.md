> **当前状态：** 本计划的 Router/Workflow 改造已纳入 `docs/plans/2026-12-23-task-lifecycle.md` 的 P1–P6；本文仅作历史实现线索，未迁接前不得按本文单独派发或收尾。

# Workflow / Router 自由度改造计划

## 目标

让 Router、Task、Workflow 的行为与已收敛决策一致：节点间用宽松结构化上下文传递；workspace 锁在运行时按实际 workspace 占有；Router 在用户回合和自动事件回合都能直接修改当前 Run；不把调度安全重新变成人工审批或复杂能力分类。

## 已冻结决策

1. 移除 `{previous_output}` 运行时兼容分支；`context_in` 可选、结构化读取，解析失败降级，不因上下文选择失败重跑节点。无 `context_in` 时传直接上游摘要。
2. 节点执行不再依赖预先声明 `writes_workspace` 才能决定并行；相同 workspace 运行时串行，不同独立 worktree 可并行。保留底层锁保证共享工作区不并发写坏。
3. `patch_run` 用户回合与自动事件回合均可直接使用；保留 CAS、已触发节点冻结、图结构校验、幂等、审计、patch 后唤醒。
4. 不引入 context 强 schema、节点能力等级、危险 patch 分级或人工 proposal。
5. 先前已确认的配套项：节点默认独立会话；节点级并行默认开启（仍由运行时 workspace 锁决定共享目录串行）；监管 L1/L3/L4 用户确认门槛移除、保留预算；发布审批残留和过期描述清理。

## 工作包

### Terra（Sonnet，主实现）

范围：节点上下文与 runtime workspace locking。负责：

- `context_in` 解析与 prompt 注入；NodeOutputs 结构化值读取；无 context_in 的直接上游摘要默认行为；删除 `{previous_output}` 运行时支持并提供一次性迁移/校验路径。
- 将 workspace 并发判断从静态 `writes_workspace` 资格改为节点启动时按 workspace 获取/释放运行时锁；不同独立 worktree 可并行，同一 workspace 串行。
- 节点会话默认改为独立；显式 session reuse 仍可用。
- 先写失败测试，逐项 RED→GREEN；不得修改 Router patch、监管或发布文件。

验收：定向 Go 测试覆盖结构化选择、字段缺失降级、无 context_in 默认摘要、旧占位符不再作为执行语法、同 workspace 串行/不同 workspace 并行、独立会话默认；并报告完整命令与结果。

### Luna（Haiku，辅助实现/独立检查）

范围：Router 运行期自由度与监管一致性。负责：

- 移除 `router_run_patch.go` 对 runtime-event 的硬拒绝，使其与 runtime whitelist 一致；保持 CAS/frozen/graph validation/idempotency。
- 移除 supervision L1/L3/L4 的 `UserRequested`/replying 人工确认门槛，保留预算与必要的底层一致性保护；补审计记录测试。
- 将节点级并行默认开关改为开启；清理发布审批 proposal 的活跃路由/前端卡/过期描述，但保留历史数据读取兼容，除非删除会破坏现存数据。
- 不修改 Terra 负责的上下文、workspace、session 文件。
- 先写失败测试，逐项 RED→GREEN；若发现与现有接口冲突，停止重叠部分并报告，不自行改范围。

验收：定向测试覆盖 runtime patch、supervision uncertain/replying 自动处理、parallel default、publish approval stale surface；报告实际 diff、测试命令和结果。

## 依赖与集成

- Terra 与 Luna 只写各自边界，使用独立 worktree；Sol 集成时解决接口冲突。
- `context_in` 的字段名与 NodeOutputs 形状由 Terra 先冻结；Luna 不依赖该接口。
- patch 成功唤醒 driver 与审计的最终跨包检查由 Sol 负责；若现有实现缺失，另开小补丁，先写测试。

## 验收门

1. 两个工作包的定向测试全部通过。
2. `go test ./server/internal/kanban/...` 通过；再跑受影响 API/CLI 包测试。
3. 检查 diff：无 debug 日志、无未授权删除、无审批/proposal 新增。
4. 用真实测试路径验证：自动事件能 patch 当前 Run；上下文缺失不会重跑；相同 workspace 不并发，不同 workspace 可并行；旧监管测试全部按新决策更新。
5. 记录未完成项，不以“代理报告完成”代替命令证据。
