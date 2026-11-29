# 会话视图加载修复 Implementation Plan

> 状态：提案，未标 Active；实现、部署、重启、推送均需另行授权。
> Scope IDs: G-XX（实现前执行 `go run ./scripts/scope-id claim docs/superpowers/plans/2026-11-29-session-view-loading-repair.md --count 3`，把返回的三个号写回此处；本文件不预占号）。
> Spec: 本文件。验收：[2026-11-29-session-view-loading-repair-acceptance.md](2026-11-29-session-view-loading-repair-acceptance.md)

**Goal:** 让 `?root=…&node=…&session=…&view=chat` 深链在冷缓存下稳定落到目标节点并打开目标会话；让手动同步的回包反映到当前尾部窗口；让已落盘但无正文的轮次以可解释的占位行出现，而不是看起来「内容丢了」。

**Architecture:** 改动只在前端。①初始化路径把 URL 里的 `node` 当成会话归属的一部分，地址栏更新不得丢掉它；last-root 回退不得在「URL 已明确给出 root+session」时抢跑。②同步成功后发一个带 `(rootId, sessionKey)` 身份的窗口刷新事件，窗口 hook 收到后重拉 `latest=8` 尾部并与已上翻的历史增量合并，不改服务端同步语义。③时间线构建把持久化的空用户行变成独立占位项，用 `s<seq>` 稳定身份渲染，不伪造正文。

**Tech Stack:** React 19 / TypeScript / Vite / Vitest；既有 `useSessionWindowing`、`sessionService`、时间线分片缓存与 i18n 字典。

## 背景与实测证据

目标现场：`https://home.xiaokubao.space/mindfs/?root=llm-deploy&node=721372d9-641e-4b05-b37c-04cee0101875&session=1795153550-b2ba5c5c4723&view=chat`。`721372d9-…` 是 wsl / `pc-wsl`，worker 基址 `https://pc.xiaokubao.space/mindfs`。

| 结论 | 实测证据 | 取证方法 |
|---|---|---|
| 服务端没有丢掉 172 条交换 | wsl 上 `.mindfs/sessions/1795153550-b2ba5c5c4723.jsonl` 172 行；`.blocks.jsonl` 15,182 行（约 15 MB）；`.aux.jsonl` 3,544 行（约 5.7 MB）；绑定行 `('1795153550-b2ba5c5c4723','claude','7727b1f7-…',172,'',0,0,0)` | ssh wsl 只读读文件；API 分页逐页拉取 |
| 前端能翻到最早一条 | 页面上翻 24 页，请求推进到 `before_seq=8`，DOM 最小 `seq=2`；累计可达 172 条 | Playwright 只读 + 网络监听 |
| 转录里「多出来的用户消息」不是漏掉的真人消息 | 底层 Claude 转录 50,623,856 字节 / 17,907 行，246 条有文本 user 条目；其中 84 条按时间戳与 MindFS 用户行对齐，其余是任务通知、Stop hook 反馈、压缩续接、skill 载入/重入与 goal 检查等系统注入 | 转录与 `.jsonl` 按时间戳对账 |
| 深链失败是初始化期 root/node 绑定被覆盖 | 运行时写入栈顺序：active node 设为 wsl → `replaceState` 丢掉 `node` → active node 回到 home → `Object.open_dir` 的 last-root 回退写入 `/?root=mindfs&view=chat`；预置正确的 localStorage root/node 仍复现，排除了单纯「陈旧绑定」假设 | 浏览器只读注入 `localStorage.setItem` / `history.replaceState` 栈 |
| 同步回包被窗口视图排除 | 冷缓存真实 UI 的 POST 是 `…/sync?root=llm-deploy&user=xiaokubao`，没有 `seq`；把该 POST 打桩成完整 172 条回包后，DOM 行数仍为 22→22 | Playwright route stub；不改服务端 |
| 热缓存的空增量不是主因但确实存在 | `web/src/services/session/sessionWindow.ts:48` 在 `windowedView` 且 `baseTruncated=false` 时用 `seq = getSessionMaxSeq(base)`，`syncExternalSession` 只在 `seq>0` 时带上它；缓存已有 max=172 时回包可以是空增量 | 源码 + 请求监听 |
| 无正文的持久行被时间线直接跳过 | seq 86 是用户中断，seq 172 在 06:33 后无助手输出；`web/src/hooks/sessionTimeline.ts:231-232` 对空白 `user` 行 `continue`，所以这些 seq 在界面上完全不可见 | `.jsonl` + `.blocks.jsonl` 对账 + 源码 |

