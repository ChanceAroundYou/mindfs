# Antigravity 余额（限额）复刻

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VV（claimed 2026-12-05T01:13Z）

## 目标

把 Codex 的输入区余额/限额展示复刻到 Antigravity。Codex 侧能力范围：周限与 5 小时限的
剩余百分比、重置时间、输入区胶囊与详情弹层、回合结束/窗口聚焦刷新。Antigravity 的
官方 CLI 通过 `agy -p /quota` 输出同样的窗口数据（两组模型 × 周限/5 小时限），但没有
Codex 的 Limit Reset 额度，因此重置额度与消耗重置动作不在复刻范围。

## 范围

- 后端：新增 `server/internal/agent/antigravity` 包解析 `/quota` 输出；Pool 增加带短 TTL
  缓存的 `AntigravityQuota`；HTTP 增加 `GET /api/agents/antigravity/quota`。
- 前端：新增 `antigravityQuota` service、hook 与输入区胶囊/详情组件，接入
  `ComposerTopChips`；沿用 codex 限额胶囊的样式与刷新触发。
- 不做：Limit Reset（CLI 无此能力）、不改 Codex 现有实现、不动其它 agent。

## 验证

- `go test ./server/internal/agent/antigravity/ ./server/internal/agent/`
- `node --test` / `make test-web` 中新增的 antigravity-quota 用例
- 本机用 `agy -p /quota` 的真实输出对解析器做夹具；接口返回用 `curl` 验证。