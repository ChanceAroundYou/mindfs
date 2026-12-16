# Router 自主任务管理：实施任务与验收

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XI / G-XJ / G-XK / G-XM（claimed 2026-12-10T09:30Z；G-XM 2026-12-10T11:42Z）

## Context

用户要求：**“设计好执行方案，确定agent和model，派发task+workflow，在独立worktree里执行”**。目标是保留任务、workflow、Router 与审批框架，让 Router 在既定目标与授权内闭合“核查—恢复—对账—重试/修复—结算”，只在业务选择缺失或必须取得新授权时请求用户；同时减少重复提醒和归档卡片噪声。

已有确认：只读核查持续但逐步降频；通信异常不等同任务失败，恢复后先对账；只在确认未执行且可安全重放时自动重试；不确定副作用不能盲目重放；重试预算耗尽本身不是业务问题，不应自动变成 ask；待办体验可统一，但 question、workflow `human_gate`、受保护动作审批的授权校验与审计必须分别保留。完成摘要只呈现一次；归档默认轻量但历史、活动与结构化证据完整保留。

本计划已获用户批准并由 MindFS task #182 执行。实施 worktree 为 `/home/xiaokubao/projects/mindfs/.worktree/task-182`，执行开始时核实的基线 HEAD 为 `e0560d04`（与 main 一致，工作区 clean）；主工作区和其他 worktree 的改动不得覆盖、暂存或带入。

## 已确认的实现锚点

- `server/internal/kanban/router_coordinate.go`：`coordinateTick` 是已有周期管理循环入口；结合 `router_event_lifecycle.go` 的持久事件账本、`router_task_health.go` 的健康巡检，不新建调度器。
- `workflow_recovery.go`：只在正面证据证明会话不存在且工作区未变更时安全重排；证据不足的 `unknown` 是必须保留的副作用保护。
- `router_supervision.go` / `router_supervision_actions.go` / `router_supervision_turn.go`：故障分类、幂等监管动作与预算检查集中于此；预算耗尽当前走 `stopSupervisionForUser`，进入 `waiting_user` 并产生 attention，是后端优先改造点。配额 hold 的有界重试与到期释放另有 `workflow_runtime.go` / coordinate tick 路径，需一并厘清但不能将普通只读核查误算为副作用动作。
- `service_completion.go`：completion attention 正文与 `result_summary` 双写；`TaskCardRows.tsx` 分别渲染 latest attention / result summary。`task_card_prompts.go` 已有 `activity_id` 等稳定标识，可供待办投影去重；不能按相似文案猜测合并。
- 归档是任务记录上的展示标记；只改变卡片投影，不迁移或清理旧数据。历史详情与活动时间线继续可访问。
- 不因 `step_observed` 等内部事件数量推断用户可见噪声；除非实现追踪证明确有必要，不改内部事件与播报机制。

## 固定边界

1. 本轮实现不删除数据，不改授权边界或产品方向，不停止/重启服务，不部署、不 push、不对外发送消息、不花钱、不新建/轮换密钥、不改权限。
2. 本机 `sudo systemctl restart mindfs` 永远由用户执行；本次不涉及任何节点服务操作。
3. 只读核查的频率逐步降低并保护资源，不设固定次数停止门；它不能被算作可无限执行的写操作。
4. 通信恢复后先 reconcile。证据确认完成则结算；确认未执行且当前授权/幂等规则允许才重试；副作用仍不明时继续低频核查，不能靠扩大预算/用户留言把未知伪装成安全。
5. 统一待办展示不合并后端语义；自然语言 ask 不能批准绑定具体动作的受保护操作。
6. 既有未提交改动、其他任务分支、历史任务数据均保持原样。

## 执行编排与模型

执行时先核实当前 harness 实际 agent/model 可用性与 worktree 基线，再按角色派发；若 alias 不可用，不静默降级，先汇报资源约束。角色映射：

