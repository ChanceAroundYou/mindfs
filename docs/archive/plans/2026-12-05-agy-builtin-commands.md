# Antigravity 内置命令接入与 compact 通道

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VX（claimed 2026-12-05T06:09Z）

## 目标

让 Antigravity（ACP，`agy acp`）通过 `available_commands_update` 广告的内置命令
进入 MindFS 的 slash 候选与压缩通道，与 Claude / Codex 共用同一条
`ListCommands` → `Status.Commands` → `/api/candidates` 链路和
`CompactEventContract`。

## 根因

1. **探测会话丢命令表**：`mindfsClient.SessionUpdate` 在拿到 session 后先检查
   `OnUpdate` 订阅者，`handler == nil` 直接返回；探测会话从不注册订阅者，于是
   `setCommands` 从未执行，`Status.Commands` 恒为 0，composer 里看不到 agy 的
   77 条内置命令。
2. **探测时序**：命令表是 `session/new` 之后约 3 秒异步送达的；`ListCommands`
   只读缓存，探测紧跟 `session/new` 调用，必然读到空表。
3. **压缩能力门禁写死两家**：`hygieneAutoCompactSupported` 只认 claude / codex，
   Antigravity 的「立即压缩」/自动压缩被拒绝；而 agy 实际把 `/compact` 当成
   内置命令执行（agy 会话 DB 里可见 `/compact` 输入 + compact summary step）。
4. **ACP 没有 compact 通知**：agy 压缩后不发任何可映射事件，界面无法记录压缩。

## 改动

- `server/internal/agent/acp/process.go`：先把会话状态（命令表 / 模式 / 配置 / 用量）
  写入缓存，再决定是否分发给订阅者。
- `server/internal/agent/acp/process_session_state.go`、`process_model_mode.go`、
  `session.go`：记录首份命令通知，`ListCommands` 在未收到通知时有界等待（10 s 封顶）。
- `server/internal/agent/acp/process_lifecycle.go`：agent 广告了 `compact` 且本轮
  `/compact` 成功结束时，补发归一化 `compact_notice` 事件（`CompactEventContract`）。
- `server/internal/api/usecase/session_hygiene_wire.go`：压缩能力从「写死 harness 名」
  改为「原生通道 OR 探测到的内置 compact」；`session_recovery.go` 同步。

## 验证

- 单测：探测会话无订阅者仍缓存命令；`ListCommands` 等首份通知；空表不白等；
  `/compact` 识别；ACP compact 事件满足跨 harness 契约；能力门禁新增 antigravity。
- 隔离实例：`/api/agents` 中 antigravity 的 `commands` 非空；`/api/candidates`
  能返回 `compact`；对 antigravity 会话调用 `POST /api/sessions/{key}/compact`
  返回 202 并在胶囊上完成压缩。
- 线上路径：用户输入 `/compact` 仍按普通消息转发，agy 侧继续执行内置压缩。

## 状态

已完成实现、单测与隔离实例验证（2026-12-05）：

- `go test ./server/internal/agent/... ./server/internal/api/usecase/` 全部通过。
- 隔离实例（127.0.0.1:7399，无部署前缀）：`/api/agents` 报 `antigravity 77`
  （修复前为 0）；`/api/candidates?...&q=compact&agent=antigravity` 返回
  `slash_command compact`，`browser` / `goal` / `teamwork` 同样可命中。
- 在 antigravity 会话上 `POST /api/sessions/{key}/compact` 返回 202（修复前 400），
  日志 `auto_compact.start → send.done → auto_compact.done`，`context-saving`
  中 `compact_pending=false`、`compact_error` 为空；会话块记录
  `{"type":"compact","compact":{"id":"acp-compact-…","status":"complete"}}`，
  即适配器补发的归一化事件落地。

未 push、未部署、未重启任何节点服务。