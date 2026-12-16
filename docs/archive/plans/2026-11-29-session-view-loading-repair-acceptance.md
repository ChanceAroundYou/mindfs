# 会话视图加载修复验收文档

状态：本地门禁已执行（结果见 §4，2026-11-29）；A–F 线上/隔离运行验收未执行。对应 spec：[2026-11-29-session-view-loading-repair.md](2026-11-29-session-view-loading-repair.md)。本文只定义通过门槛；不授权部署、重启、推送或线上写入。

## 1. 基线事实（验收时不得重写）

| 项 | 基线值 |
|---|---|
| 现场会话 | `llm-deploy / 1795153550-b2ba5c5c4723`，节点 `721372d9-641e-4b05-b37c-04cee0101875`（wsl / `pc-wsl`） |
| 服务端交换数 | 172 |
| 块 / aux 行 | `.blocks.jsonl` 15,182 行（约 15 MB）；`.aux.jsonl` 3,544 行（约 5.7 MB） |
| 窗口大小 | `SESSION_WINDOW_SIZE = 8`；单轮 400-block 预算不变 |
| 已知空行 | seq 86（用户中断）、seq 172（06:33 后无助手输出），无 blocks |
| 旧故障现象 | 深链被改写成 `/?root=mindfs&view=chat`；冷缓存点同步后 DOM 仍 22 行；上翻可达 seq 2 |
| 旧请求特征 | 冷缓存 POST `…/api/sessions/<key>/sync?root=llm-deploy&user=xiaokubao`（无 `seq`）；热缓存可带 `seq=172` 返回空增量 |

## 2. 门禁矩阵

| ID | 命令 | 通过条件 |
|---|---|---|
| G0 | `cd web && npm test -- tests/session-deep-link-node-preserve.test.mjs tests/session-sync-window-refresh.test.mjs tests/session-empty-turn-placeholder.test.ts` | 三组定向测试 PASS |
| G1 | `cd web && npm test` | Vitest 全量 PASS，无 skipped 用例掩盖上述三组 |
| G2 | `cd web && npm run typecheck` | 退出码 0，无 error |
| G3 | `make test` | Go 全量测试 PASS |
| G4 | `make check-upstream` | 退出码 0；三组定制已登记在 `docs/upstream-customizations.yaml`，提交信息各带 `Scope: G-XX` |
| G5 | `cd web && npm run build` | 构建成功；bundle 中能找到 `session.emptyTurnNoContent` 文案与刷新事件标记 |
| G6 | 变异复验 | Task 1–3 各按 spec 的变异步骤临时改坏，对应测试必须红；恢复后绿，工作区无残留 |

G4 必须在三个代码提交之后执行：登记缺失时，提交前门禁本就测不到，提交后才变红。

## 3. 运行验收（只读 / 隔离）

生产实例全程只读：允许 GET 与浏览器 route stub；不向线上 POST sync、不发消息、不重启服务。同步链路的完整写入验收在隔离实例或本地 fixture 上做，复制静态资源时按 bundle 内容核对。

### A. 深链冷缓存

1. 清空目标站点的 localStorage 中 `mindfs-last-root-id` / `mindfs-last-root-node`，不删其它数据。
2. 打开 `?root=llm-deploy&node=721372d9-641e-4b05-b37c-04cee0101875&session=1795153550-b2ba5c5c4723&view=chat`，监听 `history.replaceState`、localStorage 写入与网络请求。
3. **PASS 条件：**
   - 地址栏始终保留 `root=llm-deploy`、`node=721372d9-…`、`session=1795153550-b2ba5c5c4723`；不出现 `/?root=mindfs&view=chat`。
   - 时间线 DOM 行数 > 0，最大可见 seq 为 172 附近的尾部窗口。
   - 窗口 / 会话 GET 带目标 `node`（或等价的会话节点路由证据），不是默认 home。
   - `GET …?latest=8` 只拉一次；没有整段历史从头重放。

### B. 冷缓存手动同步

1. 用尚未缓存该会话的浏览器打开现场会话；把 `POST …/sync` route stub 成含 172 条交换的完整 payload（不落到服务端）。
2. 在侧栏会话卡片菜单点「同步」。
3. **PASS 条件：**
   - POST 发生且无 `seq`（保持现有冷缓存语义）。
   - POST 成功后出现新的 `GET …?latest=8` 窗口请求，且带目标 `node`。
   - 尾部 DOM 更新到 payload 的最大 seq；无 `165→172` 之外的重复 seq；没有「一大堆空正文控件行」。
   - 同步失败/超时不触发窗口刷新。

