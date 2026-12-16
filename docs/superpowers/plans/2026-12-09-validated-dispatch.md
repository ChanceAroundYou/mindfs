# Validated dispatch：显式模型的一次性 harness 入口

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XE（claimed 2026-12-09T10:36Z）

## 背景

一次 audit 子代理没有带模型选择器，harness 的默认模型胜出，实际跑错模型。缺的是两件事：
(a) 调用点没有强制显式模型；(b) dispatch 之前没有预检。现有 Meta-Harness CLI 有
`session` / `task` 等网关命令，但没有一次性、带回执、可验证显式模型选择的 dispatch。

## 目标

新增唯一入口 `mindfs dispatch <harness> <model> <prompt>`：

- 恰好 3 个位置参数；prompt 可为 `-` 读 stdin；参数数不对 exit 2，绝不 dispatch。
- 核心不变量：没有显式模型就不可能启动任何子进程/会话。
- 预检 fail-closed：harness 可执行/端点存在、模型在显式 manifest 内、catalog 可用时
  再做 live probe、provider 凭据在场（只查存在性）。
- 通过 harness 自己的模型选择器显式传模型：Claude `--model`、Codex `-m`、MindFS
  session `model` 字段；非交互、带超时。
- 回执 JSON 含请求模型、harness 承认的 selected model、下游 reported model、child
  session id、adapter 版本、时间戳、exit code、prompt SHA-256。成功判据是 harness
  实际收到并承认显式选择器；harness 忽略选择器 exit 6。网关把别名路由到另一模型属于
  用户既有配置，只在回执记 `reported_model` + `gateway_alias`，不判失败。
- 测试用 stub 证明非法情形零子进程调用；每个本机可用 harness 做一次真实 smoke，
  回执落盘；不可用 harness 明确记 `unsupported_on_node`。

## 范围

- `internal/dispatch/`：registry、三个 adapter、manifest、runner、receipt、测试。
- `cli/cmd/agent_cli_dispatch.go` + `agent_cli_core.go`：把 `dispatch` 接进现有
  Meta-Harness CLI 分发器，不新建平行 CLI。
- `README.md` 契约/退出码/支持矩阵/扩展方式/ACP 决策；
  `docs/dispatch-acp-decision.md` 记录 ACP 评估证据。
- `scripts/dispatch-live-smoke.sh` 与 `docs/dispatch/receipts/` 真实 smoke 回执。

## 非目标

- 不改全局模型路由、proxy 映射、其它项目。
- 不 push / publish / deploy / 对外通信；只做本地 commit。

## 验收

- 缺模型/多余参数 exit 2 且 stub 记录零次调用；未知 harness exit 3；模型不在 manifest
  exit 4；selector-ignored fixture exit 6；gateway-alias fixture exit 0 且回执记录
  `reported_model` 与 `gateway_alias: true`。
- 假可执行 + catalog probe 通过，dispatch argv / API payload 含确切模型。
- `go test ./...` 通过；`make check-upstream` 通过（本计划组已登记）。
- live smoke 回执保存；最终报告列出改动文件、命令/结果、回执、unsupported harness、
  ACP 限制。