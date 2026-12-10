# Plans index

This is the only index for execution plans. A plan is active only when listed under
**Active** below. Completed/superseded execution records live in
[PLAN_HISTORY.md](PLAN_HISTORY.md) and are not instructions to resume their old
TODOs or baselines.

> 历史部署 / 发布记录在 [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md)，当前部署状态见其顶部。

## Active

- [Windows 边控端托盘：登录可见与单击唤回](2026-12-10-windows-tray-logon-and-focus.md) — Plan 2026-12-10，Scope: G-XW。计划任务拉起的边控端在 Session 0 没有 shell，托盘图标不出现；按标题找窗口在页面加载后失效，点图标毫无反应。新增 `--desktop-tray` 与登录任务 `\mindfs-tray`（InteractiveToken，只在登录会话跑），第二个实例改按固定托盘窗口类名转交前台权。定向 Go 测试与 Windows 交叉编译通过；未 push、未部署。

> Active 状态只以本节为准；2026-12-04 已把实现提交进入发布 tag 的条目移入
> [PLAN_HISTORY.md](PLAN_HISTORY.md)。

- [Router 负责任务命名](../superpowers/plans/2026-12-10-router-task-naming.md) — Plan 2026-12-10，Scope: G-XH。用户否掉前端启发式命名，要求由 Router 概括首条留言生成任务名并彻底删除自动命名脚本。新增 `router_rename_task` 元数据动作，复用已有的用户留言回合（不新增 LLM 调用）；≤10 个显示单位，只在任务名为空且是首条留言时生效，apply 失败不连累同轮执行；前端新建任务不再生成默认名。定向 Go/web 测试、`tsc`、全量 kanban 测试通过；未 push、未部署、未重启。
- [Router 自主任务管理：实施任务与验收](../superpowers/plans/2026-12-10-router-autonomous-task-management.md) — Plan 2026-12-10，Scope: G-XI / G-XJ / G-XK。按用户批准方案在独立 worktree 实现：只读核查持久退避、通信恢复先对账、预算耗尽内部恢复、完成摘要只呈现一次、待办按稳定 ID 合并与归档卡紧凑展示；保留 question / human_gate / 受保护审批语义、写动作预算与 unknown 不重放保护。执行协调 Opus，后端 Terra/Sonnet，前端 Luna/Sonnet，最终独立审查 Opus。
- [Router 在用户留言回合管理 workflow 节点](../superpowers/plans/2026-12-10-router-user-turn-node-management.md) — Plan 2026-12-10，Scope: G-XF。用户反馈「router 不应该有这么复杂的限制，连 task 的 workflow 节点都不能正常管理」：用户留言回合原本没有 supervision 块，`router_retry_node` 直接以「本回合没有监管块」拒绝；重启后 unknown（uncertain）与投影成 cancelled（non_retryable）的节点也一律不可重试。改为用户留言回合挂 `UserRequested` 观测块，明确指令可重试 uncertain / cancelled 节点、不受每节点自动重试预算限制（每 Run / 每小时动作预算仍生效），`resume_run` 的 uncertain 拦截同样让位；`createWorkflowNodeAttempt` 接受 `NodeRunCancelled`。事件回合的证据分级原样保留。定向 Go 测试与全量 kanban 测试通过；未 push、未部署、未重启。
- [worker 原文与任务流彻底隔离](../superpowers/plans/2026-12-07-worker-raw-text-isolation.md) — Plan 2026-12-07，Scope: G-WP。用户拍板：任何会话结果都不直接进任务流，即使直连也必须由 Router 转述；展示只认转述摘要；无内容时 Router 读会话简报进度，有内容但摘要失败则结构化报错；历史数据只隔离新写入。直连成功行不再写 body，工作流结算写结构化占位而非节点原文，Router `purpose=summary` 发言清空旧 summary 并由 CAS 压缩接管；`settleWorkflowReply` 遇到 Router 转述行只推进状态。定向 Go 测试通过；未 push、未部署、未重启。

