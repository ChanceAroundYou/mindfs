# 模型来源链：重试/答复从当前 Run 图取模型，历次尝试不可变

> Scope IDs: G-YD（claimed 2026-12-11T00:55Z）

## 背景

`set_node_model` 把新模型写进当前 Run 的图（`params.model`），但重试
（`CreateRetryWorkflowNodeRun`）与答复重跑（`CreateAnsweredWorkflowNodeRun`）
创建新 NodeRun 时直接复制旧行的 `Model`。于是改模型后重试，新尝试仍用改前的
模型；历史行不可变是对的，新行却因此停在旧链路上。

冻结 Connector / `CapabilityBasis` 与答复的输入、会话续接是历史证据，必须原样
保留；只有模型档要沿当前 Run 图重新取。

## 改动

- 新尝试的 `Model` 从当前 `run.Graph.AgentProfileFor(node)` 派生（节点
  `params.model` 优先，其次 workflow defaults，空值表示 harness 默认）。
- `Agent` / `Harness` / `CapabilityBasis` 仍复制旧行；若图上的模型不属于冻结
  Connector（例如能力回退到 codex 后图里仍是 Claude 别名），保留旧行已丢弃的
  模型，不跨 harness 泄漏选择器。
- 会话侧模型校验与 dispatch manifest 统一短别名归一（`dispatch.CanonicalAlias`），
  并对 manifest 标记为不支持长上下文的 full Claude ID 拒绝 `[1m]`，与
  `dispatch.ValidateModel` 对齐。
- 不新增 CLI 模型目录调用：Claude 没有可脱离会话调用的 catalog 命令，full ID
  的静态 allowlist 与 SDK 实时目录仍是两个来源，此边界保留。

## 验收

- 定向 Go 测试：重试与答复新行取到 `set_node_model` 写入的模型；旧行不变；
  冻结 connector/`CapabilityBasis` 不变；答复会话与输入续接不变。
- workflow guard、dispatch manifest、session 校验对 default/别名/full Claude ID
  的接受与拒绝一致（full ID 的 `[1m]` 规则一致）。
- 未 push、未部署、未重启、未改生产数据。