## 现状机制

- `web/src/app/appPath.ts:73-103` 解析/构造 `URLState`，`node` 是一等字段。
- `web/src/app/useAppInit.ts:130-178` 用 `preferredRoot` 和 URL node 选根，随后调用 `handleSelectSessionRef.current(...)` 与 `replaceURLState`。
- `web/src/app/useSessionSelection.ts:62-120` 计算 `nextNode`，却在 `replaceURLState({root, file, session, cursor, pluginQuery})` 里不显式传 `node`；深链时序下会依赖已经变化的 `currentRootNodeIdRef`。
- `web/src/app/useManagedRoots.ts:388-408` 当前 root 不在新目录列表时回退到 `lastRoot`（`mindfs`），调用 `open_dir` 并改写 URL。URL 已明确指定 `session` 时这条回退不该抢跑。
- `web/src/components/session/useSessionWindowing.ts:116-166` 初始化只拉一次 `getSessionWindow({latest: SESSION_WINDOW_SIZE})`；之后没有同步触发的重拉。
- `web/src/components/session/SessionViewer.tsx:128-141` 有意把窗口下界以下的持久行排除在 `tailOverlay` 之外；这是为了避免同步回包把几百条旧行当成新尾巴，不能简单删除。
- `web/src/services/session/sessionService.ts:129` 固定 `SESSION_WINDOW_SIZE = 8`；`server/internal/api/usecase/session_window_budget.go:18,27-67` 的 400-block 预算会把超长单轮裁到一条，属于既定行为。

## Global Constraints

- `SESSION_WINDOW_SIZE = 8` 保持不变；不用「调大默认窗口」掩盖空轮次问题。
- 服务端 400-block 预算不变；不改 `server/internal/api/http_sessions_detail.go` 的 `seq` / `before_seq` / `latest` / `limit` 语义。
- 不改存储格式，不回填历史 `.jsonl`，不修改 `.blocks.jsonl` / `.aux.jsonl`。
- 验证期间对生产实例只读：只发 GET 或 route stub；不向线上 POST sync、不发消息、不重启服务。
- 前端-only 构建安装走快照 `make build-web` + dist 拷贝，不用 `make install` 把别人的 Go WIP 编进二进制。
- 每组定制三件套齐全：登记 `docs/upstream-customizations.yaml`、留针对性测试、提交信息标 `Scope: G-XX`；清单里逐个点名本 spec 与验收文档（`check-upstream` 对 `docs/plans` 不做前缀匹配）；`make check-upstream` 只看已提交文件，登记要在提交前完成。
- 提交用中文 Conventional Commits 与显式 pathspec；不主动 push、不部署、不重启本机服务。

## Review Focus

1. 冷缓存深链携带 `node=wsl` 且 last-root 是 `mindfs`：地址栏不得在拿到会话行之前被改写成 `/?root=mindfs&view=chat`。→ Task 1 测试钉住 URL 节点透传与回退守卫。
2. 手动同步的 POST 没有 `seq` 且回包含整段历史：窗口不得把这些旧行全部追加成空正文尾巴，但必须显示最新 8 条。→ Task 2 测试钉住「刷新后重拉尾部窗口」与 `keepOlder` 合并。
3. 热缓存已有 max seq、`syncExternalSession` 带 `seq=max` 返回空增量：仍需重拉窗口，不能因为 delta 为空就跳过可见刷新。→ Task 2 测试钉住无 delta 也发刷新事件。
4. 同步重拉发生在用户已经上翻多页之后：已加载的旧页不能被替换，重复 seq 不能出现两行。→ Task 2 测试钉住 `(rootId, sessionKey)` 匹配与 `keepOlder`。
5. 持久化的空白 `user` 行（seq 86 / 172）：要有可见占位行，身份为 `s<seq>`，不能被用户消息导航/复制/fork 当成真正文。→ Task 3 测试钉住占位项类型、身份与排除规则。

---

### Task 1: 深链 root/node 绑定不被回退抢走

**Files:**
- Modify: `web/src/app/useSessionSelection.ts:62-120`
- Modify: `web/src/app/useAppInit.ts:130-178`
- Modify: `web/src/app/useManagedRoots.ts:388-408`
- Test: `web/tests/session-deep-link-node-preserve.test.mjs`
- Register: `docs/upstream-customizations.yaml`

