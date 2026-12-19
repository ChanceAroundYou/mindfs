# 看板节点状态、执行档与 Router 会话执行契约收敛

> Scope IDs: G-WTN（claimed 2026-12-18T02:46Z）
> 状态：实现与本地验证完成；会话补齐提交仍在独立分支，真实实例迁移和部署不在此计划授权内。

用户裁决（2026-12-18）：`harness` 是纯负担，**直接去掉**而不是派生；`mindfs` 不应是
agent，改成 `agent=auto` 枚举；可选参数换枚举，并在编辑/dryrun 期明显校验、报错让
Router 自己能发现；一口气改完，并加上运行期直接修改节点/工作流状态的能力与工具，
以及 CLI / MCP / skill 的对齐。分 Task 1~9 逐项完成。

## 背景与证据

### 证据 1：NodeStates 是会漂移的独立真相源（用户直接踩到）

任务 #59（`task_44bad6c4d20bd478`）实测：

- `run-26260fac51aee14b` 的 `node_states_json = {"start":"pending"}`
- `workflow_node_runs` 的 `start::0:2` 是 `running`，02:08:14Z 起，last_output 02:41:00Z

节点真的在跑，投影停在 `pending`。原因是 `node_states_json` 只在 Run 级转换时写
（cancel、human gate、runflow patch），每次 attempt 开始/结束都不更新它。

两个消费方都读这个投影，所以两处都错：

- `web/src/components/task/runGraphModel.ts:243` — `nodeStates[nodeID]` 优先于 NodeRun 行
- `server/internal/kanban/router_brief_views.go:163,244` — brief 卡片状态取自 `run.NodeStates`
  再据此给动作白名单（`:281` 起）

第二点更要紧：**Router 看到的也是 `pending`，它给的「可用动作」是按 pending 算的**。
这就是 #59 对话里「节点状态无法由我强改」的成因——不是权限拒绝，是它以为节点没在跑。

这与上一轮 `cancelled` 毒化投影是同一根因的两面。上次从写入侧打补丁
（`RestoreNoRunCancelledNodeStates`）治的是「没有 run 行的节点」，覆盖不到「有 run 行的节点」。

### 证据 2：harness 是退化概念

- `server/app/dispatch_jobs.go:57-61` 注册 `claude`/`codex`/`mindfs` 三个键，注释自己写明
  「Every harness runs on the in-process Turn engine」——**三个键、一个实现**。
- 工作流执行从不把 harness 传给 agent pool：`server/internal/api/appcontext_workflow.go`
  只传 `profile.Agent`（:149/:188/:245），全文件零处 `Harness`。
- pc-wsl 生产数据（397 条非空 agent 行）：`agent=claude, harness=''` 342 条、
  `claude/claude` 35 条、`codex/''` 29 条、`claude-code/claude-code` 16 条。
  **86% 的行 harness 是空的。**
- `claude-code` 是野值：`manifestFor("claude-code")` 返回 false，设了具体 model 就会被
  `unknown harness` 拒掉。那 16 行全部 fail。

### 证据 3：mindfs 不是 agent，是策略

`internal/dispatch/manifest.go:155-164`：一个 manifest 映射到两个 agent
（fable/opus/sonnet/haiku → claude，gpt-* → codex）。`turn_runner.go:36-42` 用它做
Preflight：给 model 反查该起哪个 agent。

live 配置零引用；只出现在 `docs/archive/analysis/dispatch-receipts-2026-12-09/`。
按用户裁决保留能力但换形态：显式枚举值 `agent=auto`。

### 证据 4：节点可选参数零枚举校验

`agent` / `model` / `mode` / `effort` / `fast_service` 全部无校验。全仓唯一一处
`"enum"` 在 `server/internal/kanban/router_tool_finish_worktree.go:22`。
`ValidateWorkflowDefinition`（`workflow_validate.go:226`）只查 prompt 与占位符。

坏值一律拖到执行期才炸——与我们刚修的 `9b1df7d9` 是同一类。

### 证据 5：排队留言撤不回

Router 在 #59 自报「我没有撤回队列留言的工具」，`pending_deliveries=1`，用户要求撤回时
无法执行。投递是 FIFO（`AcquireWorkflowSharedTreeWriter` 那条串行链），入队后没有取消路径。

## 目标模型

三个概念各归其位，不再互相顶替：

| 概念 | 是什么 | 谁消费 |
|---|---|---|
| `agent` | 要启动哪个已配置进程。枚举取自 `agents.json`，外加 `auto` | 会话层 + agent pool。**唯一真正起进程的那个** |
| `model` | 模型选择器。枚举取自该 agent 的 manifest 白名单，外加 `default` | `ValidateModel` / Preflight |
| ~~`harness`~~ | 删除。manifest 改按 agent 取键 | — |

