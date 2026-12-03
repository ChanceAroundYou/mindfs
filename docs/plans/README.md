# Plans index

> Scope IDs: G-VJ（claimed 2026-12-03T11:19Z）

This is the only index for execution plans. A plan is active only when listed under
**Active** below. Historical plans retain their execution notes and are not instructions
to resume their old TODOs or baselines.

> 历史部署 / 发布记录已搬到 [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md)，按需读取；本文件只保留执行计划索引与规则。

> Active 条目的完整执行记录与 Completed 表已搬到 [PLAN_HISTORY.md](PLAN_HISTORY.md)，按需读取；本文件只保留可执行的 Active 链接与规则。

## Active

- [任务面板：系统行左对齐、去掉空占位、Router 先回复再交付](../superpowers/plans/2026-12-04-router-opening-say-and-system-alignment.md) — Plan 2026-12-04，Scope: G-VL。用户要求：① 系统事件不再居中；② 不显示「正在回复中」占位，没有正文就不渲染；③ Router 派发前先用一句话说明目标与去向。前端把手系统行并入 Agent 左对齐骨架、空 pending/running 行直接不渲染；后端新增开场白规则，`isOpeningSay` 保留派发轮首条 say，顺序归一保证 say 先于执行动作。定向 Go/前端测试通过；未 push、未部署、未重启。

- [前端壳缓存失效与手动强刷](../superpowers/plans/2026-12-03-shell-cache-invalidation.md) — Plan 2026-12-03，Scope: G-VK。用户选定「先彻底清缓存再看一眼」：只读排查确认 `SHELL_CACHE` 随构建戳变化、HTML/SW 已 no-cache、无需 `Service-Worker-Allowed`；真正缺口是 manifest 无缓存头且被当 `text/plain`、原生壳不注册 SW 且长驻页面不会自行重载。修复：manifest 改 `application/manifest+json` + no-cache；构建戳注入 HTML meta 并新增 `GET /api/app/shell-version`（no-store）；页面回前台/联网/每 10 分钟比对后一次性 reload；关于页加 bundle 名与「强制刷新界面」（注销 SW、清 `mindfs-*` 缓存）。前端 typecheck/build/24 条测试与定向 Go 测试通过；未 push、未部署、未重启。

- [移动端设置页与 Agent 配置排版修复](../superpowers/plans/2026-12-03-mobile-ui-polish.md) — Plan 2026-12-03，Scope: G-UZ。安卓真机三个问题：设置页标题顶进状态栏（改 `max(var(--mindfs-safe-area-*), env(...))`）、九个分区横向滚动（改三列网格）、Agent 分区永远「暂无 Agent 配置」（设置页自行拉目录并去重标题）。另修 Agent 配置浮层的排版：保持原地锚定在文件树 header 下（用户明确不要全屏/居中），供应商行允许换行，单按钮行占满整行、标签与按钮垂直居中。未 push、未部署、未重启。

- [Dynamic Workflow Run / Step 轨迹](../superpowers/plans/2026-11-29-dynamic-workflow-run-trajectory.md) — Plan 2026-11-29，Scope: G-UJ（原 G-TB，2026-12-02 合 main 撞号后改号；Task 11 定制登记改用 G-UC），**实现完成（Task 0–11），串行全量门禁绿；未 push、未部署、未重启**。Task 8–10（Tool/File/HumanGate/Reply Step、Connector 能力冻结、Team 权限）与 Task 11 成功 Run 参数化保存已由独立审查验收；完整记录、提交与验收输出见 `PLAN_HISTORY.md`。

- [edge 端 relay / direct 两路径重复渲染 project 组](../superpowers/plans/2026-11-30-edge-relay-direct-dedup.md) — Plan 2026-11-30，Scope: G-TZ。pc 边控端左栏把同一项目画两遍：同一台 edge 的直连行与 relay 行各拉一份 `/api/sessions?multi_root=1`，直连接口只返回一个组；前端身份探测失败一次就永久放弃，直连行拿不到 `instanceId` 无法与 relay 行合并，会话组去重键又只看 `_nodeId::rootId`。修法：探测失败按冷却期在节点表变化时重试；会话组去重优先用托管根 `root_path` 作物理身份，缺路径时退回原键，跨节点同名项目仍各留一份。未部署、未推送、未重启。

