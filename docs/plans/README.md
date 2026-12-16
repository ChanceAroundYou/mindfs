# Plans index

This is the only index for execution plans. A plan is active only when listed under
**Active** below. Completed/superseded execution records live in
[PLAN_HISTORY.md](PLAN_HISTORY.md) and are not instructions to resume their old
TODOs or baselines.

> 历史部署 / 发布记录在 [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md)，当前部署状态见其顶部。

## Active

- [节点升级收敛：一条路 + 上游可插拔（含 Linux 端备份/回滚/对账）](2026-12-16-node-update-consolidation.md) — Plan 2026-12-16，Scope: G-ZX。Windows 包目录不再写死 `D:\AI\mindfs-packages`，改由 `$env:LOCALAPPDATA` 推导（hasee 只有 C:），`deploy-win.sh` 一律向节点现取；Linux worker 抽出 `scripts/deploy-node-lib.sh` 共用备份（`~/.mindfs-backups/<时间戳>`）、`--rollback` 与 sha256 字节对账，健康改探 `/health` 而非只看 `is-active`（fn 由 mindfs-ensure 兜底）。用户裁决「一条路、上游可不同、不每次发 GitHub release、不经 UI、路径不变数据不丢」已写进计划；把该管线收进二进制是下一步。契约测试 `node-deploy-safety.test.mjs`；未连节点、未部署。

