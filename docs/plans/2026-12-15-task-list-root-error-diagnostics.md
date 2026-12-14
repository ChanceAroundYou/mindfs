# 任务详情列表：root not found 带上账户与节点线索

> Scope IDs: G-ZI（claimed 2026-12-14T17:29Z）

状态：Active
日期：2026-12-15

## 现象

- 登录态丢失（`mindfs.current_user` 没了）时，前端 `withAccountUser` 拿不到当前
  账户，`GET /api/tasks?root=...` 不带 `user=` 发出（这是既定语义：缺省回落主账户）。
- 主账户注册表里没有该项目时，`handleKanbanTasksList` 把 `ListTaskDetails` 的
  「root not found」映成裸 400 `{"error":"root not found"}`，调用方分不清是账户
  不对还是节点不对。G-QL 已给 POST 建任务路径做过同款诊断增强，读路径没跟上。

## 修复

- `handleKanbanTasksList`：`root not found` 改回 404（与 rename / remove /
  sessions-list 等读路径的既有约定一致），文案带上 root_id、user=、本机注册
  roots 与核对方向（复用 G-QL 的诊断格式）；其余错误仍 400。
- 建任务 handler 里的增强块抽成 `HTTPHandler` 方法，两个 handler 共用；
  POST 行为不变（仍 400 + 同款文案），`http_task_create_root_error_test.go` 继续绿。

## 针对性测试

- `server/internal/api/http_task_list_root_error_test.go`：未知 root 的 GET →
  404 + 账户/节点线索；普通错误仍 400。