**Interfaces:**
- Consumes: `readURLState(): URLState`（`web/src/app/appPath.ts:73`）、`replaceURLState(next: URLState)`。
- Produces: `handleSelectSession(session, options?: { preserveTaskSelection?: boolean; preserveMainView?: boolean; urlNode?: string | null })`；`urlNode` 非空时 `replaceURLState` 必须把该值写入 `node`，与 `currentRootNodeIdRef` 的兜底无关。

- [ ] **Step 1: 写失败测试**

`web/tests/session-deep-link-node-preserve.test.mjs` 用 `source-map-fs.mjs` 读源码，至少断言：
- `useSessionSelection.ts` 的 `replaceURLState({...})` 调用里出现 `node:` 且值来自 `options?.urlNode`；
- `useAppInit.ts` 深链分支调用 `handleSelectSessionRef.current` 时传 `urlNode:`；
- `useManagedRoots.ts` 回退前有 `readURLState()` 判据，条件是 URL 同时有 `root`、`session` 且 root 在 `nextRootIds` 里时直接返回；
- 该判据的正则跨行能匹配真实代码，不是只匹配注释。

- [ ] **Step 2: 确认失败**

Run: `cd web && npm test -- tests/session-deep-link-node-preserve.test.mjs`
Expected: FAIL，三条锚点均不存在。

- [ ] **Step 3: 实现 `urlNode` 透传**

在 `useSessionSelection.ts` 扩展 `options` 类型，并把 `urlNode` 非空值写进 `replaceURLState` 的 `node` 字段；空值时维持现有 ref 兜底。`useAppInit.ts:156-166` 的深链调用把解析出的 URL `node` 传进去。

- [ ] **Step 4: 实现回退守卫**

在 `useManagedRoots.ts:388` 的 last-root 回退之前读取 URL 状态：若 `url.session && url.root && nextRootIds.includes(url.root)`，用 `selectRootNode(url.root, url.node || 解析出的 _nodeId)` 绑定归属后返回；不调用 `open_dir`，不写 last-root。其他路径保持原语义。

- [ ] **Step 5: 跑测试**

Run: `cd web && npm test -- tests/session-deep-link-node-preserve.test.mjs && npm run typecheck`
Expected: PASS，`tsc` 无 error。

- [ ] **Step 6: 变异验证**

临时删掉 Step 4 的守卫，确认测试红；恢复后确认绿。不要把变异留在工作区。

- [ ] **Step 7: 登记并提交**

在 `docs/upstream-customizations.yaml` 新组写清「URL node 透传 + 回退守卫」、可见症状（深链落到 mindfs / 会话不加载）与测试名。提交：
```bash
git add web/src/app/useSessionSelection.ts web/src/app/useAppInit.ts web/src/app/useManagedRoots.ts web/tests/session-deep-link-node-preserve.test.mjs docs/upstream-customizations.yaml
git commit -m "fix(web): 深链保留会话归属节点并阻止 last-root 回退 (Scope: G-XX)"
```

### Task 2: 手动同步刷新尾部窗口

**Files:**
- Create: `web/src/services/session/sessionWindowRefresh.ts`
- Modify: `web/src/app/useSessionSyncAction.ts:43-187`
- Modify: `web/src/components/session/useSessionWindowing.ts:116-166`
- Test: `web/tests/session-sync-window-refresh.test.mjs`
- Register: `docs/upstream-customizations.yaml`

**Interfaces:**
- Consumes: `syncSession(rootId, sessionKey, {full:true, nodeId})` 的返回值；`getSessionWindow(rootId, sessionKey, {latest: SESSION_WINDOW_SIZE, nodeId})`；`applyWindow(res, {keepOlder:true})`。
- Produces:
  ```ts
  export type SessionWindowRefreshEvent = {
    rootId: string;
    sessionKey: string;
    reason: "manual_sync";
  };
  export function notifySessionWindowRefresh(event: SessionWindowRefreshEvent): void;
  export function subscribeSessionWindowRefresh(
    listener: (event: SessionWindowRefreshEvent) => void,
  ): () => void;
  ```
  `useSessionWindowing` 只响应 `rootId` 与 `sessionKey` 同时相等的事件。

- [ ] **Step 1: 写失败测试**

