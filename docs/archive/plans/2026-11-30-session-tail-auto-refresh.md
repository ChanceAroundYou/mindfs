# 会话尾部自动刷新 Implementation Plan

> Scope IDs: G-TK（claimed 2026-11-29T19:07Z）

**Goal:** 已打开的会话视图在新回合落盘后自动补齐尾部消息，不丢用户当前滚动位置，不恢复连翻链。

**Architecture:** `useSessionWindowing` 已有「刷新尾部窗口」的 refreshToken 通道，手动同步通过事件总线触发它。新增 `useSessionTailRefresh` 挂在同一通道：当前会话的 `session.done` / `session.stream.reset` / `ws.reconnected` 事件，以及标签页重新可见/获得焦点，经 250ms 去抖后递增 refreshToken；只有用户仍跟随底部且没有前插回补在跑时才触发。刷新仍走 `getSessionWindow({ latest })` + `keepOlder` 合并。独立文件的另一原因是 `useSessionWindowing.ts` 的 500 行硬上限：内联实现把它推到 523 行，抽出后回到 489 行。

**Tech Stack:** React/TS Vitest（源码契约测试）、Playwright 只读本地 bundle 注入探针。

## Global Constraints

- 不改 `SESSION_WINDOW_SIZE = 8`、不恢复一次手势连翻多页的链路。
- 自动刷新只在用户跟随底部时触发；用户正在上翻历史时不打断。
- fork 定制三件套：登记 `docs/upstream-customizations.yaml`、留针对性测试、提交标 `Scope: G-TK`。
- 不 push、不部署、不重启；线上验收需另行授权。

## Tasks

- [x] Task 1: TDD 添加尾部自动刷新契约测试与实现。
- [x] Task 2: 全量门禁、只读运行时验收、执行记录与提交。

## Execution Record（2026-11-30）

### TDD 与变异验证

1. 先写 `web/tests/session-tail-auto-refresh.test.mjs`，在 `useSessionTailRefresh.ts` 不存在时运行，RED（ENOENT）。
2. 实现独立 hook 并在 `useSessionWindowing.ts` 接线后，定向用例 GREEN（1/1）。
3. 三次把实现改坏并确认同一用例每次 RED，随后恢复并 GREEN：
   - 去掉「跟随底部 / 未在回补」闸门 → RED；
   - 去掉同 sessionKey 过滤 → RED；
   - 去掉卸载时清定时器与退订 → RED。
4. 全量 Web 测试曾因 `useSessionWindowing.ts` 从 500 行涨到 523 行而 RED（reviewer-architecture-rules），抽出独立 hook 后回到 489 行并通过。

### 全量门禁

| 命令 | 结果 |
|---|---|
| `npm --prefix web test -- --run tests/session-tail-auto-refresh.test.mjs` | PASS 1/1 |
| `npm --prefix web test` | PASS：306 files / 1115 tests，6 skipped |
| `npm --prefix web run typecheck` | PASS |
| `npm --prefix web run build` | PASS，bundle `index-zBlxwWBS.js` |
| `make test` | PASS（Go 全量） |

### 只读运行时验收

探针：`/var/tmp/claude-1028/-home-xiaokubao-projects-mindfs/3f92b7e8-cc10-43e9-9126-035580dfb6d9/tail-refresh-local-probe.py`。把本地构建产物注入线上会话页，只发 GET，不 POST sync、不发消息、不重启。目标会话：`llm-deploy / 1795153550-b2ba5c5c4723`。

| 观察 | 结果 |
|---|---|
| 初始 `latest=8` 请求 | 1 |
| 派发 focus 后新增请求 | 1 |
| 原生 wheel 上翻后（离底 856px）再派发 focus | 0（不拽回底部） |
| 回到底部后再派发 focus | 1 |
| 派发 visibilitychange（页面可见） | 1 |
| 总请求 | 4，`pass: true` |

实时事件的三种类型由源码契约测试钉住，运行时探针只直接驱动 focus / visibilitychange；两者共用同一个 `scheduleTailRefresh`。

## 交付边界

- 本地提交 `7c6060c2`，不 push、不部署、不安装、不重启任何节点。
- 提交后 `make check-upstream` PASS：baseline `9ab95722`（upstream/main），451 组覆盖 2929 个 delta 文件。
