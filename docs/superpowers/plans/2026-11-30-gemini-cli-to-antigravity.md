# Gemini CLI → Antigravity agent 配置替换

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TS（claimed 2026-11-30T04:31Z）

## 目标

把 MindFS agent 配置中的 Gemini CLI 就地替换为 Antigravity：标识符 `gemini` → `antigravity`，执行体使用官方 `agy acp`，复用现有 ACP 运行路径。Gemini-compatible 模型 provider 与历史文档保持不动。

## 范围

- `agents.json` 与 `server/internal/agent/config_defaults.go`：删除 gemini，加入 antigravity（官方 `agy acp`、ACP、antigravity CLI 配置备份路径）。
- `server/internal/agent/*` 测试夹具与断言、`server/internal/api/usecase` 的 skill 扫描与会话测试改用 antigravity。
- `web/src/components/agent/AgentIcon.tsx`、`web/public/assets/agents/antigravity.svg`、web 契约测试。
- `README.md` / `README.zh.md` 的支持列表与安装入口。
- 不做旧 gemini 会话/配置备份迁移；不映射 Gemini-compatible provider。

## 验证

- `go test ./server/internal/agent/... ./server/internal/api/...`
- `make test-web`
- `make check-upstream`（提交后）

## 登录

官方 `agy acp` 在 `session/new` 前要求 Google 登录；首次使用运行 `agy acp --login`（或交互式 `agy`）完成登录后，MindFS 的探针才会转为可用。