- [审批/提问沉底与 worker 收尾选择转提问](../superpowers/plans/2026-12-07-ask-bottom-and-gate-choices.md) — Plan 2026-12-07，Scope: G-WR。用户反馈问题 2/5：审批/ask 必须沉底且先讲解后提问；worker 收尾给出的选择要由 Router 转成提问。服务端与前端排序共用同一合同：打开的 question/human_gate 排最后，收口后回到正常时间序；提示词规则 18 与 `router_ask_user` 描述要求把回合摘录 / 节点 summary / gate 原因里的备选整理成 2–4 个选项。定向 Go/web 测试通过；未 push、未部署、未重启。

- [留言投递可靠性与会话水位兜底](../superpowers/plans/2026-12-08-delivery-reliability.md) — Plan 2026-12-08，Scope: G-WS。用户反馈问题 3（留言丢了/迟迟不生效）与重启后的时间轴停滞。适配器支持 steer 时在 agent loop 边界直送并立即离开 open 队列；明确 rejected 退回节点收尾 FIFO；回执 unknown / 传输错误标 unknown，永不自动重放，并落一张可见的「未送达」卡片；blocked 留言也补可见卡片，不再静默消失。水位改为帧节流 + 30s 定时兜底补写（诊断与失败重试，不参与投递状态机）。定向 Go 测试通过；当前无适配器实现 steer，端口存在但恒回 rejected，线上行为等同旧路径。未 push、未部署、未重启。

- [重启恢复写入证据与证据门的显式声明](../superpowers/plans/2026-12-08-restart-write-evidence.md) — Plan 2026-12-08，Scope: G-WT。重启恢复不再把所有「会话不可证明可恢复」的节点挂起：只有会话不存在且工作区自 StartedAt 后没有任何文件修改（跳过 `.git`）时才重排，扫描失败/StartedAt 缺失/会话存在但不可恢复仍标 unknown 且永不重放。证据门只在节点显式 `writes_workspace=true` 时要求写操作证据；缺省零写保留 done 并打可操作提示。全量 kanban 测试与定向 api 测试通过；未 push、未部署、未重启。

- [Claude 默认模型：显示真实生效值，只由显式选择写回](../superpowers/plans/2026-12-07-agent-default-model-effective.md) — Plan 2026-12-07，Scope: G-WM。用户拍板：界面「默认」必须是真实生效的默认，而不是最近一次用过的模型。删掉每轮 `UpdateAgentDefaultsIfChanged` 写回；`preferences.json` 只在 UI 显式选择时写（新增 `PUT /api/preferences/agent-defaults`），读取侧用 `model_source` 区分用户设置与配置默认；Claude 探针按 `ANTHROPIC_MODEL`/`ANTHROPIC_DEFAULT_MODEL` 解析出 sonnet。定向 Go/web 测试与 `tsc` 通过；隔离实例跑完 haiku 会话后 default 仍为 sonnet/config，显式选 haiku 变 user，清除后回到 sonnet；未 push、未部署、未重启。

- [Worker 本地工作流创作 + 主控持久化](../superpowers/plans/2026-12-07-worker-local-workflow-authoring.md) — Plan 2026-12-07，Scope: G-WJ（P1）/ G-WK（P2）/ G-WL（P3）。用户批准的架构：worker 本地草稿随便增删改（数据面），需要持久化时通过主控开放接口发布，主控保持唯一真值。P1 本地工作区 + `draft-rN` 执行；P2 relay 鉴权发布 / 幂等 / 墓碑删除；P3 按需拉取与自动选择。P4（节点级 UI）非目标。存储层已完成；让 worker 上的 CLI 真正能建草稿的网关接线见下一条（G-WZ）。2026-12-10 独立复核与收尾：P1–P3 逐条核验通过，三处缺陷已按 RED→GREEN 修复并补测试（worker `patch/validate|apply` 读写本地库、relay 删除只允许当前最新版本发布者、墓碑后 `NextSeq` 不回退）；已提交态 HEAD `99cd41bd` 上 `go test` 三包与 `check-upstream`（562 组 / 3524 delta）通过（合跑偶发 sqlite/TempDir 抖动，单跑通过）。当前共享工作区直跑会因另一份在飞计划的未提交改动而红（`workspace.go` 超 500 行、占位组、`server.go` 锚点空格），与本计划无关。P1–P3 已交付、无待执行 TODO；P4 非本计划。未 push、未部署、未重启。

