# Antigravity live compact 支持

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VW（claimed 2026-12-05T02:08Z）

## 目标

让 Antigravity（ACP，`agy acp`）的模型请求经过 MindFS 的 live-compact 折叠代理，
与 Claude / Codex 共享同一套折叠内核、归档、ledger 与「上下文节省」UI。

## 接入点

Antigravity CLI 的官方网关模式会把模型请求改成 OpenAI Chat Completions 协议发往
`AGY_LLM_GATEWAY_URL`（`GET /v1/models`、`POST /v1/chat/completions`），并用
`AGY_LLM_GATEWAY_WIRE_PROTOCOL=openai` 选择协议。这个 URL 与 Claude 的
`ANTHROPIC_BASE_URL`、Codex 的 provider base_url 是同一层接入点：

1. ACP 会话启动时，如果 agent env 已配置 `AGY_LLM_GATEWAY_URL`，把该值换成
   `http://127.0.0.1:{proxyPort}/p/{token}`，原地址注册为上游。
2. 代理按会话 harness 选择 chat 适配器，只对 `POST /v1/chat/completions` 折叠，
   `/v1/models` 等请求原样转发。
3. 上游地址必须由用户/部署方提供（OpenAI 兼容网关）；没有配置网关时保持原有
   OAuth 路径，不改变任何行为。

## 范围

- 后端：`fold/chat` 适配器（messages / tool_calls / tool 结果配对、拆分、用量）；
  proxy 增加 antigravity harness 与 chat 路径；Pool 的 ACP 分支注入网关并注册会话。
- 复用：折叠内核、归档、pointer、ledger、代理转发、context-saving 接口全部不改语义。
- 不做：网关地址/API key 的 UI 配置、TLS 客户端证书、企业 HTTP 代理、Gemini wire。

## 共享进程边界

`agy acp` 每个 agent 配置只起一个进程，网关 URL 在进程启动时读取一次。因此：

- 进程存活期间所有会话复用同一个 proxy token（token 只承载上游地址与 harness），
  会话关闭时只要 token 仍被共享进程持有就不注销。
- 折叠按会话归属，不按 token：每个主请求的系统提示里带
  `Conversation ID: <uuid>`，该 UUID 等于 ACP `session/new` 返回、`sess.SessionID()`
  暴露的 sessionId。ACP 会话建立后 Pool 登记 `(token, conversationID) → MindFS
  sessionKey / foldAllowed`，代理转发前按请求体解析出会话，fold state、
  calibration、commit log 与 ledger 全部落到该会话自己的状态上。
- 未登记会话（标题生成请求没有该标记；或登记竞态落在首个请求之后）fail-closed
  原样转发，不写任何 fold/ledger 状态，日志每个会话只记一次。
- 隔离 ConfigDir 的会话在登记时 foldAllowed=false，只测量不折叠；同一进程上的
  普通会话不受影响。
- 会话关闭（含 idle release）时注销该会话的 conversation state；token 由进程
  生命周期兜底。

## 验证

- `go test ./server/internal/agent/fold/chat/ ./server/internal/agent/proxy/ ./server/internal/agent/`
- 用 mock OpenAI 网关跑 `agy -p`，确认代理收到 chat 请求、折叠大工具结果、ledger 有记录。
- 用真实 LLMUX OpenAI 兼容网关跑一次 `agy -p`（不经过 MindFS）确认网关模式协议可用。