# Plans index

This is the only index for execution plans. A plan is active only when listed under
**Active** below. Completed/superseded execution records live in
[PLAN_HISTORY.md](PLAN_HISTORY.md) and are not instructions to resume their old
TODOs or baselines.

> 历史部署 / 发布记录在 [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md)，当前部署状态见其顶部。

## Active

> Active 状态只以本节为准；2026-12-04 已把实现提交进入发布 tag 的条目移入
> [PLAN_HISTORY.md](PLAN_HISTORY.md)。

- [任务面板：系统行左对齐、去掉空占位、Router 先回复再交付](../superpowers/plans/2026-12-04-router-opening-say-and-system-alignment.md) — Plan 2026-12-04，Scope: G-VL。用户要求：① 系统事件不再居中；② 不显示「正在回复中」占位，没有正文就不渲染；③ Router 派发前先用一句话说明目标与去向。前端把手系统行并入 Agent 左对齐骨架、空 pending/running 行直接不渲染；后端新增开场白规则，`isOpeningSay` 保留派发轮首条 say，顺序归一保证 say 先于执行动作。定向 Go/前端测试通过；未 push、未部署、未重启。

- [前端壳缓存失效与手动强刷](../superpowers/plans/2026-12-03-shell-cache-invalidation.md) — Plan 2026-12-03，Scope: G-VK。用户选定「先彻底清缓存再看一眼」：只读排查确认 `SHELL_CACHE` 随构建戳变化、HTML/SW 已 no-cache、无需 `Service-Worker-Allowed`；真正缺口是 manifest 无缓存头且被当 `text/plain`、原生壳不注册 SW 且长驻页面不会自行重载。修复：manifest 改 `application/manifest+json` + no-cache；构建戳注入 HTML meta 并新增 `GET /api/app/shell-version`（no-store）；页面回前台/联网/每 10 分钟比对后一次性 reload；关于页加 bundle 名与「强制刷新界面」（注销 SW、清 `mindfs-*` 缓存）。前端 typecheck/build/24 条测试与定向 Go 测试通过；未 push、未部署、未重启。

- [移动端设置页与 Agent 配置排版修复](../superpowers/plans/2026-12-03-mobile-ui-polish.md) — Plan 2026-12-03，Scope: G-UZ。安卓真机三个问题：设置页标题顶进状态栏（改 `max(var(--mindfs-safe-area-*), env(...))`）、九个分区横向滚动（改三列网格）、Agent 分区永远「暂无 Agent 配置」（设置页自行拉目录并去重标题）。另修 Agent 配置浮层的排版：保持原地锚定在文件树 header 下（用户明确不要全屏/居中），供应商行允许换行，单按钮行占满整行、标签与按钮垂直居中。未 push、未部署、未重启。

- [边缘端节点表：主控置顶 · 统一重复的 pc 行 · 顺序与颜色跨端持久 · Windows 客户端图标](2026-11-26-edge-node-table-and-icon.md) — Plan 2026-11-26，Scope: G-SA / G-SB。用户四条诉求：① 主控 `home` 固定在「管理节点」首行；② 两条同名 `pc` 无法区分，裁定统一成一条、沿用旧直连网址 `/mindfs-win`（边缘已取代旧 pc）；③ 顺序与颜色在 PC 端与边缘端一致，用户改动跨端持久；④ Windows 边缘客户端把图标打进产物并确认生效。只读取证：前端 `normalizeAndDedup` 在共享表里找不到本机时**前插**合成 self 行（id `pc`），而共享的 `pc` 行是随机 uuid、没有 `instanceId`，两条并存且把主控挤到第二；该合成行随整表 PUT 回主控时被 `NameConflicts` 拒掉，所以边缘端改名/改色/学到的 `instanceId` 全部静默失败——这是「不跨端同步」的直接原因；顺序本身也没有持久字段。修法：合成行带 `instanceId`、改为追加、按 instance 与共享行合并（保留 id/URL/颜色），self 判定改 connection-aware（路由 self 走设备本地基址），合成行只在空表时写回；服务端新增 `NodeConnection.Order`，`List()` 稳定排序（0 排后），GET/PUT 都把 `h.NodeID` 行钉到首位，PUT 按数组下标赋 `Order=i+1`；面板上移/下移、首行固定；颜色随同一张表恢复读写。图标：由 `pwa-512.png` 生成多尺寸 `cli/cmd/assets/app.ico`，`rsrc` 生成 amd64/arm64 `.syso` 由 Go 自动链接进 exe，NSIS 经 `-DAPP_ICON` 定义 `MUI_ICON`/`MUI_UNICON`；已用 PE 资源解析确认 exe 与 setup-stub 含 `RT_ICON`/`RT_GROUP_ICON`。**未 push、未部署、未重启任何节点。**

- [导入项目时在路径浏览里新建文件夹](../superpowers/plans/2026-11-25-project-add-new-folder.md) — Plan 2026-11-25，Scope: G-RD。用户「导入项目时添加新建文件夹按钮，现在只能导入已经存在的文件夹，用起来实在不方便」。新增数据面端点 `POST /api/local_dirs`（`{path,name}` → 201 + 新路径；同名 409 / 父目录不存在 404 / 非法名称 400 / 无权限 403），只建目录不注册项目——复用 `/api/file` 要已注册 root、复用 `/api/dirs` 会顺带注册，两者都不合语义。前端 `LocalPanel` 面包屑行尾加「新建文件夹」图标按钮（仅导入弹窗传入 handler；会话改目录的 bare 复用不显示），经 `useProjectDirectoryBrowser.handleLocalDirCreate`：`promptDialog` 取名 → POST（打当前节点）→ 「加入本地目录」模式把新目录插进列表并选中交给「添加」，空白项目 / GitHub / worktree 模式直接进入新目录让「放置于此目录」落在它上面。i18n 3 键双语。后端 5 + 3 条用例、前端接线守卫 1 条，全量 Go 与前端门禁绿。

- [hasee 边控端：状态可查 · 安装器快捷方式 · 局域网可达 · 自动切换 · 升级](../superpowers/plans/2026-11-24-hasee-edge-controller-five-items.md) — Plan 2026-11-24，Scope: G-QV / G-QW（P0/P1 完成，P2–P4 未动工），完整执行记录见 `PLAN_HISTORY.md`。

- [Scope 组号治理：脚本申请、门禁拦截、撞号裁决](../superpowers/plans/2026-11-23-scope-id-allocation.md)

- [Agent settings unified](agent-settings-unified.md)

- [HTML preview runtime upgrade](html-preview-runtime-upgrade.md)

## History

- [PLAN_HISTORY.md](PLAN_HISTORY.md) — Completed/superseded execution records, including the entries moved out of this index on 2026-12-04.
- [DEPLOY_HISTORY.md](DEPLOY_HISTORY.md) — Deployment and release history; the current deployment status is at the top.

## Plan rules

- Do not infer that a plan is active from its filename or an unchecked list inside it.
- Keep one active plan per coherent goal; link it here and state its status in this index.
- Record implementation results in the plan, then update this index in the same change.
- Historical documents may keep old measurements when clearly labeled as historical evidence.