- [Worker 工作流创作网关接线](../superpowers/plans/2026-12-09-worker-workflow-gateway-local-authoring.md) — Plan 2026-12-09，Scope: G-WZ。用户要求 worker 在自己的项目里创建可直接运行的 workflow 并关联 task 启动。CLI 网关自指请求在 worker 上改为本地回放；create 按调用方项目补 `root_id`；发布动作推导与草稿快照读 `workflows.local.json`；worker 本地路径白名单补 `snapshot` / `patch/*`。定向 api 测试通过；未 push、未部署、未重启。

- [`mindfs mcp` 薄壳：worker 侧 task / workflow MCP 工具](mindfs-mcp-thin-server.md) — Plan 2026-12-09，Scope: G-XA。用户裁定在设计「一期不做 MCP server」之上补最小 stdio 薄壳：8 个 task/workflow 工具只做参数映射，复用 CLI 网关与 local token；不暴露 publish/delete/terminate，`pending_approval` 以 `isError` + 完整响应体返回。设计文档 §2.4 已同步。

- [取消回合后状态收口：interrupt 武装先行 + 收口可观测](../superpowers/plans/2026-12-09-cancel-turn-converge.md) — Plan 2026-12-09，Scope: G-XD。「停止不掉」根因：interrupt 的 ACK 与被取消那一代的 ResultMessage 走 SDK 两条通道、顺序不定，result 先到达时被 G-KG 白名单忽略 → 回合 waiter 永不收口，后续取消全打在同一个死 target_turn 上。改为取消决定做出即武装：非边界 result 武装时收口、未武装仍忽略；补 interrupt 成功/超时与 result.ignored 分级日志。竞态回归测试经假 transport 驱动真实 `CancelCurrentTurn`，变异验证（删武装 → 红）已做；验收全达标（提交 `8e0b4a81`）；未 push、未部署、未重启。

- [取消回合的收口兜底：interrupt 已 ACK 但无 result 时强制收口](../superpowers/plans/2026-12-10-cancel-stalled-turn-watchdog.md) — Plan 2026-12-10，Scope: G-XL。G-XD 覆盖不到的停滞子情形（2026-12-10 pc-wsl 生产数据会话）：回合 generation 结束后只剩 origin=task-notification 的 result（被 G-KG 忽略），waiter 永挂；此后取消的 interrupt 在空闲 CLI 上只是 no-op ACK，没有 result 可收口 → 停止不掉。修复：CancelCurrentTurn 在 interrupt ACK 成功后武装兜底，`cancelConvergeTimeout`（8s）内 waiter 仍未被收口且取消标志仍武装时强制收口；按「捕获具体 waiter + 已武装 + 仍在队列」三重判定防误收。定向测试经假 transport 驱动真实 `CancelCurrentTurn`，变异验证（删兜底 → 红）已做；门禁全绿；未 push、未部署、未重启。

