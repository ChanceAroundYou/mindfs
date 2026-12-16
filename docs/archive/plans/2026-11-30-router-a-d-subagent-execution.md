# Router A–D 剩余工作代理拆分计划

> Scope IDs: G-UC

## 目标与边界

只完成既有收敛稿与 `2026-11-29-dynamic-workflow-run-trajectory.md` 中尚未验收的内容。已提交实现不重做；以现存测试、代码和独立审查证据复核。严格遵守根目录 `AGENTS.md`、`docs/agent/rules/`、TDD、Scope 定制登记（历史 G-TB 组于合 main 时撞号改号 G-UJ（提交信息保留原文）；本计划 Task 11 起使用 G-UC）和串行测试要求；不 push、部署、合并或重启服务。

## 强制角色约束

- **Sol（主会话）只作为中控**：冻结接口与范围、拆包派发、跟踪交付、评估证据、整合决策、运行最终验收并汇报。Sol 绝不直接实现、修改产品代码或测试、做实现任务的修复；不得因代理暂不可用而自行接手实现。
- **Terra（独立子代理）**：唯一实现代理，负责 Task 8–11 的代码与测试，遵循每项 RED→GREEN；一次只派一个耦合任务，提交前只使用明确文件路径。不得派生代理、改范围或执行部署/推送/合并/服务重启。
- **Luna（独立子代理）**：在 Terra 实现期间只做不重叠的只读规格/基线审计；每个任务完成后作为只读 task reviewer 检查其 diff、测试和规定失败场景，不得编辑或修复。末尾 fresh reviewer 独立审查整个范围。
- 派发前按 `delegating-agent-tasks` 探测当前 agent 工具、模型、并发和实际交付能力；每个派发显式指定可用模型，先用读取指定文件/运行指定只读命令验证交付。当前不可用则暂停等待或向用户报告资源阻塞，不由 Sol 顶替。

## 依赖图与分工

| 顺序 | 工作包 | 执行者 | 依赖 / 并行边界 | 交付与验收 |
|---|---|---|---|---|
| 0 | 当前工作树、已完成项、失败证据与 Scope 登记基线核验 | Sol 中控；Luna 只读核验 | 先决；不写产品文件 | 明确保留已完成项，只列未验收缺口与文件边界；不重做 Task 0–7 |
| 1 | Task 8：Tool/File/HumanGate/Reply 权威 Step、失败补偿、重放 exactly-once | Terra 实现；Luna 只读审查 | 依赖既有 Task 1/2/5；先稳定 effect 身份和事务边界；必须串行 | 对同一 checkpoint/runtime event 崩溃重放，Agent 和 Workflow 各仅启动一次；确定性重建、retry/continue 归属与失败测试；相关 Go 定向测试通过 |
| 2 | Task 9：节点 profile 冻结与 Connector 能力兼容回退 | Terra 实现；Luna 只读审查 | Task 8 接口通过审查后开始 | 首选/回退/无兼容项、重试冻结、实际组合轨迹均有 RED→GREEN 测试；不新增能力 UI |
| 3 | Task 10：Team 运行时 Leader/Teammate 权限 | Terra 实现；Luna 只读审查 | Task 8、9 完成；共享运行时接口禁止并行写 | Router 唯一协调；Teammate 不改计划、不创建同伴、不递归委派；汇总、失败传播及权限拒绝可测试、可诊断 |
| 4 | Task 11：成功 Run 参数化保存与 A–D 总验收 | Terra 实现；Luna 独立验收审查 | Task 6 保存路径、Task 7 cron 固定版本底座只复用；依赖 Task 8–10 | 成功 Run 才可保存；参数、来源、artifact、权限保留；失败/取消/未完成拒绝；旧 Agent/Prompt 任务不迁移不执行且明确标旧格式 |
| 5 | 最终串行门禁与 whole-branch review | Luna fresh reviewer；Sol 中控验收 | 前序全部完成；测试严格串行 | Go/前端定向与串行全量门禁通过；review 核对事件、Run、Workflow、任务卡、Scope、计划历史及工作区；重要发现由 Terra 按 TDD 修复后复跑门禁 |

## 每个实现包的交付协议

1. Sol 派发自包含 brief：目标、冻结接口、允许写入路径、禁止动作、依赖、RED→GREEN 命令、验收阈值及报告格式；Terra 回报 BASE、实际改动文件、失败测试证据、通过输出、提交和未决项。
2. Luna reviewer 只读核对规格符合性、边界、错误路径、回归覆盖及真实命令输出；Sol 依据实际 diff/输出接受或退回 Terra 修复。禁止两名代理并行改同一接口/文件。
3. Go 测试使用 `GOMAXPROCS=1 go test -p 1`，不并发运行 kanban 测试进程。所有 fork 定制必须补 `docs/upstream-customizations.yaml`、针对性测试登记及提交说明里的 Scope：本计划 Task 11 起使用 G-UC；Task 8–10 的历史 `Scope: G-TB` 提交保留不改（该组已登记为 G-UJ）。
4. 最终 reviewer 未 clean、门禁未全绿、计划历史/Scope/工作区不一致时，不判 Goal 完成；不得以已完成的 Task 0–7 代替剩余验收。

## 停止条件

实现代理或 reviewer 无法派发/交付、发现需求会改变已收敛产品决策、需要越权操作，或测试暴露无法安全隔离的共享工作区冲突时，Sol 停止受影响工作包并报告证据；Sol 不接手实现。