- [pc 节点 Claude Code 安装探测失效](../superpowers/plans/2026-11-30-pc-claude-code-detection.md) — Plan 2026-11-30，Scope: G-TV。pc 上 claude.exe 已安装却从 agent 列表消失：S4U 计划任务只继承系统 PATH，官方安装器只写 HKCU PATH；配置 finalize 在 Windows 上把默认命令指向 `%USERPROFILE%\.local\bin\claude.exe`。未部署、未推送、未重启。

- [通知一致性](../superpowers/plans/2026-11-30-notification-consistency.md)

- [会话视图加载修复](2026-11-29-session-view-loading-repair.md) — Plan 2026-11-29：深链保留 node、同步刷新尾部窗口、空轮次占位。验收见[验收文档](2026-11-29-session-view-loading-repair-acceptance.md)。未推送/部署/重启。

- [会话上翻顶部死锁修复](2026-11-30-session-upscroll-top-deadlock.md) — Scope: G-TF。锚点提前捕获 + 顶部意图入口。

- [子会话树收展与整行选中](../superpowers/plans/2026-11-29-session-child-tree-toggle-and-row-highlight.md) — Plan 2026-11-29，Scope: G-SP。默认全收；删掉 selected/running 祖先链、load-more 等其它收展入口；按钮移到灯/时间左侧，单右/单下/双下三态循环（子会话 ≤3 条时单下即全部，再点收起）；选中会话整行高亮对齐任务组。本机前端已安装，未推送、未重启。

- [会话尾部重构：轮次控件行 · 常驻状态条](../superpowers/plans/2026-11-28-session-tail-controls-and-status-bar.md) — Plan 2026-11-28，Scope: G-SK，任务 #137。用户报底部控件/统计仍时有时无、重复、运行中闪现；复现出三个确定性根因：①会话级 `context_window` 补丁只改最后一个条目，拆散同一轮的 `TurnMeta` 对象 → 两条控件行；②≥5 张同类工具卡分组时丢掉 `turnMeta` → 以工具卡收尾的轮次没有控件行，且可跨轮合并；③控件可见性依赖客户端 `isStreaming`（5 秒 pending 轮询翻转）→ 已结束轮次也跟着闪。另有空轮次合成 `turn_meta` 假行、每轮重复渲染模型/用量。重构：`TurnMeta` 增加 `turnKey` 与 `completed`（`seq > 0` = 服务端已持久化），工具分组按身份合并并携带身份；控件位置由纯函数 `collectCompletedTurnEndIndices` 唯一决定，只显示复制/fork/完成时间；模型/上下文/缓存移到底部常驻 `SessionViewerStatusBar`（等待指示器之后、关联文件之前），每个字段各取最近一次有值的 exchange、会话级兜底、缺失隐藏。删除 `applySessionContextWindow`、`isAssistantFlowEnd`、`turn_meta` 假行与会话级窗口入参。全量 Web 门禁绿（1075 条），待 `build-web` / `check-upstream`；本机重启仍由用户执行，未 push / 未部署。

- [提问卡可见性：看板即时刷新 · 等待/已答复/已关闭状态一致](../superpowers/plans/2026-11-27-ask-card-freshness-and-states.md) — Plan 2026-11-27，Scope: G-SD。重启后仍有 ask 延迟的取证结论：动作已不再被拒（12+ 条 decision 全 applied），但看板卡片只认 `task.updated` 而 Router ask 只广播 `task.activity.*`，等待徽标要等下一次无关事件；worker ask 在回合结束收口时又只收卡、不清 `aux_flags.ask_user_waiting`。修法：提问的出现/作答/收口三处各推一次任务卡刷新，收口同时清 aux 标志；前端把 waiting/answered/closed 三态做成统一胶囊与配色，已答复显示答案摘要、已关闭显示收口原因。

- [发布 v0.5.6：NSIS payload 绝对路径](../superpowers/plans/2026-11-27-release-v056-nsis-payload.md) — Scope: G-SC。`make release` 在 NSIS 步报 `no files found`：相对 `dist/nsis-payload\*.*` 在 Linux makensis 上匹配为空（最小 .nsi 复现：相对失败、绝对成功）。构建脚本先把 DIST_DIR 转成绝对路径再传给 -DPAYLOAD；定向测试钉住该契约。