`auto` 不是进程名：它是「由 model 决定 agent」的模式，起进程前必须解引用成具体 agent。
解引用失败要显式报错，不静默回落。

状态真相源单一化：

- **有 NodeRun 行的节点** → 状态一律读最新 NodeRun 行。
- **没有 NodeRun 行的节点**（notify 等）→ 才读 `node_states_json`。

`node_states_json` 降级为「无 run 行节点的兜底 + Run 级收尾记录」，不再是读侧首选。

## 执行任务

每项独立提交，`Scope: G-XX`。验收命令在每项末尾，跑完才进下一项。

### Task 1：NodeStates 让位给 NodeRun（读侧派生）

读侧不再把 `node_states_json` 当首选。Go 侧 brief 卡片与投影、Web 侧 `nodeRunStatus`
都改成「有 run 行读行，无 run 行读投影」。

- `server/internal/kanban/router_brief_views.go`（:146/:163/:244）
- `server/internal/kanban/router_brief_open_nodes.go:56`
- `web/src/components/task/runGraphModel.ts:238-246`
- 保留 `RestoreNoRunCancelledNodeStates` 的写入侧作用，但它的理由收窄到「无 run 行节点」

验收：`go test ./server/internal/kanban`；`npx tsc --noEmit`；`npx vitest run`。
回归判据：构造「NodeStates=pending 而 NodeRun=running」的现场，断言卡片与 UI 都报 running。

### Task 2：运行期改状态的能力与工具

Router 现在被 `requireNodeAction`（`router_node_admin.go:34-46`）挡在 running/queued 之外，
而它看到的还是陈旧状态。Task 1 修好观感后，这里给真实能力：

- 新增运行期状态纠正工具（把漂移的 NodeStates 校正回 NodeRun 事实，而不是伪造执行状态）
- 明确区分「纠正投影」与「改变执行」：前者允许，后者仍走 cancel/retry/restore
- brief 卡片动作白名单跟着 Task 1 的新口径重算

### Task 3：排队留言可撤回

给入队投递加取消路径 + 对应 Router 工具。撤回只影响未投递的队列项，不改已投递的正文；
撤回要留可见记录（谁撤的、撤了哪条），不静默消失。

### Task 4：可选参数枚举化

`agent`（`agents.json` 名单 + `auto`）、`model`（该 agent 的 manifest + `default`）、
`mode` / `effort` / `fast_service` 各自成枚举。枚举来源单一：从配置与 manifest 生成，
不手写第二份名单。

### Task 5：编辑/dryrun 期校验 + Router 可自诊断

把枚举校验接到 `router_edit_workflow` / `router_edit_runflow` 的 dryrun 通道上，
错误要结构化、可读、带可选值，让 Router 一轮内自己改正而不是拖到执行期。
`ValidateWorkflowDefinition` 补上 agent/model 的存在性与合法性检查。

### Task 6：`agent=auto` 取代 mindfs manifest

删 `mindfsManifest` 与 `dispatchRegistry` 的 mindfs 键；`manifestFor` 改按 agent 取键
（claude→claude、codex→codex，其余无 manifest 即不校验，与现状一致）。
`ModelsMatch(harness, agent, …)` 收成 `ModelsMatch(agent, …)`，
`claudeBacked := agent == "claude"`（`manifest.go:180` 已经带着 agent，改动很小）。

### Task 7：去 harness — 代码面

删 `WorkflowNodeAgentProfile.Harness`、`params.harness`、`workflow_node_runs.harness` 的
读写、Router 事件列与 inspect 输出里的 harness。`dispatchRegistry` 三键合一。
`claude-code` 这类野值随枚举校验自然消失。

### Task 8：去 harness — 删列与迁移

按用户裁决**一并删列 + 迁移**。写迁移脚本改现有库；迁移前备份，迁移后核对行数与
残留 harness 值。历史 run 行的 harness 信息按裁决永久丢弃。

### Task 9：CLI / MCP / skill 对齐 + 门禁

- `cli/cmd/testdata/surface_inventory.json` 与 `server/internal/kanban/testdata/router_surface.json`
  同步增删
- 内嵌 skill 正文里的 harness 措辞与旧工具名一并改
- `make check-upstream`、`go test ./server/... ./cli/...`、`tsc --noEmit`、`vitest run` 全绿

## 顺序与风险

按「低风险无迁移在前」排：Task 1 → 2 → 3 → 4 → 5 → 6 → 7 → 8 → 9。

- Task 1 不动 schema，收益最大（用户直接感知的错误显示 + Router 误判动作），先做。
- Task 8 是唯一有破坏性的一步（删列）。它前面所有项必须已验收，否则迁移与代码改动
  混在一次回滚里说不清。
