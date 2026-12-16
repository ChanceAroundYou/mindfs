# MCP 统一、Skill 收敛与文档联动门禁 Implementation Plan

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-YQ / G-YR / G-YS / G-YT（claimed 2026-12-12T06:31Z）

**Goal:** 把 worker 侧能力面统一到 `mindfs mcp`：ACP 会话自动接入 MCP、补齐 session/schedule/node/root 工具、删除被 MCP 覆盖的域 skill（只留 `mindfs-core`）、收敛重复语义，并加一道「改功能必须联动更新文档」的门禁。

**Architecture:** MCP 薄壳（G-XA）已是「参数映射 → `agentCLIClient.Do` 网关」的零治理复制层。本计划不新增后端，只做四件事：
1. ACP 会话建立时把 `mindfs mcp` 作为 stdio MCP server 自动注入（`acp.McpServer.Stdio`）。
2. 给薄壳补 session/schedule/node/root 只读与少量动作工具。
3. 删 4 个域 skill、留 `mindfs-core`，让工具语义只在 MCP description + CLI help 一处维护。
4. 用快照/清单门禁钉住「能力面 ↔ 文档」一致。

**Tech Stack:** Go 1.26、ACP SDK（`github.com/coder/acp-go-sdk`，replace 到 yandc fork，`McpServer.Stdio`）、现有回环网关 `/local/api/agent/*`、`internal/mcpserver`。

**Spec:** `docs/superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md` §2.4（`mindfs mcp` 薄壳裁定，接入方式 `command:"mindfs", args:["mcp"]`）；G-XA 计划 `docs/plans/mindfs-mcp-thin-server.md`。

## Global Constraints（与并发工作协调）

- **不动 G-YP 正在改的文件**：`cli/cmd/agent_cli_task.go` 的 `normalizeWorkflowSelection`、workflow 选择契约、`internal/agentskills/skills/mindfs-tasks.md`、`docs/upstream-customizations.yaml`（并发会话在编辑）。涉及 workflow 选择语义的改动一律排到 G-YP 落地之后。
- 共享 worktree：只用显式 pathspec 提交自己的文件（`git commit -m "..." -- <path>`），不裸 commit，不 `git checkout` 撤别人改动。
- MCP 工具只做参数映射，全部落 `agentCLIClient.Do`；不复制治理/审批/审计逻辑；不暴露 publish/delete 等治理动作（留 CLI）。
- 本机 `sudo systemctl restart mindfs` 仅用户执行；不 push、不部署、不重启服务，除非明确要求。
- 提交用 Conventional Commits（中文），fork 定制登记 `Scope: G-XX`。
- Go 测试文件 ≤500 行硬棘轮；新测试另开文件。

## Review Focus

- 自动注入的 MCP server 启动失败时，ACP 会话不能被打断（fail-safe）。
- worker 上 `mindfs mcp` 子进程能否解析到本机网关与 token（addr / `local-cli-tokens.json` / caller token）。
- 删除域 skill 后，harness 仍能通过 MCP 工具 description / CLI help 获得能力说明。
- 文档门禁能在「加了 CLI 动词 / MCP 工具 / skill 却没更新对应文档」时变红。

---

### Task 1: ACP 会话自动接入 `mindfs mcp`（点 1）

**Files:**
- Modify: `server/internal/agent/acp/process_lifecycle.go`（`NewSession` ~150、`ResumeSession` ~192）
- Modify: `server/internal/agent/acp/importer.go:165`
- 可能 Modify: acp 工厂/调用方（把 binary 路径、addr、caller token 传进 NewSession/ResumeSession）— 执行时先读调用方确认可用上下文
- Test: `server/internal/agent/acp/mcp_autowire_test.go`（create，≤500 行）

**Interfaces:**
- Consumes: `acp.McpServerStdio{Name, Command, Args []string, Env []acp.EnvVariable}`；`os.Executable()`；daemon 的回环 addr 与 caller token。
- Produces: `McpServers` 从空 slice 变为含一个 `mindfs` stdio server；抽 `buildMindFSMCPServers(binaryPath, addr, callerToken string) []acp.McpServer` 供 NewSession/ResumeSession/importer 共用。