`web/tests/session-sync-window-refresh.test.mjs` 断言：
- 新模块导出上面三个符号，事件 `reason` 只有字面量 `"manual_sync"`；
- `useSessionSyncAction.ts` 在 `if (!synced) return` 之后调用 `notifySessionWindowRefresh`，且调用点带 `rootID` 与 `sessionKey`（不是只带 sessionKey）；
- `useSessionWindowing.ts` 的初始化 effect 依赖含 `refreshToken`，effect 内再次调用 `getSessionWindow`，`applyWindow` 带 `keepOlder: true`；
- 事件过滤同时比较 `rootId` 和 `sessionKey`，订阅 cleanup 调用 `unsubscribe()`。

- [ ] **Step 2: 确认失败**

Run: `cd web && npm test -- tests/session-sync-window-refresh.test.mjs`
Expected: FAIL（新模块不存在）。

- [ ] **Step 3: 实现事件模块**

创建 `sessionWindowRefresh.ts`：模块内 listener Set；`notify` 同步派发给全部 listener；`subscribe` 返回删除 listener 的函数。不做持久化，不跨标签页。

- [ ] **Step 4: 发事件**

在 `useSessionSyncAction.ts` 拿到非空 `synced` 并完成现有缓存合并后调用 `notifySessionWindowRefresh({rootId: rootID, sessionKey, reason:"manual_sync"})`。失败分支（`!synced`、异常、`pending-` 提前返回）不发。

- [ ] **Step 5: 消费事件**

在 `useSessionWindowing.ts` 订阅事件，匹配当前 `(rootId, sessionKey)` 时 `setRefreshToken(v => v+1)`；初始化 effect 把 `refreshToken` 加进依赖，重拉 `latest=8` 窗口并 `applyWindow(res, {keepOlder:true})`。用户已上翻时保留旧页；用户停在底部时沿用现有 `stickSessionToBottom("auto")`。卸载时取消订阅。

- [ ] **Step 6: 跑测试**

Run: `cd web && npm test -- tests/session-sync-window-refresh.test.mjs && npm run typecheck`
Expected: PASS。

- [ ] **Step 7: 变异验证**

分别临时移除 emit、把事件过滤改成只看 sessionKey、把 `keepOlder` 改成 false，确认对应断言红；逐项恢复后绿。

- [ ] **Step 8: 登记并提交**

在清单新组写清「手动同步后重拉尾部窗口」、可见症状（点同步看不到新内容 / 旧行被当尾巴）与测试名。提交：
```bash
git add web/src/services/session/sessionWindowRefresh.ts web/src/app/useSessionSyncAction.ts web/src/components/session/useSessionWindowing.ts web/tests/session-sync-window-refresh.test.mjs docs/upstream-customizations.yaml
git commit -m "fix(web): 手动同步后刷新会话尾部窗口 (Scope: G-XX)"
```

### Task 3: 空轮次显示可解释占位行

**Files:**
- Modify: `web/src/hooks/sessionBlocks.ts:48-64`
- Modify: `web/src/hooks/sessionTimeline.ts:202-243`
- Modify: `web/src/components/session/SessionViewerTimeline.tsx:97-133`
- Modify: `web/src/components/session/sessionViewerFormat.ts:301-318`
- Modify: `web/src/components/session/buildTimelineItemMeta.ts`、`web/src/components/session/useUserMessageSummaries.ts`、`web/src/components/session/useSessionTimelineVirtualizer.ts`（穷尽分支补齐）
- Modify: `web/src/i18n/locales/zh-CN-sessions.ts`、`web/src/i18n/locales/en-US-sessions.ts`
- Test: `web/tests/session-empty-turn-placeholder.test.ts`
- Register: `docs/upstream-customizations.yaml`

**Interfaces:**
- Consumes: `stableTimelineID(kind, idToken, content, timestamp, agent)`；持久行 `idToken = s<seq>`。
- Produces:
  ```ts
  | { id: string; type: "empty_turn"; seq: number; timestamp?: string; reason: "no_content" }
  ```
  i18n key：`session.emptyTurnNoContent`（中文：「此轮没有可显示的正文」；英文：「This turn has no visible content」）。

- [ ] **Step 1: 写失败测试**