- [边缘端节点表：主控置顶 · 统一重复的 pc 行 · 顺序与颜色跨端持久 · Windows 客户端图标](2026-11-26-edge-node-table-and-icon.md) — Plan 2026-11-26，Scope: G-SA / G-SB。用户四条诉求：① 主控 `home` 固定在「管理节点」首行；② 两条同名 `pc` 无法区分，裁定统一成一条、沿用旧直连网址 `/mindfs-win`（边缘已取代旧 pc）；③ 顺序与颜色在 PC 端与边缘端一致，用户改动跨端持久；④ Windows 边缘客户端把图标打进产物并确认生效。只读取证：前端 `normalizeAndDedup` 在共享表里找不到本机时**前插**合成 self 行（id `pc`），而共享的 `pc` 行是随机 uuid、没有 `instanceId`，两条并存且把主控挤到第二；该合成行随整表 PUT 回主控时被 `NameConflicts` 拒掉，所以边缘端改名/改色/学到的 `instanceId` 全部静默失败——这是「不跨端同步」的直接原因；顺序本身也没有持久字段。修法：合成行带 `instanceId`、改为追加、按 instance 与共享行合并（保留 id/URL/颜色），self 判定改 connection-aware（路由 self 走设备本地基址），合成行只在空表时写回；服务端新增 `NodeConnection.Order`，`List()` 稳定排序（0 排后），GET/PUT 都把 `h.NodeID` 行钉到首位，PUT 按数组下标赋 `Order=i+1`；面板上移/下移、首行固定；颜色随同一张表恢复读写。图标：由 `pwa-512.png` 生成多尺寸 `cli/cmd/assets/app.ico`，`rsrc` 生成 amd64/arm64 `.syso` 由 Go 自动链接进 exe，NSIS 经 `-DAPP_ICON` 定义 `MUI_ICON`/`MUI_UNICON`；已用 PE 资源解析确认 exe 与 setup-stub 含 `RT_ICON`/`RT_GROUP_ICON`。**未 push、未部署、未重启任何节点。**

- [Codex 思考块按真实发生时间定位](../superpowers/plans/2026-11-26-codex-reasoning-block-order.md) — Plan 2026-11-26，Scope: G-RZ。用户报「Codex 回合末尾经常出现一个异常大的思考块」。只读取证（rollout + aux + blocks 三方对账）确认模型先思考后回答，落库把思考锚到了 flush 时刻的正文行数（实测 line=93/93，text pos=0 / reasoning pos=1）。修法：Codex reasoning 的 `item.started`/`item.updated` 先发 `Start` 时序信号，usecase 在到达时记录真实行号，summary 稍后到达沿用该锚点；没有提前信号、确实发生在正文之后的思考仍排在后面。**未 push、未部署、未重启任何节点。**

