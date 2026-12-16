# Mann 校准三链收尾失败分析与修复计划

> Scope IDs: G-ZM（ claimed 2026-12-15T11:00Z）
> 
> Plan 2026-12-15。任务：综合分析 #77/#78/#79 的收尾失败根因，并落地修复。

## 0. 一句话结论

三条任务链的失败是**三层根因叠加**：
- L1 Router 决策看不到真实转录（G-ZK 已修代码，未 ship）
- L2 节点投影与远端进程脱钩（#78 新问题，需新增）
- L3 收口层协议缺失（证据门、pending 结算、会话绑定，新增）

## 1. 背景与问题边界

| 任务 | 根因 | 状态 | 修复状态 |
|---|---|---|---|
| #77 Mann 校准失败归因 | R7 提问卡代答不关卡 + R5 长跑进程不可见 | success（卡滞后补关） | 已修代码（`80f1b325`）未 ship |
| #78 Mann 校准 v2 | R1/R2/R3 Router 盲目决策 + R5 进程脱钩 + R8 会话无法绑回 | waiting_user（节点成功） | 已修代码未 ship，新增需求 |
| #79 Mann 归因补证 | R4 证据门路径错位 + R6 pending 卡死 | waiting_user（证据门三连拒） | 未修 |

**数据源**：pc-wsl 设备库 `/home/nnb/.config/mindfs/task-kanban.db`（只读 URI 打开）

**本轮范围**：只读分析 + TDD 实现 + 本地验证；**不部署、不重启、不删数据**。

## 2. 根因分层诊断

### L1 · Router 决策层（G-ZK 已诊断）

| 编号 | 根因 | 证据 | 修法 | 状态 |
|---|---|---|---|---|
| R1 | Router 不读转录，67% 结算回合 `had_tool_calls=0` | 全库 400 决策：70/105 结算回合零工具 | brief 注入三档进度 + 证据门 | `5ba84985` 已提交未 ship |
| R2 | 简短总结被截断在 token 中间 | #96 981→586 字，切在 IP 端口 | 截断器只在句末标点切，上限 1000 字 | `5ba84985` 已提交未 ship |
| R3 | 规则 5/18 冲突 → 校验失败整轮拒绝 | 8/8 rejected，同原因 | 允许 `[say, ask_user]` 同轮 | `80f1b325` 已提交未 ship |

### L2 · 进程投影层（#78 新问题）

| 编号 | 根因 | 证据 | 修法 | 状态 |
|---|---|---|---|---|
| R5 | 长跑进程与投影脱钩：`unknown/cancelled` 与远端 PID 4168471 一直跑对不上 | #78 attempt1 2 小时投影未动；重启后盲目 retry 开新 run | `startup_reconcile` 遇 unknown 先查 exec.go 会话，不盲目 retry | **需新增** |
| R8 | 活会话无法绑回节点：你要求"以第二个会话为准"，Router 开新 run 而非绑定 | #78 02:18 要求对齐；新 attempt 在 rsync 上阻塞 | 新增 `set_node_session` 动作 | **需新增** |

### L3 · 收口层（#79 新问题）

| 编号 | 根因 | 证据 | 修法 | 状态 |
|---|---|---|---|---|
| R4 | 证据门路径与 worktree 产物错位：绝对路径 + node_id 被 `IsAbs` 短路 | #79 三轮收口全拒：相对路径→不存在、链接→越界、绝对路径→不接受 | 证据门支持绝对路径，用 node_id 解析工作树根，再校验未越界 | **需新增** |
| R6 | pending 占位行无人结算：直连回合放弃时，两条 `agent_reply/pending` 永挂 | #79 02:15/02:22 的空 pending + `direct_stalled` 巡检只报不结算 | 新增 `finishPendingForDirectTurn`，放弃直连时自动标失败 | **需新增** |

## 3. 修复方案（按优先级）

### P0（已实现，需 ship 验证）

| Commit | 修改内容 | 作用 |
|---|---|---|
| `5ba84985` | brief 注入三档进度、证据门、unknown 分流、retry 前情 | R1/R2/R3 |
| `80f1b325` | 代答关卡（brief 暴露 pending_question/关卡分支/complete 硬门/兜底截获） | R7 |
| `8a56ca81` | 复查收口（删死代码 `completionReplyIsValid`、假绿测试改钉真实行为） | — |

**Ship 顺序**：
1. `bash scripts/deploy-all.sh` 到 pc-wsl/fn
2. 本机 `sudo systemctl restart mindfs`
3. 观察 #79 是否能三轮通过证据门

### P1（新增需求，TDD 实现）

#### P1.1 证据门支持绝对路径（#79 直接卡点）

**目标**：当 `node_id` 非空时，`completionResolvePath` 接受绝对路径，用 `node_id` 解析工作树根，再校验未越界。

**实现点**：
- `server/internal/kanban/workflow_completion_rules.go:completionResolvePath`
- `server/internal/kanban/workflow_completion_rules.go:completionWorkspaceRoots`（第四来源）
- `server/internal/kanban/workflow_acceptance.go:evaluateAcceptanceArtifact`