- **Sol / 主协调：Opus（当前主会话）** — 负责范围、接口、工作包、依赖、集成、最终核验；不接管执行 agent 的代码任务。
- **Terra / 主执行：Sonnet** — 负责后端状态核查、通信恢复/对账、预算耗尽管理策略与 completion 双写根因；拥有指定 Go 文件及对应 Go 测试。
- **Luna / 辅助执行：Sonnet** — 在后端投影契约冻结后，负责任务卡待办与归档紧凑展示；只拥有指定前端组件/测试及所需的独立 DTO 投影文件，避免与 Terra 写集重叠。
- **独立审查：Opus** — 所有实现完成后新鲜上下文只读审查；若工具限制不能指定不同 Opus 实例，则明确记录审查替代方式，不冒充独立审查。
- **Haiku** 仅用于有界只读测试/文件清单盘点，不负责架构裁定、生产代码或最终解释。

所有派发包必须包含本计划的固定决策、精确文件写集、依赖、测试命令、停止条件和预期证据。第一步实际派发必须要求读取指定源文件/运行指定 focused test 作为送达探针；仅复述任务不算派发成功。最多两个并发执行者；依赖后端投影接口的 UI 工作不得提前并行开写。

## Work breakdown

### T0 — 隔离、现状图与接口冻结（Opus + Terra，先只读）

- 用户当前要求用**现有 MindFS task + workflow**跟踪执行；该管理 task 应放在本机 controller root 的任务看板，workflow 只作为实现任务编排/派发载体，不另建外部 project tracker。
- 执行获批后先复查 `git status`、当前 HEAD、worktree 清单、项目/后端/前端规则；在持久路径创建独立 worktree 并记录绝对路径与基线。创建 worktree 前核对其父目录持久挂载与目标路径不存在；不从 `/tmp`、自动清理目录创建。
- 追踪 coordinate tick、任务健康扫描、communication/session 探测、startup recovery、workflow `unknown`、direct stall、event claim/reclaim、retry/action budget、quota hold、completion settlement、ask/gate/approval 投影和 archive 卡片详情链。
- 产物：工作包接口/写集/事件与持久状态设计、每个状态转移的测试矩阵。必须指出通信错误来源及可用的只读探针；未找到证据的不得假定存在。
- 验收：每项机制对应当前源码和测试；确认无需新 scheduler；冻结后端与前端并行边界。
- 停止条件：实现需要改变已确认的授权边界或必须做不可逆/生产动作时，暂停该部分并提交具体证据与替代方案。

### T1 — 自主核查与恢复对账（Terra，T0 后）

- 在现有 coordinate/event 驱动路径补可持久、可恢复的下次只读核查/退避状态；复用现有单飞、事件去重、启动恢复与 lease/reclaim 模式。
- 断连不逐次写 attention、不把通信不可达直接判成执行失败；同一中断只投影一个轻量状态。重新连通先查询权威 task/run/node/session/工作区证据并 reconcile。
- 明确处理三分支：完成→结算；确认未执行且可安全重放→沿现有幂等动作路径重试；仍有副作用歧义→维持 unknown/核查状态，不重放、不扩大权限。
- 核查间隔逐步拉长并有并发/资源限制；不以固定次数为停止条件。持久化状态必须可由重启恢复，不依赖仅内存计数。
- 验收测试：连续断连仅一个轻状态；退避随时间递增且重启后保留；恢复先 reconcile；已完成不重复执行；安全的未执行节点按既有权限重试；可能有副作用的 unknown 永不因自动扫描重放。

### T2 — 预算耗尽与内部恢复策略（Terra；可与 T1 分支实现但集成依赖 T1）

- 将监督节点/动作预算耗尽与业务 ask 分离：先进入内部可恢复管理状态，使用现有低频只读核查、退避、分类和资源限制；预算不得被绕过或无限写重试。
- 不自动生成“必须你决定”的 ask/attention；确有目标/业务选择缺失或授权边界时，才产生单一、清楚的待办。保持 event side effect 幂等及完成状态恢复语义。
- 单独审查 `stopSupervisionForUser`、`supervisionBudgetError`、`ErrQuotaHoldsExhausted`/hold cap、direct retry cap 与动作计数是否语义不同；不能一概删除预算或把只读查询按写动作预算封顶。
- 验收测试：budget exhaustion 不自行置 `waiting_user`/不新增重复 attention；恢复后可继续对账；写动作预算仍有效；真实 ask、人工 gate 和受保护审批依旧停等用户且授权不变。

