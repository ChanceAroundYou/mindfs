# `mindfs mcp` 薄壳：worker 侧的 task / workflow MCP 工具

> Scope IDs: G-XA（claimed 2026-12-08T21:26Z）

> 设计规范：[2026-12-06-meta-harness-cli-and-governance-design.md](../superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md) §2.4
> **状态**：Active（2026-12-09 用户裁定：在「CLI 是唯一执行原语」之上补一层 stdio MCP 薄壳）

## 背景

worker（wsl / fn）上的普通 harness 会话既看不到 MindFS 的看板任务，也看不到 workflow 工具：
这些能力只经 `mindfs` CLI 与 `/local/api/agent/*` 网关暴露，而多数 harness 只按 `mcpServers`
配置加载 MCP。设计文档原「一期不做 MCP server」的裁定由用户 2026-12-09 扩展：补一个最小
stdio MCP server，工具只做参数映射，执行、治理、审批、跨节点路由全部复用既有 CLI 客户端。

## 范围

1. 新增 `internal/mcpserver`：newline-delimited JSON-RPC 2.0 stdio 协议层
   （`initialize` / `ping` / `tools/list` / `tools/call`，错误码 -32700 / -32601 / -32602，
   通知静默，工具错误映射为 `isError` 结果）。
2. 新增 `cli/cmd/agent_cli_mcp.go`：`mindfs mcp` 动词；8 个工具
   `task_create` / `task_list` / `task_get` / `task_message` / `task_cancel` /
   `workflow_list` / `workflow_get` / `workflow_available`。
3. 认证不引入新密钥：沿用 CLI 已加载的 local token（`host:port` 维度）与 caller token，
   目标仍是本机回环网关。
4. 治理动作（publish / delete / terminate / schedule）刻意不暴露：MCP 客户端不能绕过
   审批确认链；`pending_approval` 以 `isError` + 完整响应体（含 `approval_id`）返回。

## 与 worker 本地 workflow 能力链的关系

worker 本地创作（G-WZ）已支持：`workflow create` 按调用方项目自动补 `root_id`（省略也不会
被误判成 global），草稿落 worker 自己的 `workflows.local.json`；草稿可直接被任务引用启动，
不必先发布。

MCP 只覆盖其中的**发现与启动**：

1. `workflow_list` / `workflow_get` 能看到本机草稿，草稿版本形如 `<id>:draft-rN`。
2. `task_create` / `task_message` 用 `workflow: "specified"` +
   `workflow_version_id: "<id>:draft-rN"` 触发该草稿。
3. 草稿的**创建、patch、发布**仍走 CLI：首次项目级发布是 L2（免审批），global 发布仍走
   审批卡；MCP 刻意不提供 `workflow create/patch-apply/publish`，避免客户端绕过治理。

## 验收

- `go test ./internal/mcpserver/ ./cli/cmd/` 绿；每个工具先 RED 后 GREEN。
- 隔离实例上用 stdio MCP 客户端跑通一条任务创建与一条 workflow 查询/触发链。
- worker 上的真实 harness 能通过 `mindfs mcp` 看到并调用工具。
- `go run ./scripts/check-upstream` 绿。