**绝对路径允许根（2026-12-15 用户拍板方案 A）**：节点工作树 → 任务工作树 → 项目根 → 项目根 `git worktree list` 列出的真实工作树。第四来源是为 #79 补的：该 run 节点/任务都没有记录工作树，证据只写在项目兄弟工作树（`/home/nnb/projects/worktrees/wind-diff-world-model/s2-14-mann-generator-eval`）里，仅靠三级根必然判越界。相对路径仍只以解析根为基准；符号链接守卫对每个允许根都解析真实路径，链接逃逸照旧拦截；项目根不是 git 仓库时静默跳过（不产生 git 错误日志）。

**测试**：
- `TestEvidenceGateAcceptsAbsolutePathWithinResolvedRoot`
- `TestEvidenceGateRejectsAbsolutePathOutsideResolvedRoot`
- `TestEvidenceGateAbsolutePathSymlinkEscapeStillBlocked`
- `TestEvidenceGateAcceptsAbsolutePathInProjectGitWorktree`（第四来源命中）
- `TestEvidenceGateRejectsAbsolutePathOutsideProjectGitWorktrees`（第四来源不放宽越界）
- `TestEvidenceGateSymlinkEscapeFromProjectWorktreeStillBlocked`（第四来源不放宽链接守卫）

#### P1.2 pending 占位行结算（#79 僵尸行）

**目标**：Router 决定 `silent`（不重试直连）时，自动标 `run_id=""` 的 pending 行为失败/取消。

**实现点**：
- `server/internal/kanban/router_service_recovery.go:failRoutePlaceholder`
- `server/internal/kanban/router_supervision.go:finishPendingForDirectTurn`

**测试**：
- `TestPendingPlaceholderSettledOnDirectTurnAbandon`

#### P1.3 set_node_session 动作（#78 恢复不了）

**目标**：新增 `RouterActionSetNodeSession`，支持"把活会话绑定到节点"。

**实现点**：
- `server/internal/kanban/router_types.go:RouterAction`
- `server/internal/kanban/router_tools_specs.go:router_set_node_session`
- `server/internal/kanban/activity_route_apply.go:applyRouteSetNodeSession`

**测试**：
- `TestSetNodeSessionBindsExistingSessionToNode`

### P2（长期改进，不计入本轮）

| 编号 | 改造 | 说明 |
|---|---|---|
| R5.1 | worker Bash 工具定期补充 `ps aux` 输出 | 让 Router 看到远端进程状态 |
| R5.2 | `router_inspect_process` 工具 | 新增工具让 Router 直接查远端进程 |

## 4. 验证计划

| 测试 | 验证点 | 资源 |
|---|---|---|
| `go test ./server/internal/kanban/ -count=1` | 钉子测试 + 全量 | 本地 |
| `make check-upstream` | G-ZK/G-ZM 覆盖 | 本地 |
| 隔离重算 #79 | 证据门通过（生产库在线副本 + 演练二进制） | pc-wsl |
| 隔离演练 #78 | 会话绑定可用（副本库） | pc-wsl |

## 5. 风险与取舍

| 项 | 风险 | 缓解 |
|---|---|---|
| P1.1 绝对路径支持 | 可能绕过符号链接守卫 | 仍走 `completionGuardSymlinkEscape`，且对每个允许根解析真实路径 |
| P1.1 第四来源 | 把项目任意 git 工作树都当工作区 | 只认本项目根 `git worktree list` 的登记项；项目外路径、链接逃逸仍有测试钉住 |
| P1.2 pending 结算 | 误标正在跑的直连 | `run_id=""` + `session_key==""` 双守卫 |
| P1.3 set_node_session | 会话与节点能力不匹配 | 入参校验 node_id 存在且 session 存在 |

## 6. 决议与落地状态（2026-12-15）

**决议：选项 1 全做（P0+P1）。** 用户确认四项语义：P1.3 只改最新 attempt 行、不自动 resume；P1.1 绝对路径只认解析出的根；P1.2 仅 direct_stalled 非重试时结算。

- P0（G-ZK）：`5ba84985` / `80f1b325` / `8a56ca81` 已提交，未 ship。
- P1.1/P1.2/P1.3（G-ZM）：已 TDD 落地并提交（本文件同批入库）；未部署、未重启任何节点。
- 工作区曾有一份半截 P1.1 改动（`completionResolvePath` 加参但调用点未同步、桩函数返回默认根），已按确认语义收敛：删桩，绝对路径对调用方传入的根做 containment，符号链接守卫共用。
- **2026-12-15 ship 后隔离验证**：#78 绑定演练通过；#79 用生产库副本重算仍 blocked —— 该 run 节点/任务都没有工作树记录，路径只写在节点 prompt 里，三级根只能落到项目根。用户拍板**方案 A**：绝对路径包含性检查增加第四来源（项目根 `git worktree list` 列出的真实工作树），symlink 守卫不变。已实现并补三条测试；#79 现有数据在副本上重算通过。

**遗留（不在本轮）：** 本机服务重启以加载 G-ZM/P0（用户执行）；P2 两项（R5.1/R5.2）长期改进未启动。
