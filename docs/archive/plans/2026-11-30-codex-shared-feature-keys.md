# 共享 Codex 配置支持 omit_skill_descriptions

> Scope IDs: G-TR（claimed 2026-11-30T01:37Z）

## 背景

切换 Codex 配置时报 `unsupported shared feature key "omit_skill_descriptions"`。本机 Codex CLI 0.172.0 的 config 已带该 feature，但 MindFS 的共享 default profile 校验只认 `features.goals`。

## 修复

- `internal/codexsync/profiles.go`：用 `sharedFeatureKeys` 统一声明可共享的 `[features]` 键，`ValidateSharedProfile` 与快照投影 `ProjectProfile` 共用同一清单；非布尔值按具体键报错。
- `internal/codexsync/migrate.go`：`mergeSharedProfile` 遍历同一清单，迁移时不再只合并 `goals`，避免新 feature 静默丢失。
- 测试覆盖白名单接受/拒绝、`ProjectProfile` 保留两个共享键且剔除本地键、迁移合并与冲突检测。

## 验证

- `go test ./internal/codexsync/...`
- 以真实 `~/.agents/codex/config.toml` 调 `ReadSharedCodexProfileAt`，不再报错。