- [MindFS Meta-Harness：统一 CLI、运行时注入、内置 Skill 与分层治理](../superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md) — Plan 2026-12-06，设计见 [2026-12-06-meta-harness-cli-and-governance-design.md](../superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md)。按 M1–M4 四个看板任务 + 项目级工作流 `meta-harness-milestone-delivery`（`antigravity/gemini-4-neon` 主导 + `claude/sonnet` / `claude/haiku` 执行）顺序推进；当前状态：**M1（KT-1）已完成**，Scope: G-WI，M2（KT-2）尚未启动。

  M1 完成证据（2026-12-07，分支 `task-160`，6 个提交 `b4ae8cce..6ae82b25`，全部 `Scope: G-WI`）：
  - **交付面**：worker 强制 relay（`worker requires relay` / `implicitWorkerRelay`）、`LocalStatus.ControllerURL` 回退 `Relay.PrimaryURL`、本机 CLI token 记录部署前缀与节点名、`/local/api/agent/{whoami,status,nodes,roots}` 回环网关、`agentgw.CallerRegistry`（24 字节 base64url、按会话 O(1) 吊销、重启自然失效）、`agentgw.Router`（controller 进程内直调控制面、edge 离线降级、节点缓存 miss 自动刷新、relay 兜底）、Claude/Codex/ACP 极薄 `[MINDFS_RUNTIME]` 注入、5 个内嵌 Skill + `whoami/status/node/root/skill` 核心 CLI。
  - **Review Focus 已闭环**：#1 共享进程不串号（`TestPoolOpenInjectsNodeEnvWithoutLeakingCallerTokenToSharedProcesses` 钉住 Codex/ACP 永不带 `MINDFS_CALLER_TOKEN`）；#2 重启后 ACP 非首轮自动检测失效令牌并补注（`session_runtime_ctx.go` 的 `needsRuntimeTokenRefresh` / `RuntimeTokenRefreshed`）。
  - **测试**：`go test ./internal/agentskills/... ./server/internal/agentgw/... ./server/internal/api/... ./server/app/... ./cli/cmd/...` 全绿；`make check-upstream` 通过（534 组 / 3330 个 delta 文件全覆盖）；`go run ./scripts/scope-id check` 通过；`make build` 通过。
  - **live relay 审计**：`pc-wsl` / `fn` 生效配置的 `enrollment.relay.enabled=true` 且中继名为节点名，`/mindfs/relay/{pc-wsl,fn,pc}/health` 均 200，无需热补。
  - **登记**：G-WI 已补齐 `boundary` + 35 个文件 / 15 个针对性测试 / 56 条锚点。
  - **未做**：未 push、未部署、未重启任何节点（本机 `sudo systemctl restart mindfs` 仍只由用户执行）。

- [答复停住节点：目标解析与幂等收口](../superpowers/plans/2026-12-06-answer-waiting-node-target.md) — Plan 2026-12-06，Scope: G-WF。用户报告：#152 的新指令被完全忽略、没有任何执行。根因是 Router 工具把答复目标绑到陈旧 waiting 行（`:execute::0:1`），而服务用 `PrevAttemptID == nodeRunID` 判重放，于是每条新答复都被当成上一次的重放静默吞掉；回执仍声称「正在重跑」。修复：工具与 apply 端口按节点折叠到最新尝试；幂等改按 `user_answer_activity_id`；陈旧 ID 向前解析；回执只在真的建了新尝试时声称重跑。三条回归测试先红后绿（旧逻辑下分别失败于 created/绑定/回执），定向 Go 测试通过；未 push、未部署、未重启。

- [Antigravity 内置命令接入与 compact 通道](../superpowers/plans/2026-12-05-agy-builtin-commands.md) — Plan 2026-12-05，Scope: G-VX。用户要求：定位 agy 内置命令（尤其 compact）没接进 MindFS 的根因并修复。根因是 ACP 探测会话无订阅者时提前返回、命令表异步到达而探测立刻读缓存、压缩能力写死 claude/codex、ACP 无 compact 事件。修复把命令表缓存与订阅者解耦、`ListCommands` 有界等待首份通知、按「原生通道 OR agent 自报 compact」判能力、`/compact` 成功收尾时补发归一化 compact 事件。定向 Go 测试通过；隔离实例中 antigravity 命令表 77 条、`POST /compact` 由 400 变 202 且压缩事件落地；未 push、未部署、未重启。

- [任务面板：胶囊合并、输入栏稳定、Router 会话跳转、Agent 选择](../superpowers/plans/2026-12-04-task-panel-composer-controls.md) — Plan 2026-12-04，Scope: G-VU。用户要求：① 输入栏底部胶囊合并成执行详情/监管记录两颗，完成证据并入执行详情；② 首行输入不再因控件行出现而布局跳变；③ 顶部控制栏提供 Router 会话直达入口，仍走普通会话视图且不改动权限/列表过滤；④ 任务顶栏不再重复显示状态；⑤ 输入栏复用 AgentSelector，并把本轮 Agent 选择写入留言 payload 后沿 direct/workflow fallback/监管重试传递。定向 Go/前端测试通过；未 push、未部署、未重启。