- Task 6 与 7 有耦合：6 先把 manifest 改按 agent 取键，7 才能安全删 harness。顺序不可换。

## 边界

- 不改阈值、不碰 solver/oracle/正式盲测/病例等禁区（那些属于 ice-qc 项目，与本计划无关）。
- 删列是不可逆动作，执行前必须单独取得用户确认。
- 部署与 push 另行授权；本计划只到「提交 + 门禁全绿」。
- 工作区是多会话共享的：只认 `git commit -- <pathspec>`。

## 已裁决（2026-12-18，用户「按建议」）

1. **Task 2 只允许纠正投影，不允许伪造执行事实**：运行期状态工具不得把节点从
   running 改成别的执行状态。要重排只能走 cancel / retry / restore。
2. **Task 8 迁移前自动备份 DB**，备份写持久盘，不放 `/tmp`、`/var/tmp`。
3. **`agent=auto` 解引用失败显式报错**（fail closed），不静默回落默认 agent ——
   与 `9b1df7d9` 的教训一致。

## 执行记录（2026-12-18）

| Task | 提交 | 说明 |
|---|---|---|
| 1 NodeRun 状态优先 | `c794615d` + `d2ad01e0` | brief / 等待闸门按最新 NodeRun 行派生状态，投影只做兜底并防止旧投影否决新行 |
| 2 运行期投影纠正 | `adeeceba` + `e8bca381` | 钉住按 NodeRun 行的动作白名单；只纠正投影，不伪造执行结果 |
| 3 排队留言撤回 | `b2c24c81` | 添加队列撤回入口与可见审计记录 |
| 4 枚举校验 | `bb1cfa80` | 单一枚举源：agents.json + manifest + EffortLevels + FastServiceValues |
| 5 编辑期钩子 | `20abb96e` | edit / dry-run 通道给 Router 可读报错 |
| 6 agent=auto | `b75eb34b` | manifest 改按 agent 取键；auto 解不开直接报错（裁决 3） |
| 7 执行档去 harness | `5fee13d8` | `WorkflowNodeAgentProfile.Harness` 删除；`params.harness` 授权期报错 |
| 8 删列 + 迁移代码 | `6b9cb9ee` | cherry-pick 到当前 main；DDL 去列 + `dropWorkflowNodeRunHarness`，先 `VACUUM INTO <db>.pre-harness-drop` 再 DROP |
| 9 面向 Router 收口 | `a9eee01a` + `2321a487` | 提示词字段面、patch 允许字段、工具描述；锚点同步 |
| 10 事件账本去 harness | `1c6aea94` | `router_events.harness` 列与 `RouterEvent.Harness`、投影 segment/turn、前端 payload 字段一并删除；两次删列收敛到 `dropColumnIfPresent` |
| Router 会话与执行器契约补齐 | `83f68d9a`（分支 `fix/router-session-authority`） | retry / answer / send 贯通 new/continue 与同节点历史会话；冻结执行器模型校验；会话删除清除 task/Run/NodeRun/activity 引用 |

Task 1–3 的原执行记录漏写，已按提交历史补齐。Task 8 旧记录中的 `f53a82e0（待摘进 main）` 已过期，当前 main 包含 cherry-pick `6b9cb9ee`。

与计划的偏差一处，已于 2026-12-19 补齐：Task 7 原文要求删「Router 事件列」的
harness，实现先保留 `router_events.harness` 列与 `RouterEvent.Harness` 字段，只停止从
节点行回填。2026-12-19 用户重启后可确认节点列已删，随后按同一口径删事件列
（`1c6aea94`）。

门禁：原 G-WTN worktree 上 `go test ./server/... ./cli/...` 绿；`tsc --noEmit` 与
`vitest run`（374 文件 / 1450 用例）绿；`make check-upstream` 绿。Router 会话补齐分支另验
`go test ./server/internal/kanban ./server/internal/api ./internal/dispatch`，并单独重跑了
会话选择、模型能力、session 引用清理和 Router surface 测试。

删列的执行状态（2026-12-19）：

- `workflow_node_runs.harness`：用户重启新二进制后已在真实库执行。`task-kanban.db`
  的 373 行全部保留，快照 `task-kanban.db.pre-harness-drop` 仍在（373 行，harness 全空）。
- `router_events.harness`：代码与测试已提交，**尚未对真实库执行** —— 迁移只在服务用
  新代码启动时运行。删前实测该列 16682 行全为空，且在真实库副本上跑过
  `DROP COLUMN`：无索引/视图/触发器引用该列，行数不变，`integrity_check` ok。
  因为全空，这次不写快照。其余节点（wsl / fn / pc-win）各自在下次部署重启时执行。
