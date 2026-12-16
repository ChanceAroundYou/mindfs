# 后端分层与并发铁律（长期规则）

```
WS/HTTP (api/) → usecase/ → session/kanban/等域包 → SQLite (WAL)
```

## 并发铁律（BLOCK 级）

并发与实例边界以 `docs/architecture.md` 为唯一正文：**#1** ws.go 单读 goroutine、
**#2** Interrupt/Cancel 必须加超时、**#4** 共享服务用同一实例（按账户分的每账户一份）。
后端规则只补充执行位置：

- 异步派发由 `TestWSRequestHandlersAreDispatchedAsynchronously`（`server/internal/api/ws_dispatch_test.go`）覆盖。
- 取消超时守卫：`server/internal/agent/cancel_rpc_timeout_guard_test.go`。
- 定时任务、后台轮询、进程生命周期等场景用 `Background()` 是合法的，不在 #2 的约束内。

## 分层铁律

1. `api/` 只做参数解析 + 派发，禁止业务逻辑下沉到 handler。
2. `usecase/` 禁止直调其他域的存储细节，只调各域包的公开 `Service`/`Manager` 方法。
3. `cli/cmd` 不许 import `server/internal/*`（Go internal 规则）；`Role` 以 string 透传，
   归一化在 `app.Start`。