- [活动流一致性：回复展示稳定、排序统一、结算与体检修正](../superpowers/plans/2026-12-04-activity-stream-consistency.md) — Plan 2026-12-04，Scope: G-VO / G-VP / G-VQ / G-VR / G-VS。用户批准范围 3：① 直连完成回复正文固定为原文，压缩摘要只进任务卡；② 新增 `completed_at` 统一前后端活动排序；③ 修复直连无 Run 时 record_acceptance 报错；④ 健康提示改为「未观察到新输出」；⑤ step_observed 作为已知非调度事件消费。实施完成：`go test ./server/internal/kanban/` 全量通过，`web` 测试与 `tsc` 通过，`go run ./scripts/check-upstream` 通过；未 push、未部署、未重启。

- [任务面板：系统行左对齐、去掉空占位、Router 先回复再交付](../superpowers/plans/2026-12-04-router-opening-say-and-system-alignment.md) — Plan 2026-12-04，Scope: G-VL。用户要求：① 系统事件不再居中；② 不显示「正在回复中」占位，没有正文就不渲染；③ Router 派发前先用一句话说明目标与去向。前端把手系统行并入 Agent 左对齐骨架、空 pending/running 行直接不渲染；后端新增开场白规则，`isOpeningSay` 保留派发轮首条 say，顺序归一保证 say 先于执行动作。定向 Go/前端测试通过；未 push、未部署、未重启。

- [Codex 会话正文与工具调用交错顺序丢失](../superpowers/plans/2026-12-04-codex-block-interleave.md) — Plan 2026-12-04，Scope: G-VN。执行中交错的正文与工具调用，回合结束后正文扎成一整块、338 张工具卡沉底。根因：`BuildTurnBlocks` 按行号排 aux，而 codex 正文整轮无换行，所有 aux 都是 line=1。修复：`ExchangeAux` 记录事件发生时的正文字节偏移，全部 aux 带偏移时按偏移切口编译块，历史数据退回行号路径。定向 Go 测试通过；未 push、未部署、未重启。

- [前端壳缓存失效与手动强刷](../superpowers/plans/2026-12-03-shell-cache-invalidation.md) — Plan 2026-12-03，Scope: G-VK。用户选定「先彻底清缓存再看一眼」：只读排查确认 `SHELL_CACHE` 随构建戳变化、HTML/SW 已 no-cache、无需 `Service-Worker-Allowed`；真正缺口是 manifest 无缓存头且被当 `text/plain`、原生壳不注册 SW 且长驻页面不会自行重载。修复：manifest 改 `application/manifest+json` + no-cache；构建戳注入 HTML meta 并新增 `GET /api/app/shell-version`（no-store）；页面回前台/联网/每 10 分钟比对后一次性 reload；关于页加 bundle 名与「强制刷新界面」（注销 SW、清 `mindfs-*` 缓存）。前端 typecheck/build/24 条测试与定向 Go 测试通过；未 push、未部署、未重启。

- [移动端设置页与 Agent 配置排版修复](../superpowers/plans/2026-12-03-mobile-ui-polish.md) — Plan 2026-12-03，Scope: G-UZ。安卓真机三个问题：设置页标题顶进状态栏（改 `max(var(--mindfs-safe-area-*), env(...))`）、九个分区横向滚动（改三列网格）、Agent 分区永远「暂无 Agent 配置」（设置页自行拉目录并去重标题）。另修 Agent 配置浮层的排版：保持原地锚定在文件树 header 下（用户明确不要全屏/居中），供应商行允许换行，单按钮行占满整行、标签与按钮垂直居中。未 push、未部署、未重启。

- [hasee 边控端：状态可查 · 安装器快捷方式 · 局域网可达 · 自动切换 · 升级](../superpowers/plans/2026-11-24-hasee-edge-controller-five-items.md) — Plan 2026-11-24，Scope: G-QV / G-QW（P0/P1 完成，P2–P4 未动工），完整执行记录见 `PLAN_HISTORY.md`。

- [Agent settings unified](agent-settings-unified.md)

## History

- [PLAN_HISTORY.md](PLAN_HISTORY.md) — Completed/superseded execution records, including the entries moved out of this index on 2026-12-04.
- [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md) — Deployment and release history; the current deployment status is at the top.

## Plan rules

- Do not infer that a plan is active from its filename or an unchecked list inside it.
- Keep one active plan per coherent goal; link it here and state its status in this index.
- Record implementation results in the plan, then update this index in the same change.
- Historical documents may keep old measurements when clearly labeled as historical evidence.