用 `vitest` 直接 import `buildTimelineItems`，断言：
- 输入一条 `seq:86, role:"user", content:""` 与一条 `seq:172, role:"user", content:""`，输出各有一条 `type:"empty_turn"`，`seq` 原样保留，`reason:"no_content"`；
- 两个 id 都含 `s86` / `s172`，前插其它 exchange 后 id 不变；
- `seq:0` 的空白瞬时行仍被跳过，不产生占位项；
- 占位项不进入 `buildTimelineItemMeta` 的 userIndex、不进入 `useUserMessageSummaries`，虚拟器 `getItemKey` 不与相邻用户行撞键。

- [ ] **Step 2: 确认失败**

Run: `cd web && npm test -- tests/session-empty-turn-placeholder.test.ts`
Expected: FAIL（没有 `empty_turn`）。

- [ ] **Step 3: 扩展 TimelineItem 与构建规则**

在 `sessionBlocks.ts` 增加上面的联合成员；在 `sessionTimeline.ts` 的 `role==="user"` 分支里，仅当 `seq>0 && isBlankText(content)` 时 push 占位项并 `continue`，其它空白规则保持原样。id 用 `stableTimelineID("empty", idToken, "no_content", ex.timestamp, ex.agent)`。

- [ ] **Step 4: 渲染与分支补齐**

`SessionViewerTimeline.tsx` 在工具卡分支后渲染占位行：带 `data-session-seq={item.seq}`、使用 `t("session.emptyTurnNoContent")`、无复制/编辑/fork 按钮。`turnFooterMarginTop` 对 `empty_turn` 返回 `"4px"`。其余按 `type` 分支的文件把 `empty_turn` 当非正文项处理，不把它计成用户消息。

- [ ] **Step 5: i18n**

两个 locale 各加一条 key，文案与 Interfaces 一致；不改已有 key。

- [ ] **Step 6: 跑测试**

Run: `cd web && npm test -- tests/session-empty-turn-placeholder.test.ts && npm run typecheck`
Expected: PASS。

- [ ] **Step 7: 变异验证**

把 `seq>0` 条件去掉、把 id token 改回数组下标、把渲染分支删掉，分别确认测试红；恢复后绿。

- [ ] **Step 8: 登记并提交**

清单新组写清「持久空轮次占位」、可见症状（会话完成却像少了消息）与测试名。提交：
```bash
git add web/src/hooks/sessionBlocks.ts web/src/hooks/sessionTimeline.ts web/src/components/session/SessionViewerTimeline.tsx web/src/components/session/sessionViewerFormat.ts web/src/components/session/buildTimelineItemMeta.ts web/src/components/session/useUserMessageSummaries.ts web/src/components/session/useSessionTimelineVirtualizer.ts web/src/i18n/locales/zh-CN-sessions.ts web/src/i18n/locales/en-US-sessions.ts web/tests/session-empty-turn-placeholder.test.ts docs/upstream-customizations.yaml
git commit -m "fix(web): 空轮次显示可解释占位行 (Scope: G-XX)"
```

### Task 4: 全量门禁与验收记录

**Files:**
- Modify: `docs/plans/2026-11-29-session-view-loading-repair-acceptance.md`（记录实际命令、输出摘要与执行日期）
- No production code.

**Interfaces:**
- Consumes: Task 1–3 的三组 `Scope: G-XX` 与清单条目。
- Produces: 一份已填写的验收记录；不把「待部署」写成「已上线」。

- [ ] **Step 1: 全量门禁**

Run:
```bash
cd web && npm test && npm run typecheck
cd .. && make test && make check-upstream
```
Expected: 全部退出码 0；`check-upstream` 必须在三组代码提交之后跑，避免把「提交前清单没写全」误判成回归。

- [ ] **Step 2: 前端构建**

Run: `cd web && npm run build`
Expected: 构建成功；按验收文档比对 bundle 内容而不是只看文件时间。

- [ ] **Step 3: 验收矩阵**

按验收文档逐项跑 A–F。任一项红就回到对应 Task；不得通过改验收阈值放行。

- [ ] **Step 4: 交付边界**

只提交验收记录：
```bash
git add docs/plans/2026-11-29-session-view-loading-repair-acceptance.md
git commit -m "docs: 记录会话视图加载修复验收结果"
```
不 push、不部署、不重启任何节点。

## 完成定义

Task 1–3 各自的定向测试与变异验证绿；Task 4 全量门禁绿；验收文档 A–F 全部 PASS 且记录真实命令与结果。此时只能说「代码完成并通过本地/隔离验收」，不能说「线上已修复」——上线由单独的授权与 ship 流程决定。