- [ ] **Step 1: 写失败测试** — 断言 `buildMindFSMCPServers` 返回恰一个 stdio server，`Command` 为可执行路径、`Args==["mcp"]`、`Env` 带 `MINDFS_ADDR`（caller token 存在时才带）。
- [ ] **Step 2: 跑测试确认 RED** — `go test ./server/internal/agent/acp -run TestBuildMindFSMCPServers -count=1`
- [ ] **Step 3: 实现** — 抽 `buildMindFSMCPServers`；`Command` 优先 `os.Executable()`，回退 `"mindfs"`；NewSession/ResumeSession/importer 用其结果替换空 slice。binary/addr/token 从现有配置上下文传入（执行时读调用方确定来源；拿不到 caller token 则只带 addr，token 由子进程从 `local-cli-tokens.json` 自取——`newAgentCLIClient` 已按解析出的回环地址读本机令牌）。
- [ ] **Step 4: 跑测试确认 GREEN**
- [ ] **Step 5: 提交** `feat(acp): ACP 会话自动接入 mindfs mcp (Scope: G-XX)`

**开放点（执行前定）：** acp 包在 NewSession 处能否拿到 binary 路径 / addr / caller token；若不能需在调用方线程这些值。MCP server 启动失败必须不阻断会话——确认 ACP 对 stdio MCP 失败的容忍度，必要时「探测失败则不注入」。

### Task 2: 补 session / schedule / node / root MCP 工具（点 3）

**Files:**
- Modify: `cli/cmd/agent_cli_mcp.go`（`tools()` 追加）
- Test: `cli/cmd/agent_cli_mcp_test.go`（追加用例）

**Interfaces:**
- Consumes: 现有网关端点 `/local/api/agent/sessions/*`、`/local/api/agent/schedules/*`、`/local/api/agent/nodes`、`/local/api/agent/roots`（均已存在）。
- Produces: 新工具 `session_list`、`session_get`、`session_send`、`schedule_list`、`schedule_run`、`node_list`、`root_list`（最小集：只读 + worker 需要的少量动作）。

- [ ] **Step 1: 写失败测试** — 每个新工具打对网关 path/method/body（仿现有 `runMCPToolset` 断言 `calls`/`bodies`）。
- [ ] **Step 2: RED** — `go test ./cli/cmd -run TestMCPToolset -count=1`
- [ ] **Step 3: 实现** — 每个工具是 `m.call(ctx, method, withQuery(sessionGatewayPath(...), q), body)` 的薄映射；`session_send` 映射到 session CLI `send` 用的确切端点（执行时核对 `agent_cli_session.go`）。不暴露 session delete/fork/compact 等重动作。
- [ ] **Step 4: GREEN**
- [ ] **Step 5: 提交** `feat(cli): MCP 补 session/schedule/node/root 工具 (Scope: G-XX)`

**开放点：** 工具集取最小还是全量？建议最小（read + send/run）；node/root 只读。

### Task 3: Skill 收敛到 `mindfs-core`（点 2）

**Files:**
- Delete: `internal/agentskills/skills/mindfs-sessions.md`、`mindfs-tasks.md`、`mindfs-workflows.md`、`mindfs-ops.md`
- Modify: `internal/agentskills/skills/mindfs-core.md`（指向 MCP 工具 / CLI）
- Modify: `internal/agentskills/embed_test.go`（`len(skills)` 5→1、`want` 只剩 mindfs-core、`.version` 物化 5→1）

**Interfaces:**
- Consumes: `internal/agentskills` embed；`embed_test` 的 5-skill 钉（`len(skills) != 5` → fail；`want` map；首次物化写 5 文件 + `.version`）。
- Produces: `List()` 返回 1 个 skill；core skill 说明「能力面 = `mindfs mcp` 工具 + `mindfs <cmd> --help`」。

- [ ] **Step 1: 改 `embed_test` 为新期望（1 个 skill，名 mindfs-core）确认 RED**
- [ ] **Step 2: 删 4 个域 skill、改 core 内容、改 embed 物化数 → GREEN**
- [ ] **Step 3: 提交** `refactor(skills): 能力面收敛到 mindfs-core，删域 skill (Scope: G-XX)`

**注意（与 G-YP 冲突）：** `mindfs-tasks.md` 是 G-YP Task 4 也要改的文件。本任务删它，**排到 G-YP 落地之后**，或与 G-YP 协调由一方处理。

### Task 4: 收敛重复定义（点 4）

**Files:**
- Modify: `cli/cmd/agent_cli_mcp.go`（工具 description 作为工具语义唯一来源）
- Modify: `cli/cmd/agent_cli_task.go` 的 usage 文案（把 cancel/terminate 语义写清）
- 不合并动词（见下调查结论）

**调查结论（2026-12-12，已读代码 + 网关）：`cancel` 与 `terminate` 不冗余，不能合并。**
- `cancel` → `svc.Cancel`（`service_run_moves.go`）：任务收成**终态 `cancelled`**，卡片落「已结束」。治理 L2，运行中/跨节点才 L3。
- `terminate` → `svc.Terminate`（`service_terminate.go`）：**只停当前这轮活**，任务回到 `waiting_user`（待处理），用户能接着说话，旧现场保留为证据。恒 L3。
- 二者语义不同（终态取消 vs 停一轮保留任务），`service_terminate.go` 注释已写明分工。