- [Windows 通用包目录更新：mindfs-updater.ps1 + current.json](2026-12-16-windows-package-updater.md) — Plan 2026-12-16，Scope: G-ZO。把 Windows 边控端「往家目录塞编号脚本 + tgz」的临时更新收敛为通用方案：固定包目录（默认 `%LOCALAPPDATA%\mindfs\packages\`）+ `manifest\current.json` 驱动 + 常驻更新器三模式（无参更新 / `-VerifyOnly` / `-Rollback`，失败自动回滚）；版本号、哈希、路径全从 manifest 读，脚本纯 ASCII。`deploy-win.sh` 默认走包通道，旧内联替换保留为 `MINDFS_WIN_LEGACY=1` 回退；NSIS 首次装机不变，新增 `install-first.ps1` 初始化包目录。契约测试 `win-package-updater.test.mjs`；未连节点、未部署。

- [Router 运行期回合投递缺来源留言导致进程 panic](2026-12-15-router-deliver-nil-user-activity.md) — Plan 2026-12-15，Scope: G-ZN。pc-wsl ship 后每 5s 崩溃重启：启动恢复重放一条 worker_request 决策（`deliver_to_active_run`）时 `applyRouteDeliver` 解引用 nil `userAct` 触发 SIGSEGV。修复：两处 worker_request 白名单移除 `deliver`（校验层 + 应用守卫），`deliver` / `answer_waiting` applier 增加 nil 留言早退错误；三条测试覆盖校验拒绝、重放返回错误不崩溃、applier 防御。定向测试与全量 kanban 包通过；待 ship 后核对 pc-wsl 崩溃循环终止。

- [任务详情列表：root not found 带上账户与节点线索](2026-12-15-task-list-root-error-diagnostics.md) — Plan 2026-12-15，Scope: G-ZI。登录态丢失时详情请求不带 `user=`，服务端回落主账户；主账户没有该项目时 `GET /api/tasks` 回裸 400。列表端点对 root not found 改回 404（与 rename/remove/sessions-list 读路径约定一致），文案带上 root_id、user= 与注册 roots；诊断构造收进 `enrichRootNotFoundError`，建任务路径（仍 400）共用。定向 Go 测试通过；未 push、未部署、未重启。

- [删除「会话体检」菜单入口，只保留「会话维护」](2026-12-14-remove-session-health-entry.md) — Plan 2026-12-14，Scope: G-ZG。用户裁定会话页 ⋯ 菜单里重复的「会话体检」删除：SessionHealthPanel 组件与挂载、菜单项与 SESSION_HEALTH_EVENT、hook 的 mode 参数、死 i18n 键一并清理；会话信息区（复制会话信息）不动，后端无独立体检端点。tsc、全量 web 测试与构建通过，bundle 无「会话体检」残留；check-upstream 全绿；未 push、未部署、未重启。

- [长驻 Claude 会话的可靠回合收口（turn / generation / AskUser）](2026-12-14-turn-convergence-askuser-lifecycle.md) — Plan 2026-12-14，Scope: G-ZF。后台 task-notification 收尾 result 双判据 miss 时永久 `result.ignored`、提问卡 awaiting 不按 call ID 关联、看门狗可无限豁免。ignored result 为当前 generation 的 waiter 武装有限窗口，真实进展续窗、反复 ignored 不续、无挂起提问/工具时经既有 `forceCompleteStalledTurn` 收口（outcome=`unknown_result_terminal`）；AskUser 重复答不覆盖、终态后不复活、取消/重启清态；hub awaiting 错 ID 终态不清活提问；看门狗只豁免 hub 确认的正常等待。定向测试与三种变异的反向验证通过；未 push、未部署、未重启。

- [Worker workflow 自由创建与发布审批移除](worker-workflow-open.md) — Plan 2026-12-12，Scope: G-YM / G-YN。用户裁定彻底去掉 workflow 发布审批，worker 可自由新建/修改/发布 workflow，减少人工介入。`workflowPublishNeedsApproval` 恒 false（全局/覆盖不再落待批准卡，保留 legacy 待批准卡解析路径）；`validateRuntimeEventActions` 把 save_workflow / patch_run 纳入通用白名单，运行期事件回合也能直接发。定向 Go 测试与全量 kanban/api/app/cli 测试通过；未 push、未部署、未重启。

- [agy 档位按模型自适应与不支持档位的自动映射](2026-12-11-agy-effort-per-model.md) — Plan 2026-12-11。antigravity 的档位选择器对所有模型列出同一组档位（含没有任何模型支持的 max）；请求不支持档位时 agy 以 -32602 拒绝。由 tier-suffixed availableModels 归纳每模型档位并隐藏不支持项，请求越界时映射到该模型最高档；运行中改档位在 ACP 会话上就地生效。定向 Go 测试通过；未 push、未部署、未重启。

- [Windows 边控端托盘：登录可见与单击唤回](2026-12-10-windows-tray-logon-and-focus.md) — Plan 2026-12-10，Scope: G-XW。计划任务拉起的边控端在 Session 0 没有 shell，托盘图标不出现；按标题找窗口在页面加载后失效，点图标毫无反应。新增 `--desktop-tray` 与登录任务 `\mindfs-tray`（InteractiveToken，只在登录会话跑），第二个实例改按固定托盘窗口类名转交前台权。定向 Go 测试与 Windows 交叉编译通过；未 push、未部署。

> Active 状态只以本节为准；2026-12-04 已把实现提交进入发布 tag 的条目移入
> [PLAN_HISTORY.md](PLAN_HISTORY.md)。

- [Router 负责任务命名](../superpowers/plans/2026-12-10-router-task-naming.md) — Plan 2026-12-10，Scope: G-XH。用户否掉前端启发式命名，要求由 Router 概括首条留言生成任务名并彻底删除自动命名脚本。新增 `router_rename_task` 元数据动作，复用已有的用户留言回合（不新增 LLM 调用）；≤10 个显示单位，只在任务名为空且是首条留言时生效，apply 失败不连累同轮执行；前端新建任务不再生成默认名。定向 Go/web 测试、`tsc`、全量 kanban 测试通过；未 push、未部署、未重启。
- [Router 在用户留言回合管理 workflow 节点](../superpowers/plans/2026-12-10-router-user-turn-node-management.md) — Plan 2026-12-10，Scope: G-XF。用户反馈「router 不应该有这么复杂的限制，连 task 的 workflow 节点都不能正常管理」：用户留言回合原本没有 supervision 块，`router_retry_node` 直接以「本回合没有监管块」拒绝；重启后 unknown（uncertain）与投影成 cancelled（non_retryable）的节点也一律不可重试。改为用户留言回合挂 `UserRequested` 观测块，明确指令可重试 uncertain / cancelled 节点、不受每节点自动重试预算限制（每 Run / 每小时动作预算仍生效），`resume_run` 的 uncertain 拦截同样让位；`createWorkflowNodeAttempt` 接受 `NodeRunCancelled`。事件回合的证据分级原样保留。定向 Go 测试与全量 kanban 测试通过；未 push、未部署、未重启。

- [留言投递可靠性与会话水位兜底](../archive/superpowers/plans/2026-12-08-delivery-reliability.md) — Plan 2026-12-08，Scope: G-WS。用户反馈问题 3（留言丢了/迟迟不生效）与重启后的时间轴停滞。适配器支持 steer 时在 agent loop 边界直送并立即离开 open 队列；明确 rejected 退回节点收尾 FIFO；回执 unknown / 传输错误标 unknown，永不自动重放，并落一张可见的「未送达」卡片；blocked 留言也补可见卡片，不再静默消失。水位改为帧节流 + 30s 定时兜底补写（诊断与失败重试，不参与投递状态机）。定向 Go 测试通过；当前无适配器实现 steer，端口存在但恒回 rejected，线上行为等同旧路径。未 push、未部署、未重启。

- [重启恢复写入证据与证据门的显式声明](../archive/superpowers/plans/2026-12-08-restart-write-evidence.md) — Plan 2026-12-08，Scope: G-WT。重启恢复不再把所有「会话不可证明可恢复」的节点挂起：只有会话不存在且工作区自 StartedAt 后没有任何文件修改（跳过 `.git`）时才重排，扫描失败/StartedAt 缺失/会话存在但不可恢复仍标 unknown 且永不重放。证据门只在节点显式 `writes_workspace=true` 时要求写操作证据；缺省零写保留 done 并打可操作提示。全量 kanban 测试与定向 api 测试通过；未 push、未部署、未重启。

- [Claude 默认模型：显示真实生效值，只由显式选择写回](../superpowers/plans/2026-12-07-agent-default-model-effective.md) — Plan 2026-12-07，Scope: G-WM。用户拍板：界面「默认」必须是真实生效的默认，而不是最近一次用过的模型。删掉每轮 `UpdateAgentDefaultsIfChanged` 写回；`preferences.json` 只在 UI 显式选择时写（新增 `PUT /api/preferences/agent-defaults`），读取侧用 `model_source` 区分用户设置与配置默认；Claude 探针按 `ANTHROPIC_MODEL`/`ANTHROPIC_DEFAULT_MODEL` 解析出 sonnet。定向 Go/web 测试与 `tsc` 通过；隔离实例跑完 haiku 会话后 default 仍为 sonnet/config，显式选 haiku 变 user，清除后回到 sonnet；未 push、未部署、未重启。


- [`mindfs mcp` 薄壳：worker 侧 task / workflow MCP 工具](mindfs-mcp-thin-server.md) — Plan 2026-12-09，Scope: G-XA。用户裁定在设计「一期不做 MCP server」之上补最小 stdio 薄壳：8 个 task/workflow 工具只做参数映射，复用 CLI 网关与 local token；不暴露 publish/delete/terminate，`pending_approval` 以 `isError` + 完整响应体返回。设计文档 §2.4 已同步。

- [取消回合后状态收口：interrupt 武装先行 + 收口可观测](../superpowers/plans/2026-12-09-cancel-turn-converge.md) — Plan 2026-12-09，Scope: G-XD。「停止不掉」根因：interrupt 的 ACK 与被取消那一代的 ResultMessage 走 SDK 两条通道、顺序不定，result 先到达时被 G-KG 白名单忽略 → 回合 waiter 永不收口，后续取消全打在同一个死 target_turn 上。改为取消决定做出即武装：非边界 result 武装时收口、未武装仍忽略；补 interrupt 成功/超时与 result.ignored 分级日志。竞态回归测试经假 transport 驱动真实 `CancelCurrentTurn`，变异验证（删武装 → 红）已做；验收全达标（提交 `8e0b4a81`）；未 push、未部署、未重启。

- [取消回合的收口兜底：interrupt 已 ACK 但无 result 时强制收口](../archive/superpowers/plans/2026-12-10-cancel-stalled-turn-watchdog.md) — Plan 2026-12-10，Scope: G-XL。G-XD 覆盖不到的停滞子情形（2026-12-10 pc-wsl 生产数据会话）：回合 generation 结束后只剩 origin=task-notification 的 result（被 G-KG 忽略），waiter 永挂；此后取消的 interrupt 在空闲 CLI 上只是 no-op ACK，没有 result 可收口 → 停止不掉。修复：CancelCurrentTurn 在 interrupt ACK 成功后武装兜底，`cancelConvergeTimeout`（8s）内 waiter 仍未被收口且取消标志仍武装时强制收口；按「捕获具体 waiter + 已武装 + 仍在队列」三重判定防误收。定向测试经假 transport 驱动真实 `CancelCurrentTurn`，变异验证（删兜底 → 红）已做；门禁全绿；未 push、未部署、未重启。


- [答复停住节点：目标解析与幂等收口](../archive/superpowers/plans/2026-12-06-answer-waiting-node-target.md) — Plan 2026-12-06，Scope: G-WF。用户报告：#152 的新指令被完全忽略、没有任何执行。根因是 Router 工具把答复目标绑到陈旧 waiting 行（`:execute::0:1`），而服务用 `PrevAttemptID == nodeRunID` 判重放，于是每条新答复都被当成上一次的重放静默吞掉；回执仍声称「正在重跑」。修复：工具与 apply 端口按节点折叠到最新尝试；幂等改按 `user_answer_activity_id`；陈旧 ID 向前解析；回执只在真的建了新尝试时声称重跑。三条回归测试先红后绿（旧逻辑下分别失败于 created/绑定/回执），定向 Go 测试通过；未 push、未部署、未重启。

- [Antigravity 内置命令接入与 compact 通道](../superpowers/plans/2026-12-05-agy-builtin-commands.md) — Plan 2026-12-05，Scope: G-VX。用户要求：定位 agy 内置命令（尤其 compact）没接进 MindFS 的根因并修复。根因是 ACP 探测会话无订阅者时提前返回、命令表异步到达而探测立刻读缓存、压缩能力写死 claude/codex、ACP 无 compact 事件。修复把命令表缓存与订阅者解耦、`ListCommands` 有界等待首份通知、按「原生通道 OR agent 自报 compact」判能力、`/compact` 成功收尾时补发归一化 compact 事件。定向 Go 测试通过；隔离实例中 antigravity 命令表 77 条、`POST /compact` 由 400 变 202 且压缩事件落地；未 push、未部署、未重启。

- [任务面板：胶囊合并、输入栏稳定、Router 会话跳转、Agent 选择](../superpowers/plans/2026-12-04-task-panel-composer-controls.md) — Plan 2026-12-04，Scope: G-VU。用户要求：① 输入栏底部胶囊合并成执行详情/监管记录两颗，完成证据并入执行详情；② 首行输入不再因控件行出现而布局跳变；③ 顶部控制栏提供 Router 会话直达入口，仍走普通会话视图且不改动权限/列表过滤；④ 任务顶栏不再重复显示状态；⑤ 输入栏复用 AgentSelector，并把本轮 Agent 选择写入留言 payload 后沿 direct/workflow fallback/监管重试传递。定向 Go/前端测试通过；未 push、未部署、未重启。

- [活动流一致性：回复展示稳定、排序统一、结算与体检修正](../archive/superpowers/plans/2026-12-04-activity-stream-consistency.md) — Plan 2026-12-04，Scope: G-VO / G-VP / G-VQ / G-VR / G-VS。用户批准范围 3：① 直连完成回复正文固定为原文，压缩摘要只进任务卡；② 新增 `completed_at` 统一前后端活动排序；③ 修复直连无 Run 时 record_acceptance 报错；④ 健康提示改为「未观察到新输出」；⑤ step_observed 作为已知非调度事件消费。实施完成：`go test ./server/internal/kanban/` 全量通过，`web` 测试与 `tsc` 通过，`go run ./scripts/check-upstream` 通过；未 push、未部署、未重启。

- [任务面板：系统行左对齐、去掉空占位、Router 先回复再交付](../superpowers/plans/2026-12-04-router-opening-say-and-system-alignment.md) — Plan 2026-12-04，Scope: G-VL。用户要求：① 系统事件不再居中；② 不显示「正在回复中」占位，没有正文就不渲染；③ Router 派发前先用一句话说明目标与去向。前端把手系统行并入 Agent 左对齐骨架、空 pending/running 行直接不渲染；后端新增开场白规则，`isOpeningSay` 保留派发轮首条 say，顺序归一保证 say 先于执行动作。定向 Go/前端测试通过；未 push、未部署、未重启。

- [Codex 会话正文与工具调用交错顺序丢失](../superpowers/plans/2026-12-04-codex-block-interleave.md) — Plan 2026-12-04，Scope: G-VN。执行中交错的正文与工具调用，回合结束后正文扎成一整块、338 张工具卡沉底。根因：`BuildTurnBlocks` 按行号排 aux，而 codex 正文整轮无换行，所有 aux 都是 line=1。修复：`ExchangeAux` 记录事件发生时的正文字节偏移，全部 aux 带偏移时按偏移切口编译块，历史数据退回行号路径。定向 Go 测试通过；未 push、未部署、未重启。

- [前端壳缓存失效与手动强刷](../superpowers/plans/2026-12-03-shell-cache-invalidation.md) — Plan 2026-12-03，Scope: G-VK。用户选定「先彻底清缓存再看一眼」：只读排查确认 `SHELL_CACHE` 随构建戳变化、HTML/SW 已 no-cache、无需 `Service-Worker-Allowed`；真正缺口是 manifest 无缓存头且被当 `text/plain`、原生壳不注册 SW 且长驻页面不会自行重载。修复：manifest 改 `application/manifest+json` + no-cache；构建戳注入 HTML meta 并新增 `GET /api/app/shell-version`（no-store）；页面回前台/联网/每 10 分钟比对后一次性 reload；关于页加 bundle 名与「强制刷新界面」（注销 SW、清 `mindfs-*` 缓存）。前端 typecheck/build/24 条测试与定向 Go 测试通过；未 push、未部署、未重启。

- [移动端设置页与 Agent 配置排版修复](../archive/superpowers/plans/2026-12-03-mobile-ui-polish.md) — Plan 2026-12-03，Scope: G-UZ。安卓真机三个问题：设置页标题顶进状态栏（改 `max(var(--mindfs-safe-area-*), env(...))`）、九个分区横向滚动（改三列网格）、Agent 分区永远「暂无 Agent 配置」（设置页自行拉目录并去重标题）。另修 Agent 配置浮层的排版：保持原地锚定在文件树 header 下（用户明确不要全屏/居中），供应商行允许换行，单按钮行占满整行、标签与按钮垂直居中。未 push、未部署、未重启。

- [hasee 边控端：状态可查 · 安装器快捷方式 · 局域网可达 · 自动切换 · 升级](../superpowers/plans/2026-11-24-hasee-edge-controller-five-items.md) — Plan 2026-11-24，Scope: G-QV / G-QW（P0/P1 完成，P2–P4 未动工），完整执行记录见 `PLAN_HISTORY.md`。

- [Agent settings unified](agent-settings-unified.md)

## History

- [Superpowers 执行记录索引](../superpowers/README.md) — 已单独登记的历史计划/设计稿索引（均带 ARCHIVED 横幅，不作为当前指令）。
- [文档归档](../archive/README.md) — 未单独登记的旧计划、设计稿与一次性报告的归档目录及约定。
- [PLAN_HISTORY.md](PLAN_HISTORY.md) — Completed/superseded execution records, including the entries moved out of this index on 2026-12-04.
- [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md) — Deployment and release history; the current deployment status is at the top.
- [Router 自主任务管理：实施任务与验收](../superpowers/plans/2026-12-10-router-autonomous-task-management.md) — Plan 2026-12-10，Scope: G-XI / G-XJ / G-XK / G-XM。已完成并合入 main（`1f72ca19` / `4b2a768d` / `3adaf985` / `731c6139`）；T1–T4 定向测试与 `check-upstream` 实跑通过。最终状态由用户人工确认完成；证据门保留 handoff 自述未验证的 `needs_you` 历史。完整执行记录见 `PLAN_HISTORY.md`。
- [Worker 本地工作流创作 + 主控持久化](../superpowers/plans/2026-12-07-worker-local-workflow-authoring.md) — Plan 2026-12-07，Scope: G-WJ / G-WK / G-WL。P1–P3 已完成并合入 main，三处缺陷修复测试通过；P4 非目标。完整执行记录见 `PLAN_HISTORY.md`。

## Plan rules

- Do not infer that a plan is active from its filename or an unchecked list inside it.
- Keep one active plan per coherent goal; link it here and state its status in this index.
- Record implementation results in the plan, then update this index in the same change.
- Historical documents may keep old measurements when clearly labeled as historical evidence.
