# 主控面板远程把 worker 切换为 controller

> Scope IDs: G-TX（claimed 2026-11-30T09:00Z）

## 目标

在主控「管理节点」面板里对 worker/edge 节点发起交接；目标节点无需界面，自动接受并就绪；主控确认提交后目标成为 controller。

## 范围

- `server/internal/api/http_control_plane_transfer.go`：交接 create/commit/abort/list 对权威主控的同源浏览器请求开放；list 支持目标 relay token 按 instance 查询；保留 ready 继任者凭据校验。
- `server/app/transfer_poller.go`（新）：worker/edge 用现有 relay token 轮询主控 active transfer，命中自己时复用 `AcceptTransfer` 的业务逻辑，不经过 `/local/api/*` 的回环守卫。
- `server/app/server.go`：装配 poller；保留本机管理面守卫。
- `web/src/components/account/useNodeManagerPanel.ts`：发起交接、轮询状态、提交与取消。
- `web/src/components/account/NodeManagerPanel.tsx`：节点行新增「接管」入口、交接状态条与确认/取消按钮。
- `web/src/i18n/locales/{zh-CN,en-US}-workspace.ts`：精简的交接文案。
- 针对性测试：交接 API 浏览器/relay 授权、worker 轮询自动接受、前端交接流程契约。

## 验收

- worker 节点在线且有 instanceId 时显示「接管」；发起后目标无需页面即可进入 ready，主控面板出现「确认交接」；提交后旧主控降级、目标激活 controller profile 并重启。
- commit 前可取消，目标保持 worker；超时/未知状态不清 staging；commit 后不可取消。
- `/local/api/*` 的回环守卫不变；relay 转发不能调用本地管理 API。
- Go 相关包测试、typecheck、前端全量测试、build、`make check-upstream` 通过。
- 不 push、不部署、不重启任何节点。