**方案：** 点 4 的「收敛」不是砍动词，而是**把语义差异写清楚、消灭重复定义**：删 skill（点 2）后，语义只在 MCP description + CLI usage 一处维护；把 cancel/terminate 的分工写进 usage 与 MCP `task_cancel` 描述（并注明 `terminate` 是「停一轮、任务保留」，MCP 最小集不暴露它，留 CLI）；workflow 的 validate/apply 是安全对，保留但在一处说明。**不为简化而砍有独立语义的动词。**

- [x] **Step 1: 调查 cancel/terminate 语义** — 已完成，结论「不冗余、保留」。
- [ ] **Step 2: 把分工写进 usage + MCP `task_cancel` 描述；不合并动词。**
- [ ] **Step 3: 提交** `docs(cli): 写清 cancel/terminate 分工，收敛重复语义 (Scope: G-XX)`

### Task 5: 文档联动门禁（点 5）

**Files:**
- Create: 快照/清单测试（`cli/cmd/surface_inventory_test.go` 或 `internal/agentskills` 侧，create，≤500 行）
- Create: golden 清单文件（canonical inventory：CLI 动词、MCP 工具名、skill 名）
- Modify: `AGENTS.md` / `docs/agent/rules/` 加一条「改能力面必须同步文档」规则

**方案（推荐）：快照/清单门禁。** 一个测试把「MCP 工具名集合 + CLI 子命令集合 + skill 名集合」与一份已提交的 golden 清单比对；任何能力面变化而 golden 未更新 → 红。开发者改功能时必须同步更新 golden（= 强制文档联动）。比 check-upstream 的锚点机制更直接针对「能力面 ↔ 文档」。

- [ ] **Step 1: 写失败测试** — 造一个能力面与 golden 不一致的场景，验证门禁能失败（变异验证）。
- [ ] **Step 2: 生成 golden 清单（当前能力面）→ GREEN**
- [ ] **Step 3: 在 AGENTS.md / rules 写明规则**
- [ ] **Step 4: 提交** `test(gate): 能力面与文档联动门禁 (Scope: G-XX)`

**开放点：** 门禁形态——快照清单（推荐）vs 扩展 check-upstream 锚点 vs CI diff 检测。建议快照清单，最机械、最可维护。

### Task 6: 登记定制与总验证

**Files:** `docs/upstream-customizations.yaml`（新增组，锚点 + 针对性测试表）

- [ ] **Step 1:** `scripts/scope-id claim` 领取 Scope ID（执行开始时；并发会话也在 claim，原子预留安全）。
- [ ] **Step 2:** 登记各组（auto-wire、新工具、skill 收敛、门禁）+ 针对性测试。
- [ ] **Step 3:** 全量 `go test ./cli/cmd ./server/internal/agent/acp ./internal/agentskills`、`make check-upstream`、行数棘轮。
- [ ] **Step 4:** 提交 `chore(upstream): 登记 MCP 统一定制`。不 push、不部署、不重启。

## 排序与 G-YP 协调

- **可先做（不碰 G-YP 文件）：** Task 1（acp 自动接）、Task 2（MCP 补工具）、Task 5（门禁）、Task 6 登记。
- **排到 G-YP 落地后：** Task 3 删 `mindfs-tasks.md`（G-YP Task 4 也改它）、Task 4 中涉及 workflow 选择 / `agent_cli_task.go` 的部分。
- **共享 worktree：** 每步只提交自己的文件；manifest 由并发会话在编辑，Task 6 登记前确认对方已提交或协调。

## 验证

- 定向：`go test ./server/internal/agent/acp -run 'TestBuildMindFSMCPServers|TestMCP' -count=1`；`go test ./cli/cmd -run 'TestMCPToolset|TestSurfaceInventory' -count=1`；`go test ./internal/agentskills -count=1`。
- 全量：`go test ./cli/cmd ./server/internal/agent/acp ./internal/agentskills ./server/internal/api -count=1`。
- 门禁：`make check-upstream`、行数棘轮。
- 端到端（隔离实例，不动生产）：起一个 worker 会话，确认 `mindfs mcp` 被注入、`tools/list` 含新工具、删 skill 后 harness 仍能描述能力。

## 边界

- 只动 worker 侧能力面与文档门禁；不改后端治理/审批/审计逻辑，不新增任务 API。
- 不暴露 publish/delete 等治理动作给 MCP。
- 不 push、不部署、不重启服务；本机 `sudo systemctl restart mindfs` 仍只由用户执行。
- 与 G-YP 的 workflow 选择契约冲突处一律排后，不自行拍板覆盖。