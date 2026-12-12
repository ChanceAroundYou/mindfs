# Task 面板统一入口（CLI 委托）

> Scope IDs: G-YO（claimed 2026-12-11T19:19Z）

## 目标

旧 `mindfs <rootid> -task <n>` 委托到统一入口 `mindfs task get`；CLI 与 Web 看板继续共用 `/api/tasks` 后端，不删除任何现有入口。

## 现状

- `mindfs task` 是 `/local/api/agent/tasks` 网关的薄客户端，网关在本地节点回放 `/api/tasks`。
- Web 看板（`web/src/services/task/crud.ts`）直接调 `/api/tasks`。
- 旧 `-task` 另起一条直读 `/api/tasks` 的实现，造成 CLI 入口分叉；本次只收口入口，不碰草稿 workflow 发布/审批链。

## 改动

1. `mindfs task get` 支持 `#N` / `--task-number N`，统一经网关按编号取详情。
2. 旧 `-task` 优先委托上述入口；仅在网关不可用（如 `--addr` 直连且无本地令牌）时回退原直读，保留既有能力。
3. 契约测试：CLI 两入口命中 `/local/api/agent/tasks`；网关与 `/api/tasks` 返回同一任务。

## 验证

```bash
go test ./cli/cmd -count=1
go test ./server/internal/api -count=1
```