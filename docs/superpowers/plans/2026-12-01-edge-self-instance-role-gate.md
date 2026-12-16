# 边缘客户端的本机识别：同 instanceId 的 worker 行不算 self

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-UG（claimed 2026-12-01T10:00Z）

> 状态：已实现（2026-12-01）。只本地提交，未 push、未部署、未重启任何节点。

## 症状

- 在 PC 的 Windows 边控端（WebView2，`http://127.0.0.1:7332/mindfs/`）上，节点管理里
  `pc-wsl` 行显示「边控」角色胶囊，点开看到的却是边控端自己的项目/会话；
- 同一个节点表从主控（`home`）的 web 端打开就正常 —— 说明问题在前端把哪一行认成「本机」。

## 根因（线上证据）

主控与边控端 `/api/nodes` 返回同一张表：

```json
[
  {"id":"home","role":"controller","order":1},
  {"id":"721372d9-…","name":"pc-wsl","instanceId":"pc","role":"worker","order":2},
  {"id":"97006e75-…","name":"fn","role":"worker","order":3},
  {"id":"pc","name":"pc","instanceId":"pc","role":"edge","relayUrl":"…/relay/edge-pc","remote":true,"order":4}
]
```

PC 的 WSL worker 与 Windows 边控端共用 `instance_id=pc`（relay 注册与边缘 enrollment
各写一次）。`isSelfNodeConnection` 在 id 不命中时只比 instanceId，于是边控端页面上
`pc-wsl`（order 2）先于 `pc`（order 4）被判成本机：

1. `selfLocalBase` 把它解析成页面 origin（边控端自己），探活 `/health` 拿到 `role=edge`
   —— 「边控」胶囊挂到 `pc-wsl`；
2. 数据面请求带 `nodeId=721372d9-…` 时同样绕回边控端 —— 显示边控端的内容；
3. `normalizeAndDedup` 的 `find(isSelfNodeConnection)` 也先命中 worker 行，
   默认节点/寻址跟着错；学到的角色不会纠正它（self 行跳过 learn）。

worker 不提供前端（`GET /` 403），页面不可能跑在 worker 上，所以按 instanceId
认 self 必须带角色判据。

## 修法

- `web/src/shared/selfNodeStore.ts`：`isSelfNodeConnection` 的 instanceId 分支
  在 `role=worker` 时返回 false；id 命中与角色为空的老行保持原行为。
- `web/src/services/net/nodeTableNormalize.ts`：`dedupNodesByInstance` 里合成的
  本机行不得并入同 instanceId 的 worker 行（否则本机行从列表里消失）。
- `web/src/services/platform/runtime.ts`、`web/src/app/nodeIdentitySync.ts`：
  放宽参数类型，让角色判据参与调用方约定。

## 针对性测试

`web/tests/node-registry-self-unification.test.ts` 新增两条：

- 生产表形状下 `pc-wsl` 不算本机、`getActiveNode()` 是 `pc` 行、
  `getApiBaseURL(pc-wsl)` 是自己的直连网址；
- 表里还没有本机行时，合成行不被同 instanceId 的 worker 行吞掉。

负向核对：去掉角色判据后两条都失败。

## 边界

- 不改共享节点表的数据口径（同一 instanceId 仍是同一台设备的两个角色）；
- 不改 worker 的 403 / 静态资源约定；
- 部署到边控端与重启仍需单独授权。