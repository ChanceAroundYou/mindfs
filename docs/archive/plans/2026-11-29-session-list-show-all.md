# 会话列表默认全量展示

> Scope IDs: G-SY（claimed 2026-11-29T10:03Z）

状态：已实现并提交（a303ba53，G-SY）。

## 目标

多项目会话侧栏不再显示「还有 N 个会话」，每个项目默认展示全部顶层会话；删除按项目预算补拉的整条机制。

## 范围

- 前端：`fetchMultiRootSessions` 不再传 `limit_per_root`；侧栏移除 `remaining` 渲染、预算补拉 effect、`onLoadMoreProject` 连线与对应 i18n。
- 后端：`ListMultiRootSessions` 取消每项目默认 6 条上限，按 `ListOptions{TopLevelOnly: true}` 全量返回顶层会话。
- 测试：新增「默认全量 + 无 remaining」定向测试与 Go usecase 覆盖。
- 不部署、不推送、不重启。

## 验收

1. `cd web && npm run typecheck` 通过。
2. `cd web && npm test -- tests/session-task-group.test.mjs tests/app-session-layer-split.test.mjs` 通过。
3. `go test ./server/internal/api/usecase -run TestListMultiRootSessionsReturnsAllTopLevelSessions -count=1` 通过。
4. `make check-upstream` 通过。