- [Hermes 会话：回合边界后的续跑落盘 · 卡住回合的空闲看门狗](../superpowers/plans/2026-11-25-hermes-turn-tail-and-turn-hang.md) — Plan 2026-11-25，Scope: G-RU / G-RV。用户报「正在运行的 hermes 对话」三件事（工具调用堆在正文后面、已完成仍显示运行中、配置里一堆没配过的 Google 模型）。只读取证（会话 `1795570207-89e3aba017b9` 块流 + aux + Hermes 转录三方对账）定性为两个缺陷：①ACP `Prompt` 在人类那一轮结束时返回，之后的自发续跑仍走同一个 OnUpdate，但落盘只在返回处做一次 —— 迟到的工具卡与正文只进 provisional（step=-1，读取侧丢弃），实测 seq 39 丢 26 个工具卡与两段正文、seq 35 丢 13 个工具，幸存的正文被压成一个块贴在最后；原来的补救（转录补录）又把一段续跑拆成 25 条空助手气泡（seq 50–73）。修法是把落盘改成可追加：首轮之后装 `turnTailWriter`，按游标把增量编译成块顺延 pos 追加，已落盘的工具卡在原 pos 上 revision+1 覆盖状态；有 tail writer 时不再标记转录补录。②`session/prompt` 与 `sessionMessageContext()` 都没有死线，卡住的回合让「运行中」永久亮（实测 `/compact` 那一轮 11 分钟无更新）—— 新增空闲看门狗（30 分钟无 OnUpdate 即取消回合 ctx，SDK 会在 ctx 分支给 agent 发 cancel），走既有取消收尾路径熄灭 pending。第三条（Google 模型与默认上下文）落在 `~/.hermes/config.yaml`：`model_catalog.excluded_providers: [gemini]` 把 21 条 gemini 从模型目录剔除，`model.default` 与 `custom_providers.llmux.model` 统一为实际在用的 `local` 并声明 `context_length: 1000000`（原来默认 `ag`/512000 与实跑 `local` 不一致）。新进程验证：目录 3→2 个 provider、gemini 0 条、默认 `local`；运行中的 ACP 进程仍持旧目录，待其下次重启生效。
- [任务卡补齐 Router 提问标记与分级提醒](../superpowers/plans/2026-11-25-task-card-router-marks.md) — Plan 2026-11-25，Scope: G-RW（原 G-RT 与较早登记的跨节点修复撞号，后来者按约定让号）。用户要求：① Router 自行派发的 ask（不是会话 worker 透传的 ask）在卡片上新增标记，且与 worker ask 不混淆、不重复；② 刚加 severity 的 info/warning/error 提醒也显示在卡片上，沿用现有提醒样式并区分级别。实现：`Task` 新增派生字段 `router_ask`（只认 `session_key=''` 的 `waiting_user` 提问卡，worker ask 仍走 `aux_flags.ask_user_waiting`）与 `latest_attention`（最新一条非 hidden 的 attention，severity 原样透传），由 `TaskStore` 批量 attach，`/api/tasks/overview` 投影同步补齐；前端新增 `routerAskModel` + 独立红色问号图标与文案（与会话 ask 同色，靠形状区分），卡片正文下复用「提醒」类型胶囊和 `attentionSeverityColor` 着色，两行截断。Go 13 条/Web 3 条定向断言；未 push、未部署、未重启任何节点。
- [Windows 边缘端安装体验重构：NSIS 安装器 · WebView2 套壳 · 自更新 · 去 local](2026-11-25-windows-edge-shell.md) — Plan 2026-11-25，Scope: G-RN / G-RO / G-RP / G-RQ / G-RR。用户已拍板方案并授权「不要重复已经定好的方案讨论」直接实现：NSIS 标准向导 + `/S` 静默、应用和功能里的卸载（数据删除单独一页）、WebView2 套壳窗口（起服务 → 健康等待 → 原生窗口，标题/托盘 = 节点名）、复用签名清单下载 `setup.exe` 后 `/S` 升级（失败不破坏当前版本）、每台机器自报身份取代伪节点 `local`、删除 11 步首开向导。**P0 已结论**：`makensis` 3.10 可免 root 使用，`github.com/jchv/go-webview2` 无 CGO 可交叉编译，无需回退 DLL 封装。**P1 已上线本地**（G-RN）：`/api/node-info` 自报 id/name（主控 home/主控，边缘取 instance_id + 安装写入的节点名），前端 `isSelfNode()` 取代全部 `local` 比较，旧作用域键逐段迁移，节点名查重收口到 `POST /api/nodes/validate-name`。**P2 已完成**（G-RO）：五个向导文件、29 条 `onboarding.*` 文案与全部 `data-onboarding` 锚点删除，e2e 输入框/发送键改用 `data-composer-input` / `data-composer-send`。**P3 代码完成（G-RP，`3f2bfced`）**：单 exe 三入口、WebView2 套壳（单实例/窗口位置/等待与错误页）、托盘搬到登录会话（6 项菜单）、健康断开→恢复自动重载，Linux 门禁绿 + Windows 交叉编译通过。**P4 代码完成（G-RQ，`e48f7fcf`）**：NSIS 标准向导 + 卸载器 + 安装时设置节点名 + 服务/更新任务一起注册，结构单测 13 条，makensis 实编译通过。**P5 代码完成（G-RR，`6a362670`）**：安装版自动更新改走 `-setup.exe` + 旁路任务 `mindfs-update`（服务自己起的子进程会随任务实例结束被终结）。真机安装/卸载/升降级与清理 pc/hasee 旧安装按用户要求放到代码完成后的单独一轮，删除前列路径清单逐项确认。**未 push、未部署、未重启任何节点。**

