# 节点角色（后端）

> 范围：`server/` + `cli/`。三角色口径见 [`../../../node-roles.md`](../../../node-roles.md)；
> 前端约束见 [`../frontend/roles.md`](../frontend/roles.md)。

## 用能力而不是散落的字符串比较

`server/internal/nodeinfo` 是角色判定的唯一正文。配置读取时用
`EffectiveRole(nodeRole, controlSyncRole)` 归一（零值按 controller，兼容旧
`role=control` + `control_sync.role=edge/primary`）；业务代码用
`Role.Capabilities()` 的布尔字段（全集见 `server/internal/nodeinfo/role.go` 的
`Capabilities`，含 `ServesUI`、`AuthoritativeControlPlane`、`MirrorsControlPlane`、
`ProxiesControlPlane`、`ServesDataPlane`、`RunsRelayHub`、`DialsRelay`、
`AcceptsEnrollment`、`CanHostControlSync`、`CanBePromoted`、`PromotionNeedsSnapshot`）
或 `CanServeControlPlane()`。
新端点不要写 `if role == "worker"` 这类散落判断；能力矩阵见
`docs/multi-node-control-plane.md`。

`/health` 与 `/api/node-info` 共用 `rolePayload()`：输出
`role: controller|worker|edge`，controller 额外带 `legacyRole: "control"`。
`worker` 上 `/api/node-info` 属于控制面前缀，返回 403；这是设计，不是 bug。

## 控制面前缀整体 fail-closed

`ControlPlanePrefixes()` 供枚举（返回表副本，本身不做匹配），`IsControlPlane(path)` 作判定，判定按路径**段**
边界匹配（`path == prefix || strings.HasPrefix(path, prefix+"/")`，`server/internal/nodeinfo/role.go`）；新增控制面端点时
必须把前缀登记进去，由 `rejectControlPlaneOnWorker` 中间件统一拒绝，不能靠 handler
自己记得检查角色。已登记前缀之外的 `/health`、`/ws`、数据面与 agent 配置类端点
（`/api/agents*`）在 worker 上照常提供，否则 worker 无法执行任务。
`/api/control-plane*` 与账户绑定类端点只有权威控制面可写；edge 在线代理、离线用副本。

## 本地管理面回环守卫不可绕过

`/local/api/status|profiles|profiles/{name}/validate|profiles/activate|restart|
transfer/accept` 与 `GET /local`（含 `/local/`）全部先过 `localGuard()`：

- 写请求必须有 `X-MindFS-Local: 1` + `Content-Type: application/json`，
  且 `Sec-Fetch-Site` 只能是 `same-origin` / `none` / 空；
- RemoteAddr 必须回环，Host 必须是本机地址（防 DNS rebinding），Origin 也要本机；
- relay 转发层显式拒绝 `/local` 与 `/local/` 前缀（隧道里的 RemoteAddr/Host 可被改写）；
- worker 没有 `staticDir`，`/local` 路由必须在静态兜底前注册，不能依赖 `NotFound → 前端`；
- 页面是常量字符串，无外部依赖，设 `Cache-Control: no-store` 与
  `default-src 'none'; connect-src 'self'` 类 CSP，绝不把 token 写进 HTML。

## 新功能检查

新增角色、能力或本地管理端点时，必须同时补：能力矩阵更新、路由归属标记、
worker/edge/controller 三种角色的针对性测试，以及回环/Host/跨站三类拒绝测试。
转移过程中 `ControllerTransferGuard` 的冻结与冲突态 409 不能被新端点绕过。
