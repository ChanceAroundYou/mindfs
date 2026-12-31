# Router / Workflow 生命周期当前状态与统一修复入口

> 日期：2026-12-23
> 状态：2026-12-17 至 19 日现场定位基线；症状与分类是历史观察，不是 2026-12-31 线上现状或已完成修复清单。
> 范围：看板 Router、Workflow、消息投递、任务终态、Outbox、跨节点归属与资源成本。
> 唯一产品依据：[Project Router 设计基线](../project-router.md)；当前目标阶段与实施顺序见[12月23日生命周期计划的 P0–P5 路线](../plans/2026-12-23-task-lifecycle.md#p0–p5-目标路线与退出条件)。本文后续旧 P0/P1 名称和修复映射供追溯历史调查，不覆盖该路线。

## 1. 结论

现有故障不是若干互不相关的日志噪声，而是同一生命周期模型的多处事实源没有收敛：Router 仍被部分路径当成可重复调用的决策函数；事件、回合、节点运行、Task 终态和 Outbox 的有效性边界不一致；项目身份和设备同步尚未成为稳定基础能力。修复顺序必须先封住无效事件和终态后的副作用，再修可靠投递与项目级负责人，最后处理成本、等待、交接和工作台。

这份文档只负责把历史观察症状归并到调查方向，不建立第二套状态机、任务台账或产品设计。是否复现、是否已修正，以当前源码、测试记录和线上回执分别核实。

## 2. 现场证据分组

以下数字来自用户提供的 2026-12-17 15:30Z 至 2026-12-19 00:32Z 只读观察窗口；它们是待复跑的定位证据，不是本次提交重新测得的线上统计。

### A. 成本与无变化巡视

- pc-wsl 24 小时 339 次 Router 决策消耗 49.4M prompt tokens，平均约 146k/次，单次最高 609,579；home #35 28 次决策中 27 次是无变化心跳，约 2.80M tokens。
- `brief` 每轮重复发送累积的 `recent_activities` / evidence；停顿任务的心跳仍持续触发模型。
- 归属：P2（项目上下文和回合材料）、P4（等待与恢复）、P7c（Router 交互容量与后台容量分离）。

### B. 事件与工具记录空转

- `step_observed` 全库 37,125 行，观察窗口内新增 pc-wsl 6,433、home 5,503，均为 `status=skipped` 的非调度事件；仍波及归档任务。
- Router 工具 Step 失败 4,601 条，主要集中在已完成任务及不存在的 workflow node/run 上，重启后仍有刷写。
- 归属：P4b 失管恢复、P5b 归档来源、P8 终态和副作用验收。

### C. 回合失败、动作重复和参数边界

- 观察窗口内 Router decisions：applied 256、failed 23、rejected 6、fallback 3。
- 失败包含忙时直接拒绝、3 分钟超时、空决策、暂停或终态上调用动作、无效节点、JSON 参数解析失败和动作数超限。
- 同一决策中出现完全相同的 `message_agent`、`say` 或 `answer_waiting_node` 重复动作，应用层没有统一幂等去重。
- 归属：P2b（用户原文与事件分层）、P3a/3b（请求幂等与回合竞态）、P5c（TerminalFence）。

### D. 结算与终态不一致

- 11 次 `turn_settled` 因每小时 20 次预算耗尽被跳过；14 次结算失败，多为节点状态与动作不再匹配。
- success Task 仍带 `waiting_user` 或 `fail` 节点；观察窗口内 9 个 `waiting_user` 的 outcome 为 `blocked` 7、`silent` 2，没有真正等待用户拍板的样本。
- `agent_reply` 失败 67 条，包含 `agent required`、忙时拒绝、workflow 版本不存在、终态任务拒绝新轮以及暂停任务拒绝。
- 归属：P4b（有效责任不能因预算丢失）、P5a（按目标证据验收）、P5c（终态撤销身份、发送、写入和等待）、P1c（统一动作合法性）。

### E. Outbox 与跨节点投递

- Outbox 终态停留：`unknown` 56、`blocked` 21、`needs_user` 9、`delivery_failed` 1；24 小时 `steer_sent` 22、`consumed` 1。
- 这说明“已发送”“已送达”“已处理”仍被混为一类，失败记录没有可靠的恢复或明确人工门。
- 归属：P3a MessageReplay、P3b InterruptRace、P4b ResponsibilityGap；不允许用简单重试吞掉未知副作用。

### F. 收尾与工作树

- `finish_worktree` 受未提交文件、主树脏、API 502、冲突和 agent 配置缺失影响；`aux_session_error` 长期残留在多个 success / waiting Task。
- 归属：P5a CompletionEvidence、P5b ArchiveSources；归档不能触发未授权合并、部署、删除或继续调度。

### G. 重启、探针和兼容性噪声

- 重启后 `turn_interrupted` 重复投递到已成功任务；旧节点被拉起处理 ask_user/silent。
- 观察到执行期才发现模型不允许、`agent required`、取消节点重启后变 unknown、上下文满、429、旧 Router 工具名和非 Git 目录探测错误。
- 这些分别进入 P1d WorkerBoundary、P3b/P5c、P4c HandoffRoundTrip 和 P8 隔离验收；探针任务必须使用隔离库，不能污染线上任务库。

## 3. 统一修复顺序

1. **终态与副作用护栏（P5c + P1c 必要部分）**：成功或取消在同一事务封调度、推进委托代次、关闭旧投递；所有节点动作执行前核对 Task、Run、Node 和决定代次。先阻止终态任务继续收到中断、消息、事件和写入。
2. **事件与 Outbox 可靠性（P3a、P3b、P4b）**：明确事件是否调度、投递是否送达、消息是否处理；同一请求号幂等，同一动作号有收据；unknown 不自动重发，等待责任可恢复，预算耗尽只能延后有效责任。
3. **ProjectMap 与归属（1a、1b、1c）**：稳定 project_id、根实例和版本成为跨节点引用基础；同名、同路径、同仓不自动合并；项目引用不等于访问许可。
4. **Router 回合模型（P2、4d）**：用户原文、背景、事件、现场和引用分层；技术重开不重复业务开场；项目主上下文唯一，Task 只是聚焦范围；动作和自然语言回复独立且幂等。
5. **成本与等待（P4、P7c）**：无变化不唤醒模型；后台观察改为持久等待和退避；限制 brief 增量窗口并复用稳定证据，不靠心跳维持责任。
6. **收尾和自用验收（P5、P8）**：以真实目标和成果证据验收；收尾错误独立可恢复；完成、合并、部署、归档和工作树回收不互相偷触发。

## 4. 文档与实施映射

| 文档 | 现在负责的事实 |
|---|---|
| `docs/project-router.md` | 用户已裁决的产品原则、Router 定位、通信、等待、接续、终态与同步边界 |
| `docs/architecture.md` | 必须长期成立的架构护栏；本次新增 Router 生命周期、终态副作用、旁路状态和 token 预算原则 |
| `docs/multi-node-control-plane.md` | 控制面/数据面、项目身份、跨节点引用和设备同步职责边界 |
| `docs/plans/2026-12-23-task-lifecycle.md` | 唯一当前实施顺序、单元验收、实际 Task #230 记录 |
| `docs/analysis/2026-12-19-kanban-router-lifecycle-audit.md` | 历史观察窗口原始审计，不再单独决定优先级 |
| `docs/plans/2026-12-19-router-led-lifecycle.md` | 已被 12 月 23 日计划替代，仅保留验收用例迁接引用 |
| `docs/plans/PLAN_HISTORY.md` / `DEPLOY_HISTORY.md` | 完成与部署历史，不承载当前实现指令 |

## 5. 验收口径

- 任何“已修复”必须用原始症状的回归用例和独立现场复跑证明；日志减少不等于故障消失。
- 隔离测试、模拟 Harness 和历史数据回放与真实 Harness / 线上行为分列；前者通过不能声明后者可用。
- 任务成功不等于项目目标达成；Task、Node、Run、Session、Outbox 和工作树必须分别对账。
- 监听器达到周期上限不是任务失败；只有任务状态、Run 变化、节点回执、提交和验证共同证明交付时才可收尾。