- [Router 总结可信化与回合输出收口](../superpowers/plans/2026-11-24-router-summary-fidelity-and-turn-output.md) — Plan 2026-11-24，Scope: G-RI / G-RJ / G-RK。用户裁定「整套采纳报告 §5 的 S1–S8」、拆三次本地提交。起点是只读诊断：近期任务的 worker 汇报与 Router 总结对不上，卡片上留下被机械截断的半句话、重复的「没有变化」、整轮被拒后用户侧零可见变化。**S1+S2 已实现（G-RI）**：`ask_user` 可与一个 `say` 同轮并归一到 say 在前（线上 5 条 `ask_user must be the only action` 全来自这一处）；校验失败时仍把纯文本 say 按 summary 应用 + 写 `route-rejected:<decision>:<seq>` 可见说明，判据是触发类而非留言 ID（运行期事件决策同样带 `user_activity_id`，按 ID 判空会漏掉生产主路径）。**S3–S6 已实现（G-RJ）**：截断按结构边界（全角句末直接算、ASCII 标点须后随空白，`192.168.1.15:2222` 不再被切在点号处）且上限 600→1000，结构化块不切一半；结算总结只在「零工具 + 系统发起 + 未作答 + 与卡片摘要三元组 Jaccard > 0.6」四条同时成立时降级成 progress；巡检类回合的重复汇报按 `触发类+任务状态+归一化正文` 指纹 30 分钟内只留第一条可见（落库标 hidden），并放行巡检回合的 `router_silent`（否则「零变化就沉默」会被拒成一条更吵的说明）；事件摘录改头 500 + 尾 500、中段保留要点行并写明省略字数。**S7+S8 已实现（G-RK）**：规则 18 改成固定四个标签行（结论 / 证据 / 没做或未验证 / 下一步），标签内允许列表与行内代码、禁表格、硬上限 800 字，规则 15 的「不要套固定模板」补例外；卡片摘要改走新纯函数 `summaryPlainText`（与通知侧 `stripMarkdown` 同语义、保留换行），正文与 title 同源，存量带 Markdown 的摘要不用改库。**S1–S8 全部落地；只本地提交（`a48411ae` / `564a9d7c` / 本文记录的第三个提交），未 push、未部署、未重启。**

