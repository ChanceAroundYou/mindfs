# Claude 默认模型：显示真实生效值，只由显式选择写回

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WM（claimed 2026-12-06T23:56Z）

Plan 2026-12-07。用户拍板：界面上的「默认」必须是真实生效的默认模型，而不是最近一次会话用过的模型。

## 问题

`session_send_finish.go` 的 `updateAgentRuntimeDefaults` 在每个回合结束时，把本会话的临时
模型/effort/服务档写回 `preferences.json` 的 `agents.<name>`。多会话、后台会话（如命名、
摘要、haiku 任务）会互相覆盖，导致 `/api/agents` 的 `default_model_id` 变成「最后一次用过的
模型」（实测在 sonnet 与 haiku 之间 24 秒内反复变化），UI 的默认档因此失真。

同时 Claude 会话没有实现 `DefaultsReader`，探针拿不到 provider 解析出的默认；新会话在未显式
传模型时由 `claudeFirstAvailableModel` 取目录第一个非 default 项（opus），造成 `current_model_id`
展示噪声。

## 方案

1. **停止自动写回**：删除 `session_send_finish.go::updateAgentRuntimeDefaults` 及其调用，
   去掉只为它服务的 `OnAgentDefaultsChanged` 回调链。
2. **显式写入新通道**：新增 `PUT /api/preferences/agent-defaults`（控制面，随 `/api/preferences`
   同步），仅在用户在界面的模型选择里显式点选时调用；点「默认模型 / Default (recommended)」
   表示清除显式设置，回到配置默认。`AgentDefaults` 增加 `model_source`，只有 `user` 的值参与覆盖。
3. **读取侧显示真实默认**：Claude 实现 `RuntimeDefaults`，由 `ANTHROPIC_DEFAULT_MODEL` →
   `ANTHROPIC_MODEL` 解析出配置默认（当前 sonnet），写入探针的 `DefaultModelID`。
   `ApplyAgentDefaults` 只在 `model_source == "user"` 时覆盖，否则保留配置默认；返回
   `default_model_source` 供 UI 区分「用户设置」与「配置默认」。无模型参数的新会话也优先用
   配置默认，而不是目录第一个（opus）。
4. **显示侧清理**：模型选择器展示「默认 sonnet（配置默认/用户设置）」；自定义模型占位符
   从 `of` 改为 `sonnet`；确认没有 `op/os/ok/of` 展示残留。

## 验收

- `go test ./...`、web 测试、`tsc --noEmit` 通过。
- 隔离实例（`XDG_CONFIG_HOME` + 备用端口）：跑完一个 haiku 会话后，`/api/agents` 的
  Claude default 仍是 sonnet，`default_model_source` 为 `config`。
- 显式选择 haiku 后 default 才变成 haiku、来源为 `user`；再选 Default 清除后回到 sonnet。
- 不 push、不重启本机服务。