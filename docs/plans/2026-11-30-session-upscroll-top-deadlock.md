# 会话上翻顶部边界死锁修复 Implementation Plan

> Scope IDs: G-TF（claimed 2026-11-29T16:41Z）

**Goal:** 修掉深链会话快速上翻到绝对顶部后不再加载更早消息的问题，同时保持「一次手势最多多翻一页」。

**Architecture:** 重新武装闸门当前以 settle 收工时的 `scrollTop` 为锚点，并要求再向上滚 24px。快滚打断 settle 时锚点被写成 0，而 `scrollTop` 不可能更小，闸门永久关闭；observer 因 `armEpoch` 不变也不再重建。修复把锚点提前到前插发起前捕获，并为已到顶部的情况增加 wheel/touch/key 意图入口，仍由 `armedRef`、`isPrependingRef`、`armEpoch` 与一次性消费标记约束。

**Tech Stack:** React/TS、Vitest 源码断言、Playwright 线上只读探针。

**Spec:** 本文含实测基线与通过门槛，是本修复的权威说明。

## Global Constraints

- `SESSION_WINDOW_SIZE = 8` 与服务端 400-block 预算不变；本次不改窗口语义。
- 不得重演 `bd1571d3` 的「一次手势连翻 29 次请求」；一次手势最多多翻一页。
- fork 定制三件套齐全：`docs/upstream-customizations.yaml` 登记、针对性测试、提交标 `Scope: G-X`。
- 线上只允许 GET 与只读探针；不 POST sync、不发消息、不重启、不部署。
- 改动只在隔离 worktree 落地；合回 main 与部署需各自单独授权。

## 实测基线（不得改写）

| 项 | 观测值 |
|---|---|
| 现场 URL | `https://home.xiaokubao.space/mindfs/?root=llm-deploy&session=1795153550-b2ba5c5c4723&view=chat`（无 node） |
| 服务端 | `total=184`；`before_seq=138/130/...` 返回 8 行且 `hasMore=true`；`before_seq=8` 返回 seq 1–7 |
| 深链 | 地址栏保持原参数；last-root-node 写入正确 UUID；窗口 GET 命中 `pc.xiaokubao.space`（wsl） |
| 快滚 900ms/步 | 第 8 步后请求冻结在 9 条，`scrollTop=0`，IO 最后 `hit:true` 后 `io` 冻结在 99；wheel 与下滚回顶都不恢复 |
| 慢滚 1600ms/步 | 16 步到 `before_seq=82`、最早 seq 74，无卡死 |
| 历史约束 | `bd1571d3`：锚行卸载导致补偿失效，一次上滑连发 29 次请求 |

## Review Focus

- 前插发起前捕获锚点，settle 不再覆盖它；快滚打断 settle 后仍可重新武装。
- 已在顶部（`scrollTop<=24`）时 wheel-up / touch 下拉 / PageUp·Home·ArrowUp 能恢复一次加载。
- 意图只消费一次；回到顶部后再次翻页需要新的离顶/回顶或新的手势。
- `setArmEpoch` 仍重建 observer；`hasMore`、`loadingMore`、`isPrependingRef` 三道门不动。
- effect 的监听器必须随 `sessionKey` 正确清理，不跨会话泄漏。

## Task 1: 上翻闸门修复

**Files:**
- Modify: `web/src/components/session/useSessionWindowing.ts`
- Test: `web/tests/session-viewer-scroll-split.test.mjs`
- Add: `e2e/live/upscroll_top_deadlock_probe.py`、`e2e/live/upscroll_top_deadlock_local_bundle_probe.py`（线上只读 / 部署前本地 bundle 只读探针）

**Interfaces:**
- Consumes: `captureAnchor()`、`armWatchRef`、`armedRef`、`armEpoch`、`setWindowMeta.hasMore`。
- Produces: 锚点在 fetch 前捕获；顶部意图入口在 `armedRef=false` 且未忙时推进 `armEpoch`；消费标记阻止连翻。

- [ ] **Step 1: 写失败测试**
  在 `web/tests/session-viewer-scroll-split.test.mjs` 断言：锚点在 `getSessionWindow` 调用前赋值、settle 收工不再写 `armWatchRef`、顶部意图监听存在且只在 `scrollTop<=PREPEND_REARM_PX` 消费、`setArmEpoch` 随意图推进。
- [ ] **Step 2: 运行并确认红**
  `npm --prefix web test -- tests/session-viewer-scroll-split.test.mjs`
- [ ] **Step 3: 最小实现**
  按 Global Constraints 与 Interfaces 改 `useSessionWindowing.ts`，不动窗口大小与服务端预算。
- [ ] **Step 4: 运行并确认绿**
  定向测试 + `npm --prefix web run typecheck`。
- [ ] **Step 5: 变异验证**
  撤回锚点提前、删顶部意图入口、删消费标记，对应断言各红一次；逐项恢复后全绿。
- [ ] **Step 6: 提交**
  显式 pathspec 提交，`Scope: G-X` 用 claim 发号，并登记 fork 定制三件套。

## Task 2: 门禁与验收记录

- [ ] `npm --prefix web test`、`npm --prefix web run typecheck`、`make test`、`make check-upstream` 全绿。
- [ ] `npm --prefix web run build` 成功；按 bundle 内容核对修复标记。
- [ ] 线上只读探针与本地 bundle 探针重跑快滚/慢滚对照与 wheel 恢复；未部署前不得写「线上已修复」。
- [ ] 提交信息不声称部署；合回 main 与安装 bundle 另获授权。

## 完成定义

Task 1 的定向测试先红后绿且变异验证通过；Task 2 门禁全绿；线上只读探针能在部署新 bundle 后重跑。代码完成 ≠ 线上修复。

## 执行记录（2026-11-30）

- 定向测试 `npm --prefix web test -- tests/session-viewer-scroll-split.test.mjs` 先红后绿；三次变异（撤回 fetch 前锚点、删顶部意图的 `setArmEpoch`、删离顶消费复位）各自打红对应断言，逐项恢复后重新全绿。
- 全量门禁：`npm --prefix web test` 1114 passed / 6 skipped（305 文件通过；首次因新增索引行让 `docs/plans/README.md` 达到 20094 chars，超过 20000 上限，已压缩新增行后通过）；`npm --prefix web run typecheck` 通过；`make test` 通过（首次 `TestActivityAPI_List` 单例偶发失败，单独重跑通过，全量重跑通过）；`npm --prefix web run build` 通过。
- 只读探针 `e2e/live/upscroll_top_deadlock_probe.py` 对当前线上旧 bundle 的基线：快滚 5 个窗口请求、合成 wheel 与真实 wheel 均 0 新增请求，`pass=False`。初稿曾把「快滚 >=12 请求」写成通过条件，那其实编码了缺陷的连翻行为；已改为「快滚 <=4 请求 + wheel 各恢复一页」。
- 部署前真实运行时验收：`e2e/live/upscroll_top_deadlock_local_bundle_probe.py` 把本地 `web/dist`（`/mindfs/assets/index-uTOHtkEP.js`）注入线上页面，只发 GET：快滚仅 2 个请求且 `hasMore=true`，合成 wheel 新增 1 个请求（`before_seq=179`），真实 `mouse.wheel` 再新增 1 个（`before_seq=171`），`pass=True`。修复后的行为是「一页/意图」，不再是连翻。
- 本轮未 push、未部署、未重启；线上仍运行旧 bundle，部署授权后需用线上探针重跑同一判据。提交 `0ddf628b` 后 `make check-upstream` 全绿：450 组覆盖 2926 个 delta 文件。