### T3 — 完成收尾去重（Terra；后端）

- `result_summary` 作为卡片完成摘要的权威展示；completion evidence 保留结构化结论、报告与独立复核细节，但卡片不再重复呈现同一长摘要。
- 先区分“持久证据是否仍需保留”与“默认卡片是否重复展示”；优先改默认投影/展示，避免破坏现存审计证据。历史记录不迁移、不重写。
- 验收：新完成任务卡只出现一份收尾摘要；completion/verification 的结构化数据与详情可查；旧任务仍可读取；幂等重放不会新增重复 attention。

### T4 — 待办投影与归档卡片紧凑展示（Luna；T0 接口冻结及 T3 DTO 明确后）

- 统一待办的排序、视觉框架和入口；按现有稳定 activity/target ID 合并同一待办的重复投影，不以文本相似性去重。
- 保留 question、`human_gate`、受保护操作 approval 的类型、动作/目标绑定、服务端校验、审计和专用执行方式。不得让普通 ask 答复变成审批授权。
- 归档卡片默认紧凑显示标题、终态、完成时间与短摘要；不默认铺开 attention/长正文。进入详情仍可访问完整对话、活动、Router evidence 与结构化复核信息；不得删改底层数据。
- 验收：同 activity/target 只出现一个待办入口；不同活动不误合并；三种决定类型各走原动作路径；归档卡紧凑、详情证据完整；活动时间线排序/隐藏语义不回归。

### T5 — 集成、独立审查与最终验收（Opus；Terra/Luna 完成后）

- 按执行前确定的文件写集检查实际 diff，禁止夹带他人更改；解决共享接口冲突只能由协调者定契约、实现者修改各自文件。
- 执行相关 Go 测试、`go test ./server/... -count=1`、相关前端单测、TypeScript 检查及 `make check-upstream`。若全量成本/环境限制需调整，先记录实际范围与证据，不能把 focused test 说成全量通过。
- 由新鲜上下文 Opus 按只读审查包检查副作用重放、预算绕过、待办授权混淆、重复注意事项、归档详情丢失、竞态/重启恢复与范围漂移；协调者复核每项 finding 并要求 owner 按 TDD 修复，再重跑对应门禁。
- 验收报告列出改动路径、agent/model、worktree 基点、测试逐项结果、未通过/未执行项与所有裁定。此计划不含 push、部署、服务重启或生产任务数据修改。

## 依赖图与写集

`T0 → T1 → T2 → T5`

`T0 → T3 → T4 → T5`（T3/T4 可在接口冻结后并行；Terra 与 Luna 不得写同一文件）

预计 Terra 写集：`server/internal/kanban/router_*` 中由 T0 锁定的协调、恢复、监督文件；相关 `service_completion*.go`、`task_card_prompts.go` 与 Go 测试。预计 Luna 写集：`web/src/components/task/*` 归档/待办卡片与对应 `web/tests/*`；若 DTO 要改，由 T0 指定唯一后端 owner 并串行完成。文档登记文件和 scope ID 由 Opus 统一按项目约定处理，禁止执行者并行编辑共享登记文件。

## 项目登记与提交

- 先检查 `docs/plans/README.md`、`docs/upstream-customizations.yaml` 与当前 Active 计划，避免重复计划/组号；scope ID 必须通过仓库分配脚本领取，不预猜。
- 每个逻辑定制组登记文件范围、保留理由、可见症状和针对性测试；计划/索引按项目规范登记。
- 仅当用户授权的执行请求涵盖本次本地提交且路径白名单明确时，按 pathspec、Conventional Commits、对应 `Scope: G-XX` 提交本次文件；不 push。任何提交前重新核对 staged diff，确保无其他会话暂存内容。

## 总体验收边界

- 只读核查：逐步降频、可重启恢复，不设固定失败次数；通信恢复先 reconcile。
- 有副作用动作：只有证据确认可安全重放且未超既有授权时才自动重试；unknown 不重放。
- 预算：写动作资源保护仍有效；预算用尽本身不自动 ask。
- 待办：重复入口按稳定 ID 合并；业务决定、human gate、受保护授权语义与审计不变。
- 完成/归档：新完成卡片不重复摘要；归档默认精简但完整历史和结构化证据仍可访问。
- 全流程不改授权边界、不碰生产服务/数据、不覆盖共享工作区改动。

