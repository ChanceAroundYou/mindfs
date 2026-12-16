# 模型档位全名化：从源头去掉 of/op/os/ok 短别名

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XC（claimed 2026-12-09T03:52Z）

## 背景

用户报告的运行时模型名异常：状态条显示 `os`，实际跑的是 Sonnet；回合结束后又恢复成
`sonnet`。上一轮在展示层按档位兜底的方案被否决：要求追查短别名来源并在源头解决，覆盖全设备。

## 根因

短别名不是 Claude CLI 的模型名，而是 MindFS 自己的家族档位内部 id：

- 2026-08-25（af0a37fc）为适配 CC Switch 切换上游，引入 `of/op/os/ok` 作为稳定档位 key，
  再由 `ANTHROPIC_DEFAULT_<TIER>_MODEL` 映射到真实上游模型。
- 这层间接本身是必要的，但短名被写进了会话、exchange、router 配置与任务节点参数，
  最终以原始字符串展示出来。全名（fable/opus/sonnet/haiku）可以承担同样的间接，
  短名已无必要。

## 目标

- 运行时、落盘记录、前端发送只使用全名；短名只作为历史输入兼容。
- 非 Claude 模型（含第三方 id、`provider::model`）不受影响。
- 不改动存量数据；旧记录的处理方式在交付说明中给出。

## 范围

- `server/internal/agent/claude`：`resolveClaudeBaseAlias` / `TierKey` / `displayToTier` /
  `canonicalClaudeModel` / `claudeModelInfo` / `ConfiguredDefaultModel`。
- `server/internal/api/usecase`：发送、创建会话、运行时模型解析统一归一。
- `server/app`：router / task 默认模型在启动时归一。
- `server/internal/agent/probe_verify.go`：默认模型 id 命中旧短名时写回目录全名。
- `server/internal/kanban`：工作流节点参数与 router `set_node_model` 归一。
- `web/src`：`resolveClaudeBaseAlias` / `claudeModelBase` 输出全名，长上下文后缀补在全名后。

## 验收

- 定向 Go 测试 + web 测试 + `tsc` 通过。
- 新增测试钉住：短名输入→全名输出；非 Claude 模型原样透传；长上下文只产生 `全名[1m]`。
- `make check-upstream` 通过（G-XC 已登记）。
- 未 push、未部署、未重启。