- [边控端反向接入（Edge Relay Tunnel）：主控 /relay/<edge-name>/ 承载边缘 HTTP 面](../superpowers/plans/2026-11-25-edge-relay-tunnel.md) — Plan 2026-11-25，Scope: G-RF / G-RG / G-RE。用户要求：没有公网域名/端口的边缘控制端（hasee 在办公室）主动拨入主控（home，外网可达），由主控在 `/mindfs/relay/<edge-name>` 下反向承载它的 HTTP 面，其他设备自动从主控同步到这个地址；三条裁定：①relay 不加鉴权、完全跟随主控暴露面（原话「不加 完全按主控」）；②名字由主控分配并唯一落库；③边缘自建直连域名是它自己的事，不把复杂度带进 MindFS。实现：边缘拨 WS 长连接（强制 https，复用 HMAC 同步签名），主控 `RelayHub` 按名借连接、`/relay/<name>/` 经 `ReverseProxy` 送到边缘；名字 `AssignRelayName`（唯一/幂等/旧库补 `edges.relay_name` 列）；`wsConn` 把 WS 消息流包成 `net.Conn`；错误码 404/403/503/502 语义分明；路径穿越全拒。账户对齐（G-RG）：经 relay 的请求带主控账户，边缘在线采纳 `users` 域副本到权威存储（与离线 Handover 共用 `applyReplicaDomain`，`@primary` 排在账户之后，`SetPrimary` 幂等）。前端（G-RE）：`/relay/<name>/` 判为跨机器，按用户名而非本机账户 id 发请求。测试 8 个文件 / 全部通过 + 各自变异验证；全量 Go 测试、`tsc -b`、980 条 web 测试全绿；`check-upstream` 407 组全过。**未 push、未部署、未重启任何节点**；隔离端到端（两个 `XDG_CONFIG_HOME` 实例）与 hasee 配置待单独授权。
- [导入项目时在路径浏览里新建文件夹](../superpowers/plans/2026-11-25-project-add-new-folder.md) — Plan 2026-11-25，Scope: G-RD。用户「导入项目时添加新建文件夹按钮，现在只能导入已经存在的文件夹，用起来实在不方便」。新增数据面端点 `POST /api/local_dirs`（`{path,name}` → 201 + 新路径；同名 409 / 父目录不存在 404 / 非法名称 400 / 无权限 403），只建目录不注册项目——复用 `/api/file` 要已注册 root、复用 `/api/dirs` 会顺带注册，两者都不合语义。前端 `LocalPanel` 面包屑行尾加「新建文件夹」图标按钮（仅导入弹窗传入 handler；会话改目录的 bare 复用不显示），经 `useProjectDirectoryBrowser.handleLocalDirCreate`：`promptDialog` 取名 → POST（打当前节点）→ 「加入本地目录」模式把新目录插进列表并选中交给「添加」，空白项目 / GitHub / worktree 模式直接进入新目录让「放置于此目录」落在它上面。i18n 3 键双语。后端 5 + 3 条用例、前端接线守卫 1 条，全量 Go 与前端门禁绿。
- [worktree-finish / session-compress 吸收为 MindFS 产品能力](../superpowers/plans/2026-11-24-worktree-finish-and-session-maintenance.md) — Plan 2026-11-24，Scope: G-RC。已实现、门禁绿，完整执行记录见 `PLAN_HISTORY.md`。
- [codex 手动 `/compact` 不再误报流意外结束](../superpowers/plans/2026-11-24-codex-compact-stream-end.md) — Plan 2026-11-24，Scope: G-RB。隔离实例 codex A/B 已验，完整执行记录见 `PLAN_HISTORY.md`。
- [Web Push 只在页面还开着时投递（关闭页面后不再弹桌面通知）](../superpowers/plans/2026-11-24-web-push-presence-close-page.md) — Plan 2026-11-24，Scope: G-RA / G-SE。已合入 main 并随 `v0.5.5-1600` 部署，完整执行记录见 `PLAN_HISTORY.md`。
- [hasee 边控端：状态可查 · 安装器快捷方式 · 局域网可达 · 自动切换 · 升级](../superpowers/plans/2026-11-24-hasee-edge-controller-five-items.md) — Plan 2026-11-24，Scope: G-QV / G-QW（P0/P1 完成，P2–P4 未动工），完整执行记录见 `PLAN_HISTORY.md`。
- [指令注入预算根除：AGENTS.md / plans 索引瘦身 + 口径校准](../superpowers/plans/2026-11-24-instruction-budget-eradication.md)
- [上下文溢出压缩成功后自动重发（复用原回合，有界一次）](../superpowers/plans/2026-11-24-overflow-compact-auto-resend.md) — Plan 2026-11-24，用户裁定「不同意改成 1m、默认用 200k、请走 B」：保留 200k 默认窗口，压缩成功后由系统自动重发那条被 `Prompt is too long` 打断的消息，删掉「已开始压缩，完成后请重新发送」的首次失败体验。**已实现、门禁绿；2026-11-24 随四端 `v0.5.5-1400-25-g74ceff29` 部署并随 `v0.5.5-1500` 发布，本机待用户重启。** 设计：待办状态放在 `HygieneTracker`（`OverflowResumeSpec` 保存失败回合的完整输入 + 原回合身份）；`ensureOverflowCompact` 在判定终端溢出后登记；压缩成功收口 `finishHygieneCompact` 经 `consumeOverflowResume` 交给可选能力 `SessionOverflowResumeRunner`，api 层 `ResumeSessionOverflowTurn` 走 WS 队列异步重发（同步等待会撞会话发送锁死锁）。重发复用原 user 行（`ReuseUserTurn` + OnStart `SetSessionPendingReply`），界面上只有一条消息。五道闸门：重发回合不再排压缩/不再登记、压缩失败丢弃、会话忙丢弃、队列已有用户消息丢弃、用户新回合作废待办。定向测试 `go test -count=1 ./server/internal/api/usecase/ ./server/internal/api/` 全绿；11 处变异各自因断言失败打红后还原。已 push、已随四端部署并发布 `v0.5.5-1500`；`Prompt is too long` 是否在真实长会话上闭环仍需本机重启后取真实窗口。Scope: G-QT。
- [溢出压缩被用户重试打断：自动重发闭环修复](../superpowers/plans/2026-11-24-overflow-compact-resume-interrupted.md) — Plan 2026-11-24，Scope: G-QU。承 G-QT 本机重启后的真实失败：CLI 在 191 ms 内以 `blocking_limit` 本地拒发（`input_tokens=0`，代理没有对应请求），G-QT 正确登记重发并排 `/compact`，但旧文案「完成后请重新发送」促使用户点停止再发，`session.cancel` 把压缩回合 abort，`finishHygieneCompact` 记失败并清掉重发待办；harness 后来报成功也没人重发，胶囊还残留「压缩没生效」。三处修复：已排压缩的文案改为「完成后会自动重发，无需手动发送」（保留 `blocking_limit` 机器判据）；pinned 用户取消在压缩 pending 时拒绝并说明原因（内部无 pinned 目标的取消不受影响）；压缩成功清掉旧 `compact_error`。三条 RED→GREEN，三处变异各自因断言失败打红；全量 Go 与前端门禁实跑全绿。**未 push、未部署、未重启任何节点**：本机运行进程已由用户重启到 `v0.5.5-1400-25-g74ceff29`，本修复上线后仍需在真实长会话复验。
- [工作流会话活跃判定 · 显式 Run 启动事件 · 回合结算的 Run 证据](../superpowers/plans/2026-11-24-workflow-session-liveness-and-turn-evidence.md)
- [移动端工作流两级弹层避让](../superpowers/plans/2026-11-24-workflow-selector-mobile-placement.md)
- [Router 巡检回合放行 notify_user / escalate](../superpowers/plans/2026-11-24-router-inspection-supervision-apply.md)
- [过期任务提示与 root 错误可诊断性修复](../superpowers/plans/2026-11-24-stale-task-prompt-and-root-error.md)
- [边控端（Edge Controller）：握手 · 安装包 · 自更新](../superpowers/plans/2026-11-23-edge-controller-handshake-and-installer.md)
- [Router OOB 活跃判定 · 提问卡取代 · 巡检回合可见拒绝 · 摘要保留决策](../superpowers/plans/2026-11-23-router-oob-liveness-question-settle-and-summary.md)
- [Scope 组号治理：脚本申请、门禁拦截、撞号裁决](../superpowers/plans/2026-11-23-scope-id-allocation.md)
- [Router 回合可信化第三轮：巡检回话 · OOB 恢复 · 摘要与失败判定 · 块流读取](../superpowers/plans/2026-11-23-router-turn-trust-third-round.md)
- [配额挂起收口 · 飞书显式目标确认 · 跨 harness 一致性订正](../superpowers/plans/2026-11-22-intake-target-confirm-and-quota-hold.md)
- [Live compact 收尾：压缩竞态 · 计费口径 · 校准护栏 · 诊断字段](../superpowers/plans/2026-11-22-live-compact-compact-race-calibration-and-billing-metric.md)
- [会话流式记录 A+：未收尾回合的 provisional 块流与中断恢复](2026-11-22-session-stream-provisional-blocks.md)
- [Router 收尾可信化：每轮可读总结 · 任务级巡检 · 跟进会话](../superpowers/plans/2026-11-22-router-turn-settlement-supervision-and-session-follow.md)
- [超长会话提示：久 × 大 三档 + N 轮后自动触发 harness 压缩](../superpowers/plans/2026-11-21-session-hygiene-long-session-hint.md)
- [离线优先的本地控制面（Edge Control Replica）](../superpowers/plans/2026-11-21-offline-first-local-control-plane.md)
- [Super agent 升级：节点级管理员 + 自设计工作流](../superpowers/plans/2026-11-21-super-agent-node-admin.md)
- [飞书通道 M1：本机出口与点击](../superpowers/plans/2026-11-21-feishu-channel-m1-outbound.md)
- [飞书通道 M2 + M4：消息入口与主控中转](../superpowers/plans/2026-11-21-feishu-m2-intake-and-m4-relay.md)
- [Router 结算总结 + 提问卡位置 + 结算失败补偿](../superpowers/plans/2026-11-21-router-settle-summary-and-activity-order.md)
- [任务树 + 节点树：真建、真合、w2 → w1 → main](../superpowers/plans/2026-11-21-worktree-task-and-node-nesting.md)
- [证据门 + 自动补做](../superpowers/plans/2026-11-20-evidence-gated-autonomous-completion.md)
- [项目身份 = (节点, rootId)：不同节点的同名 / 同路径项目互不串](../superpowers/plans/2026-11-20-project-identity-across-nodes.md)
- [Router 主动监管 + 2026-11-20 复审五项修复](../superpowers/plans/2026-11-20-router-supervision-and-review-fixes.md)
- [Live Compact 通用内核 + Codex 适配器](../superpowers/plans/2026-11-20-live-compact-universal-fold-core.md)
- [任务侧输入框：@ 候选与粘贴截图（看齐会话输入框）](../superpowers/plans/2026-11-20-task-composer-mentions-and-pasted-images.md)
- [工作流节点间传递 {previous_output} + 节点级 Plan 模式 + 手机草稿抽屉](../superpowers/plans/2026-11-20-workflow-previous-output-and-mobile-drafts.md)
- [任务 #86 卡死：unknown 算已收尾 + 启动对账补投影 + Router 读会话](../superpowers/plans/2026-11-20-router-unknown-settled-and-read-session.md)
- [任务会话收拢：一轮 Run 一条会话 + 跨轮 Router 选 new/continue + 侧栏按任务分组](../superpowers/plans/2026-11-20-task-session-consolidation.md)
- [Router 回合失败不丢动作 + 超时可见 + brief 状态跟随投影](../superpowers/plans/2026-11-19-router-turn-timeout-salvage.md)
- [一轮失败不封板 + 终态任务可回到待审核](../superpowers/plans/2026-11-19-task-reopen-and-failed-round-review.md)
- [Router 收尾死锁：已结算的 Run 不再算「活动执行」](../superpowers/plans/2026-11-19-router-settled-run-livelock.md)
- [用户答复回填停住的 Agent 节点](../superpowers/plans/2026-11-19-answer-waiting-node.md)
- [Super agent R0/R1 工头执行计划](2026-11-18-super-agent-r0-r1.md)
- [任务审批收尾：末端 gate 禁定义、审批卡可读化、附言交给 Router](../superpowers/plans/2026-11-19-task-gate-and-reports-unfold.md)
- [MindFS 原生上下文活压缩（Live Compact）](../superpowers/plans/2026-11-18-mindfs-native-live-compact.md)
- [安卓后台回复提醒：常驻通知可点 + 近实时推送](../superpowers/plans/2026-11-18-android-background-push.md)
- [Task Router（任务工头）设计](2026-11-14-task-router-super-agent.md)
- [Workflow UI unification and template migration](../superpowers/plans/2026-11-11-workflow-ui-unification-and-template-migration.md)
- [Conversation-driven task implementation](../superpowers/plans/2026-11-12-conversation-driven-task-implementation.md)
- [Agent settings unified](agent-settings-unified.md)
- [Codex and MindFS configuration sync](../superpowers/plans/2026-11-09-codex-mindfs-bidirectional-sync.md)
- [Agent-first workflow authoring and reference-pattern migration](../superpowers/plans/2026-11-11-kanban-agent-first-workflow-authoring.md)
- [Kanban-first agent workflows — follow-up roadmap](../superpowers/plans/2026-11-10-kanban-workflow-runtime-roadmap.md)
- [Kanban-first agent workflows](../superpowers/plans/2026-11-09-kanban-agent-workflows.md)
- [HTML preview runtime upgrade](html-preview-runtime-upgrade.md)
- [Image zoom and file auto refresh](image-zoom-and-file-auto-refresh.md)
- [去上游化：抹掉 agent9 痕迹 + iPad 套壳](de-brand-and-ios-shell.md)

## Plan rules

- Do not infer that a plan is active from its filename or an unchecked list inside it.
- Keep one active plan per coherent goal; link it here and state its status in this index.
- Record implementation results in the plan, then update this index in the same change.
- Historical documents may keep old measurements when clearly labeled as historical evidence.