### C. 热缓存手动同步（空增量）

1. 让会话缓存已有 max seq = 172；把 `sync` 回包 stub 成空增量或缺席新行。
2. 点「同步」。
3. **PASS 条件：**
   - 仍发一次 `GET …?latest=8`；DOM 无重复、无倒退。
   - 不把 `seq=172` 当成「只有 delta」而跳过刷新；这与旧行为不同。

### D. 上翻后再同步

1. 打开会话，上翻至少 3 页，确认已出现 `before_seq` 请求和更早的 seq。
2. 点「同步」（route stub 同 B）。
3. **PASS 条件：**
   - 已加载的旧页仍在 DOM；尾部更新到新 max seq。
   - 任一 `data-session-seq` 只出现一次；`buildTimelineItems` 输出的 id 不因前插改变。
   - 若用户停在底部，尾部自动贴底；若用户停在中段，视口位置不跳到顶部或底部。

### E. 空轮次可解释性

1. 翻到 seq 86 与 seq 172；在中英文界面各看一次。
2. **PASS 条件：**
   - 两条各有一个 `data-session-seq="86"` / `"172"` 的占位行，文案分别为「此轮没有可显示的正文」/ `This turn has no visible content`。
   - 占位行没有复制 / 编辑 / fork 按钮，不进入用户消息导航计数，不被当作用户正文摘要。
   - 占位 id 含 `s86` / `s172`；继续上翻后仍保持同一 id。
   - 没有伪造的消息正文，也没有把「用户中断」写成确定原因的文案。

### F. 历史完整性回归

1. 从尾部持续上翻到 `before_seq=8`，逐页记录 DOM 最小 seq 与请求参数。
2. **PASS 条件：**
   - 能到达 seq 2；172 条 exchange 的 seq 集合完整且无重复。
   - 空行 seq 86 / 172 计入总数但显示为占位行，不再“消失”。
   - 不得出现与基线不符的块数统计；块数仍以 15,182 行核对。

## 4. 结果记录

执行日期：2026-11-29。工作树：`worktree-session-view-loading-repair`。实现提交：`368d55d1` (G-ST)、`10c380ff` (G-SU)、`d4ec63f7` (G-SV)。

| ID | 结果 | 证据摘要 |
|---|---|---|
| G0 | PASS | `npm --prefix web test -- <三组定向测试>`：3 文件 / 10 用例全绿。 |
| G1 | PASS | `npm --prefix web test`：304 passed / 5 skipped files，1113 passed / 6 skipped tests。首次运行暴露两处断言锚点过窄（plans 索引 20,001 > 20,000；`preserveMainView` 正则不容 `urlNode`），修正后重跑绿。 |
| G2 | PASS | `npm --prefix web run typecheck` 退出码 0。 |
| G3 | PASS | `make test` 重跑绿；首次 `server/internal/kanban` 的 `TestRecoveryDelayedOldRunEventKeepsNewRun` 偶发红，单跑与全量重跑均通过，未改测试。 |
| G4 | PASS | `make check-upstream`：baseline `9ab95722` (upstream/main)，448 组覆盖 2913 个 delta 文件，全部通过。 |
| G5 | PASS | `npm --prefix web run build` 成功；`web/dist/assets/index-_xMwRa_M.js` sha256 `17631fb154f3dbe1dfac94376993c079096eadf113b69872d30ed8eda5a829ed`，内含「此轮没有可显示的正文」、`manual_sync`、`data-session-seq`。 |
| G6 | PASS | Task 1 删回退守卫 → 1 红；Task 2 删 emit / 只按 sessionKey 过滤 / 去 `keepOlder` → 三次均红；Task 3 去 `seq>0` / 改数组下标 id / 删渲染分支 → 三次均红；逐项恢复后绿。日志在计划工作区 `task*-mut*.log`。 |

A–F 线上/隔离运行验收：**未执行**。新 bundle 尚未安装到任何实例；线上验证涉及同步 POST 与部署，需单独授权后按本文第 3 节执行。当前结论仅限「代码完成并通过本地门禁」，不是「线上已修复」。

## 5. 上线边界

- 本地门禁与隔离验收全绿只代表代码完成；上线需要单独授权。
- 编译/安装由 Agent 执行；本机 `sudo systemctl restart mindfs` 仅用户执行；WSL / fn 的 user 单元按项目规则。
- 分发与发布走 `ship` / `apk-release` skill，不手搓 make/ssh 序列；未授权时不 push、不部署、不重启。
