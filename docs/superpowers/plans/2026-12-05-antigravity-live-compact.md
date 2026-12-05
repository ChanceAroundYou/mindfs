# Antigravity live compact 支持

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

## 验证

- `go test ./server/internal/agent/fold/chat/ ./server/internal/agent/proxy/ ./server/internal/agent/`
- 用 mock OpenAI 网关跑 `agy -p`，确认代理收到 chat 请求、折叠大工具结果、ledger 有记录。
- 用真实 LLMUX OpenAI 兼容网关跑一次 `agy -p`（不经过 MindFS）确认网关模式协议可用。