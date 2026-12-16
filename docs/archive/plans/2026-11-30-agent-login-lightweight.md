# Agent 登录轻量改进：Codex 登录按钮与 Antigravity 终端登录提示

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TW（claimed 2026-11-30T08:24Z）

## 目标

在不新增凭证保险库、终端桥接和通用 ACP 认证的前提下，做两个轻量改进：

1. Codex 已有 `/login` 设备码登录能力，但入口只能靠手输 slash command。把现有流程暴露成 agent 错误面板里的“登录”按钮，点击后仍走原有 `/login` 通道，URL、用户码与完成状态继续在当前会话展示；slash command 保持可用。
2. Antigravity 使用官方 `agy acp`，未登录时错误面板显示可复制的一次性终端命令 `agy acp --login`，由用户在外部终端完成 Google 登录。MindFS 不保存凭证、不代登录。

## 不做的事

- 不实现 ACP `agent` / `env_var` / `terminal` 认证通用流程。
- 不实现 PTY/终端桥接或嵌入式浏览器。
- 不读取、复制或存储任何 CLI 凭证。
- 不改服务运行状态，不重启、不部署。

## 验证

- `make test-web`
- 相关 Go 测试（本轮无 Go 逻辑改动，按范围只跑必要门禁）
- `make check-upstream`（提交后）