## 验收结果（2026-12-11）

**状态**：T1–T4 与 G-XM 门禁修复已合入 `main`。最终完成由用户人工确认（任务 #182 的 `Complete` 是人工断言）；任务证据门保留 `task_completion=needs_you` 作为 handoff 节点自述未验证的历史，未改写为 `completed`。

**基线与提交**
- worktree 基点：`e0560d04bc621db037ae7548d789483f7bdec7d4`
- Router 实现：`cbc0bc27`（T1 退避/对账、T2 预算内部恢复）、`e8619603`（T3 完成摘要去重）、`cf0cf3f9`（T4 待办合并/归档紧凑）
- 门禁修复：`ec30e236`（G-XM）
- 合并：`1f72ca19`、`4b2a768d`、`3adaf985`、`731c6139`（分支尖端 `d01a5969`；以上均为 `main` 祖先）

**逐项验收（本轮实跑）**

| 项 | 产物 | 验证 | 结果 |
|---|---|---|---|
| T1 退避与恢复对账 | `server/internal/kanban/router_probe_state.go`、`router_probe_backoff_test.go`、`workflow_recovery_recheck.go` | `go test ./server/internal/kanban -run 'TestTaskHealthStallBackoffGrowsAndSurvivesRestart\|TestDirectStalledBackoffGrowsAndSurvivesRestart' -count=1` | PASS |
| T2 预算耗尽内部恢复 | `server/internal/kanban/router_supervision_budget_state.go`、`router_supervision_budget_test.go` | 预算定向用例（Run/Hour/豁免/真实 ask）`-count=1` | PASS |
| T3 完成摘要只呈现一次 | `server/internal/kanban/service_completion.go`、`service_completion_summary_test.go` | `-run 'TestCompleteTaskCardShowsCompletionSummaryOnce\|TestLegacyCompletionEvidenceDoesNotDuplicateCardSummary\|TestCompleteTaskReplayKeepsSingleSummaryEntry\|TestCompletionSystemRowsAreDecisionScopedNotTextMerged'` | PASS |
| T4 待办合并与归档紧凑 | `web/src/components/task/taskTodoModel.ts`、`TaskCardRows.tsx` | `cd web && npx vitest run tests/task-todo-merge.test.mjs tests/task-archived-compact.test.mjs tests/task-decision-surfaces.test.mjs` | 13 tests PASS |
| G-XM 门禁回归 | `ec30e236` | 文件行数、卡片字段守卫、upstream 锚点 | 提交已合入 |
| 合并与清理 | 4 个合并提交 | `git merge-base --is-ancestor`、`git branch --list task-182`、worktree 目录检查 | PASS |

**关联修复（worker 本地工作流 P1–P3）**
- `b8444cf1` 墓碑后重建草稿版本号推进；`aa0051b6` relay 删除只允许当前最新版本发布者；`ca695a8b` worker patch 校验/应用读写本地库。
- 定向测试 PASS：`TestCreateDraftAfterTombstoneKeepsVersionNumberAdvancing`、`TestWorkflowRelayDeleteRejectsStaleLatestVersion`、`TestWorkerWorkflowPatchValidateReadsLocalDraft`、`TestWorkerWorkflowPatchApplyWritesLocalDraft`。

**门禁**
- `go build ./...`：PASS
- `npm run typecheck`（web）：PASS
- `make check-upstream`：3623 delta / 578 组，PASS

**偏差与遗留**
- `handoff` 节点输出带 `unverified: true`，完成声明因此驻留 `needs_you`；用户通过 `Complete` 人工确认完成，未重开任务重走证据门。
- 全量 `go test ./server/... -count=1`：仅 `server/internal/kanban` 在并发测试争用下于 600s 超时，其余包通过；单包复跑 `go test ./server/internal/kanban -count=1 -timeout=25m` 通过（`ok 449.655s`）。未修改测试。