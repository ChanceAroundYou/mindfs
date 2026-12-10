# relay 空闲池自愈 + WS 重连闪烁 + 外网流量收敛（Active）

> Scope IDs: G-XO / G-XP / G-XQ（claimed 2026-12-10T13:17Z）

> 日期：2026-12-10。触发：用户报告「页面反复闪烁」与「外网使用流量过大」。

## 根因（已实证）

1. **relay 429 风暴（闪烁的源头）**：nginx 对 relay 数据通道设了
   `proxy_read_timeout 3600s`。数据通道的正常状态是「空闲等请求」，附着后恰好
   60 分钟被整点掐断；主控从不读空闲通道、感知不到对端关闭，`idleTTL` 只在
   `Acquire` 里检查而空闲节点永远不会走到那里 → 池子永久判定「满」→ 边控端每
   5 秒 8 次重拨全部 429（2026-12-10 实测：18:22:49/54 附着，19:22:50/55 首次
   429；hasee 因有数据请求触发 `Acquire` 清扫而不受影响）。
2. **重连退避失效（放大器）**：`onclose` 每次把 `fastReconnectUntil` 刷到
   「现在」，1s→2s→4s 的指数退避永远走不到；3 秒看门狗与焦点/可见性事件又会
   直接 `reconnectNow`。每次重连都按 `ws.connected` 的**全量**路径跑一遍
   （重拉所有 root 的会话窗口、全量会话列表），界面一闪一卡。
3. **空 reset 帧**：空闲会话每次挂 WS 都收到一帧只有 `reset:true`、没有内容的
   `session.stream`，客户端丢掉瞬时尾巴再重建，纯白闪。
4. **空闲态流量**：浏览器 5 秒轮询 replying-sessions；控制面每 5 秒拉一次
   `/changes`（稳态全是空回包）；WS 应用层 3 秒一个 ping 帧。

## 改动

- **nginx**（仓库外，已执行）：relay location 的 `proxy_read_timeout` /
  `proxy_send_timeout` 3600s → 86400s，`nginx -t` 通过后 reload。
- **P0-1 池自愈**：`relay_hub.go` 的 `hasRoom` 在池满时先 `pruneStale`（关掉超过
  `idleTTL` 的空闲连接）再判容量；`attach`/`close` 统一持锁，防止清扫与排空竞态。
- **P1 闪烁**：
  - 退避以 `lastOpenAt` 为锚，`reconnectNow` 不再刷新快车道；看门狗/焦点事件
    遇到已排队的重连一律让位；应用层 ping 30s 一次（服务端另有 30s 协议 ping）。
  - `connect()` 在 socket 已 OPEN 且节点未变时只在 root 变化时 emit。
  - `ws.reconnected` 走增量：只补当前 root 的会话列表与重放，不再全量重拉；
    项目表（轻）仍重拉，避免错过掉线期间的 root.changed。
  - 空闲会话的 `ReplayPending` 不再发空 reset 帧。
  - `useSessionWindowing` 首屏拉取带 `reuseWithinMs`；刷新不再无条件拉回底部。
- **P2 流量**：replying-sessions 空闲态改走 `/wait?timeout=25` 长轮询（单飞护栏、
  旧节点 404 回落）；`protectedJSON` 支持调用方显式 deadline（长轮询 30s）；
  控制面 `DefaultReplicaInterval` 5s → 10s。

## 验证

- `go test ./server/internal/controlsync/ ./server/internal/api/`、`go test ./...`
- 前端 `tsc --noEmit` + 全量 vitest（354 文件）
- 针对性测试见 `docs/upstream-customizations.yaml` 对应分组。

## 未做 / 边界

- 本机 `mindfs` 重启由用户执行；WSL/fn/pc 分发与重启不在本次范围。
- nginx 配置在仓库外，**合上游/重装容器时需要重新应用并写回部署记录**。