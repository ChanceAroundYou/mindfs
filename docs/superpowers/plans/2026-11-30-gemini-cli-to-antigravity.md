# Gemini CLI → Antigravity agent 配置替换

> Scope IDs: G-TS（claimed 2026-11-30T04:31Z）

## 目标

把 MindFS agent 配置中的 Gemini CLI 就地替换为 Antigravity：标识符 `gemini` → `antigravity`，执行体使用第三方 `agy-acp` 适配器包装官方 `agy`，复用现有 ACP 运行路径。Gemini-compatible 模型 provider 与历史文档保持不动。

## 范围

- `agents.json` 与 `server/internal/agent/config_defaults.go`：删除 gemini，加入 antigravity（`agy-acp`、ACP、antigravity CLI 配置备份路径）。
- `server/internal/agent/*` 测试夹具与断言、`server/internal/api/usecase` 的 skill 扫描与会话测试改用 antigravity。
- `web/src/components/agent/AgentIcon.tsx`、`web/public/assets/agents/antigravity.svg`、web 契约测试。
- `README.md` / `README.zh.md` 的支持列表与安装入口。
- 不做旧 gemini 会话/配置备份迁移；不映射 Gemini-compatible provider。

## 验证

- `go test ./server/internal/agent/... ./server/internal/api/...`
- `make test-web`
- `make check-upstream`（提交后）

## 已知风险

`agy-acp` 是第三方适配器，其 README 提示可能违反 Google ToS、导致账号停用；已由用户选择接受。当前机器未安装 `agy`/`agy-acp`，无法完成 ACP 端到端验证。