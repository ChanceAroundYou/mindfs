# 节点角色（前端）

> 范围：`web/src` + `web/tests`。节点表与三角色口径见 [`../../../node-roles.md`](../../../node-roles.md)；
> 后端判据见 [`../backend/roles.md`](../backend/roles.md)。

## 唯一来源

节点角色只能来自 `GET /health` 的 `role` 字段，经 `shared/nodeRole.ts` 的
`normalizeNodeRole()` 归一为 `controller | worker | edge | ""`：

| 原始值 | 归一结果 |
|---|---|
| `controller` / `control`（旧主控） | `controller` |
| `worker` | `worker` |
| `edge` | `edge` |
| 空串、未知字符串、取不到 | `""`（角色未确认） |

`legacyRole` 是过渡字段，前端不读；归一函数已把旧 `control` 映射掉。
`/api/node-info` 属于控制面前缀，worker 直连返回 403，**不能拿它做角色探测或探活**；
探活统一用 `/health`（能解析 JSON 即节点在线）。

## 禁止的推断

- **禁止用 `GET /` 403 推断 worker**。worker 按配置不提供静态 UI，但隔离实例里的
  edge/controller 也可能没有静态资源目录；403 只说明「这里没有 UI」，不说明角色。
  「打开网页」入口用 `/api/node-info` 的 `static` 字段（能取到时）或显式角色判断。
- **未知值不标角色**：归一结果为 `""` 时，节点徽标显示「未确认」/不显示，不能默认成
  controller 或 worker，也不能沿用上一次缓存的角色。
- 不按角色字符串决定 API 归属：`controlPath` 不带 nodeId、只打权威控制面；
  数据面用 `appPath/appURL + nodeId`。见 `docs/multi-node-control-plane.md`。
- 旁路状态逐节点拉取并增量合并；不传 nodeId 的旁路请求会静默打激活节点，
  整体替换会在节点失败时误清他人状态（`tests/cross-node-replying-state.test.mjs`）。

## 新功能检查

新增节点徽标、角色分支或「打开网页」入口时，必须覆盖 `controller|worker|edge|未知`
四种归一结果，并保留一条「`/` 403 不等于 worker」的测试。本机身份区
（`components/account/LocalIdentitySection.tsx`）只读 `/local/api/status`，不要从角色
字符串推导能力；不确定的能力显示未确认，不显示可执行按钮。
