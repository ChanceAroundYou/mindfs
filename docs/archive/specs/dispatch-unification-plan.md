# Dispatch 与 Session 统一收束方案

> 状态：路线 D 已最终收口（P1–P6）。三个 harness 只保留 Turn 执行路径，旧 argv/HTTP adapter 与 `MINDFS_DISPATCH_ENGINE` 回退开关已删除，见 4.3.6。
> 日期：2026-12-10
> 证据基线：`ec29d96a`（含 P0 显式模型校验）
> 范围：`internal/dispatch`、`server/internal/dispatchjob`、session/turn 层（`server/internal/api/usecase`、`server/internal/api/appcontext_workflow.go`、`server/internal/session`）、workflow 引擎（`server/internal/kanban`）、CLI/MCP 入口

## 0. 结论先行

**推荐路线 D：dispatch 调用 session 能力。** session/turn 层作为唯一执行引擎；`internal/dispatch` 退化为协议外壳（解析、模型目录、预检、回执、退出码），执行统一委托给 Turn 原语。一次性 dispatch、跨节点 job、workflow 节点、MCP 调用都只是 Turn 的不同使用方式，不再各有一套执行实现和模型表。

不选路线 S（session 基于 dispatch）的理由不是方向错误，而是代价与收益不匹配：那要求把全系统最重、最耦合的状态子系统（会话持久化、流式事件、pending/身份、取消、子代理）搬进一个给 CLI 复用的包，为 CLI/MCP 并不需要的会话语义付出 2 倍以上工作量和最高风险面。

也不保留 `foundation-assessment.md` 的方案 B（分层共存）：B 下三条执行路径继续各自演化，模型回落只是已经暴露的症状；每新增一项能力（取消、回执、worktree、流式）都要实现两到三遍，漂移是结构性的，不是偶发的。

## 1. 现状：三层执行面与已发生的漂移

### 1.1 session/turn 层（事实上的核心）

| 能力 | 证据 |
|---|---|
| 会话持久化（SQLite WAL）、流式事件、pending/turn 身份 | `server/internal/api/usecase/session_send.go:17` `SendMessage` |
| 会话内工作目录（worktree 等外部准备好的运行时根） | `SendMessageInput.RuntimeRootPath`（`usecase/session.go:137`） |
| 取消，超时由会话层自带 | `usecase/session.go:320` `CancelSessionTurn` |
| workflow 节点绑定会话、执行回合、取消 | `server/internal/api/appcontext_workflow.go:57/158/247` |
| 模型归一（短名 → 规范名） | 会话/任务侧复用 `claude.CanonicalModel` |

workflow 引擎不导入 `internal/dispatch`（P0 之前），通过 `RunWorkflowNodeAttempt`（`server/internal/kanban/workflow_executor.go:17`）→ `AppContext.RunWorkflowNode` → `SendMessage` 使用这一层。worktree 生命周期、验收门、DAG 驱动都在 kanban，不在执行引擎里。

### 1.2 `internal/dispatch`（一次性执行 + harness 适配器）

- 契约：`types.go` 定义退出码 0–8、`Receipt`、`Invocation`；`dispatch.go:192` `Execute`。
- 三个适配器：`claude`/`codex` 直接起子进程；**`mindfs` 适配器已经是「dispatch 调 session」**——它走 HTTP 调 `/api/sessions`、`/sessions/{key}/messages`、`/turns/{id}/wait`、会话详情读回模型（`adapter_mindfs.go:95/123/290/148`）。
- 无会话延续、无取消（一次性同步等待，`DefaultTimeout` 10 分钟）、回执由适配器解析 harness 输出拼装。

### 1.3 `server/internal/dispatchjob`（跨节点 job）

- 目标节点持有 harness、凭据与模型目录，因此预检和执行都在目标端；job 异步、内存态、TTL 回收、长轮询。
- 目标端执行仍调用 `dispatch.Execute`（`RunLocal` → `Service.Submit`）。
- 无 Cancel；在跑 job 使用 `context.Background()`，节点重启即丢（现状，非本方案新增问题）。

### 1.4 漂移证据（为什么必须收束，而不是再打补丁）

1. workflow 节点空模型静默回落 harness 默认，直到 P0（`ec29d96a`）才在节点边缘拦住。这是「执行引擎有两套、模型解析有三套」的症状：同一语义要在 dispatch 白名单、workflow 默认档、会话模型归一各实现一遍。
2. 取消、回执、流式在 session 层有、dispatch 层没有；跨节点 job 又各自补了一半。任何能力缺口都只能逐层补，无法一次生效。
3. P0 的 guard 是边缘校验：它挡住了本次症状，但下一次新增执行入口仍会绕开。

## 2. 目标原语：Turn

收束后的唯一执行单元。一次性与有状态只是它的两种使用方式。

| 字段 | 语义 |
|---|---|
| root / runtime root | 项目根与本次实际工作目录（worktree 由调用方准备） |
| session key | 可选；缺省为一次性隐藏会话 |
| agent / harness | 必需 |
| model | **必需且必须在白名单内**，解析走唯一模型目录 |
| prompt / 附件 | 本次回合输入 |
| timeout / cancel | 每次回合可取消，超时由引擎有界执行 |
| sender / effort / fast | 与现有 `SendMessageInput` 对齐 |

| 输出 | 语义 |
|---|---|
| status | `ok` / `fail` / `canceled` / `unknown` |
| reply text | 最终文本 |
| reported model + usage | 实际送达模型与用量（回执据此生成） |
| turn id / session key | 可追踪身份 |

使用方式：

| 入口 | Turn 形态 | 外层职责 |
|---|---|---|
| `mindfs dispatch`（CLI） | 一次性隐藏会话 | 解析、预检、回执、退出码 |
| MCP 工具调用 | 一次性或绑定已有会话 | 工具契约、参数校验 |
| workflow 节点 | 持久会话（NodeRun 绑定） | worktree、验收门、DAG、重试 |
| 跨节点 job | 排队的一次性会话 | job store、长轮询、节点鉴权、TTL |

## 3. 路线 S：session 基于 dispatch

把会话建模为 dispatch 的有状态形态：会话延续、流式、取消、pending 都进 `internal/dispatch`（或拆出的 `internal/agentrun`），server 只做适配。

### 3.1 改造点（按模块）

| 模块 | 改动 |
|---|---|
| `internal/dispatch` | 新增会话存储、事件流、pending/turn 身份、取消与超时、子代理管理；`Execute` 扩展为 RunTurn |
| `server/internal/session` | 会话管理/持久化下沉到 dispatch 或改为 dispatch 的存储实现 |
| `server/internal/api`（WS、HTTP） | 全部 handler 改为消费 dispatch 会话事件；turn 身份与前端状态映射 |
| `server/internal/api/usecase` | SendMessage 变为 dispatch.RunTurn 的薄包装 |
| `server/internal/kanban` | 不变（worktree/验收仍在外层） |
| `server/internal/dispatchjob` | 改为 dispatch 会话的排队形态 |
| CLI/MCP | 直接获得完整会话语义（但当前并不需要） |

### 3.2 迁移与风险

- 迁移路径：先双写事件（dispatch 事件 = 现有 WS 事件），再切读，再删旧路径。切换窗口内两套状态必须一致，WS 协议不能变。
- 主要风险：会话子系统承载 UI 状态、子代理、pending 灯、SQLite 迁移与恢复逻辑；下沉会触碰主产品路径上最多的回归面。依赖方向没问题（根 `internal` 可被 server 导入），但代码搬移规模大、review 面广。
- 回退：按阶段可回退，但切开读/写的那一刻回退要同时回滚数据形态，成本高。
- **工作量估计：40–55 人日（单人，含测试与回归）**；收益是 CLI/MCP 原生会话，而它们当前不需要。

## 4. 路线 D：dispatch 调用 session 能力（推荐）

### 4.1 目标形态

```
CLI / MCP / 跨节点 job / workflow 节点
                │
     dispatch 协议外壳（parse / 模型目录 / preflight / receipt / 退出码）
                │  TurnRequest
          Turn 引擎（唯一执行实现）
                │
   session manager（持久化、流式、取消、身份）
                │
        agent pool → claude / codex / mindfs 会话
```

- **一套执行实现**：只有 session/turn 引擎真正启动 harness。
- **一套模型目录**：`internal/dispatch/manifest.go` 作为唯一 allowlist；会话归一函数复用同一张表；P0 的 workflow 节点校验改为调用引擎的同一个解析器（保留「节点执行前失败」的时机，去掉第二张规则表）。
- **`internal/dispatch` 保留**：CLI 的退出码与回执是外部契约，且跨节点要传递目标端裁决，这层协议外壳不能塞进会话层。被删掉的是 adapter 里的第二套执行与模型解析，不是契约本身。
- **`dispatchjob` 保留**：它是跨节点传输/排队层，不是执行引擎别名；工作单元从 `dispatch.Execute` 改为 Turn。

### 4.2 改造点清单（按模块）

| 模块 | 改动 | 说明 |
|---|---|---|
| `internal/dispatch/types.go` | 新增 `TurnRunner` 端口与 `TurnRequest/TurnResult` | 纯接口，禁止导入 `server/*`；用注入避免反向依赖 |
| `internal/dispatch/dispatch.go` | `Execute` 改为「预检 → TurnRunner → 拼回执」 | 退出码/回执 JSON 不变 |
| `internal/dispatch/adapter_claude.go` / `adapter_codex.go` | 删除直接起子进程的执行 | harness 输出解析（reported model）迁入引擎侧适配 |
| `internal/dispatch/adapter_mindfs.go` | 收敛为「引擎的 HTTP 传输」或直接删除 | 其行为已是 Turn 的远端形态 |
| `server/internal/api`（turn 层） | 新增一次性隐藏会话模式；实现 `TurnRunner` | 复用 SendMessage/CancelSessionTurn；隐藏会话不进 UI 列表、按 TTL 回收 |
| `server/app` | 构造并用真实引擎注入 dispatch | `cli/cmd` 已导入 `mindfs/server/app`（`startup.go:11`），CLI 进程内可拿到同一引擎 |
| `server/internal/dispatchjob` | `Submit` 改为提交 Turn；新增 Cancel；job 状态由 turn 状态投影 | 长轮询、节点令牌、TTL 语义不变；`context.Background()` 换成 job 可取消 ctx |
| `cli/cmd/agent_cli_dispatch.go` / `agent_cli_mcp.go` | 只保留解析与输出 | 外部 flag、退出码、回执字段不变 |
| `server/internal/kanban` | 模型解析改调唯一目录 | worktree/验收/DAG 不动；P0 guard 保留位置、换数据源 |
| 测试 | 新增「dispatch 回执 × 引擎模型」对照矩阵 | 复用现有 `dispatch_test.go` 场景 |

### 4.3 迁移与兼容策略

| 阶段 | 内容 | 兼容性 | 验收 |
|---|---|---|---|
| P0（已完成，`ec29d96a`） | workflow 节点显式模型校验 | 行为收紧不影响既有合法运行 | 单测 + 全量 `go test ./...` |
| P1（已完成，见 4.3.1） | 定义 Turn 端口；引擎实现一次性隐藏会话；mindfs harness 与旧 adapter 并行对照 | CLI/MCP 契约不变；两实现回执逐字段对比 | 现有 dispatch 测试矩阵 + 回执对照测试 |
| P2（已完成，见 4.3.2） | 默认切换确认；dispatchjob 提交 Turn + Cancel + 运行中回收；隐藏会话 TTL | 跨节点接口与状态字符串不变 | 取消/超时/回收单测 + 既有跨节点测试 |
| P3（已完成，见 4.3.3） | claude/codex 切到 Turn；旧 adapter 保留为回退 | 注册表键/退出码/manifest 不变；回执语义字段一致 | 三 harness 回执对照 + 开关/注册表/预检测试 |
| P4（已完成，见 4.3.4） | workflow/会话共用唯一模型目录；文档与 `Scope: G-XE` 登记 | 无行为变化 | `make check-upstream` |

- **跨节点 job 归到哪**：归 Turn 的「排队一次性会话」形态；`dispatchjob` 仍是节点间的传输与鉴权边界，不合并进引擎。
- **CLI 离线模式（最终决定）**：`mindfs dispatch` 不再在 CLI 进程内执行 harness，而是把请求交给本机守护进程的 `/local/api/agent/dispatch?node=local`，由 Turn 引擎执行；MCP 的本地 dispatch 走同一路径。代价是 dispatch 现在要求守护进程在运行（此前无守护进程时走旧 argv/HTTP adapter）。CLI 的 cwd 通过请求体的 `work_dir` 传给守护进程，保持「在用户当前目录执行」的语义；跨节点请求不带 `work_dir`。未采用计划原文的「CLI 进程内起轻量 app 实例」。
- **回退**：已无。旧 adapter、`dispatch.Registry()` 与 `MINDFS_DISPATCH_ENGINE` 开关在 P6 删除。

#### 4.3.1 P1 实施记录与实际偏差

落地内容：

- **Turn 端口**：`internal/dispatch/turn.go` 定义 `TurnRequest` / `TurnResult` / `TurnRunner` 与 `NewTurnError`。端口只含 socket，不依赖 `server/*`。
- **引擎实现**：`server/app/turn_runner.go` 用本进程已链接的 `usecase.Service`（`Registry: ctx`）建一次性会话、同步 `SendMessage`、回读会话记录模型；`PreflightTurn` 复用 prober 的 agent 状态与 manifest 解析。
- **适配器**：`internal/dispatch/adapter_turn.go` 的 `MindFSTurnAdapter` 保持注册表键 `"mindfs"`、manifest、退出码与状态 token 不变；注册表注入点仍是 `dispatchjob.Options.Registry`。
- **一次性隐藏会话**：新增 `session.TypeDispatch`，与 `TypeRouter` 一起由 `session.Hidden()` 和 `HiddenSessionTypesSQL` 统一排除出列表/计数/元数据/搜索/广播；按 key 的 `Get` 仍可读，回执靠它核对子会话。
- **开关**：`server/app/dispatch_jobs.go` 在有 `AppContext` 时把 `"mindfs"` 换成 Turn adapter；`MINDFS_DISPATCH_ENGINE=legacy|http|off` 让整个注册表回到旧 HTTP 路径，无配置迁移。

与计划的偏差（均为 P1 范围内的收窄，不改外部契约）：

- **P1 只切换 mindfs harness**。计划原文写 claude/codex 也经 Turn，实际它们保留原生二进制 adapter，P2 再切。原因：用户 P1 指令明确针对 mindfs adapter，且 claude/codex 的 Turn 化需要各自处理 harness 启动参数与模型目录，放入 P2 和默认切换一起做。
- **默认路径按进程能力选择**，而非全局默认 Turn：有进程内引擎（守护进程/目标节点侧）时 mindfs 走 Turn；没有引擎的 CLI 进程自动落回旧 HTTP adapter。`legacy` 开关可强制全量回退。
- **隐藏会话暂未做 TTL 回收**，只做可见性隔离；DB 里会留存到常规清理。P2 与 job 生命周期一起补。（P2 已补，见 4.3.2）
- **取消/超时语义**：Turn 路径把 `DeadlineExceeded` 映射为退出码 1 + `dispatch_timeout`，`Canceled` 映射为退出码 1 + `dispatch_failed`，与旧 adapter 一致；旧 dispatch 本身仍无主动取消入口。

验证（均为 `go test` 覆盖）：`internal/dispatch/adapter_turn_test.go` 做新旧回执逐字段对照（模型字段、`underlying_agent`、`gateway_alias`、退出码、状态）、无 HTTP 运行、超时/取消、模型不匹配、无引擎 preflight 失败；`server/internal/session/manager_dispatch_visibility_test.go` 钉住隐藏会话不出现在列表/计数/元数据/搜索；`server/app/dispatch_jobs_test.go` 钉住开关解析、注册表注入与 root 解析；`server/internal/dispatchjob` 既有测试覆盖跨节点 job 路径（默认 nil 注册表 = 旧路径）。

#### 4.3.2 P2 实施记录与实际偏差

落地内容：

- **默认切换**：mindfs harness 在有进程内引擎时默认走 Turn 已在 P1 生效，P2 用 `server/app/dispatch_jobs_test.go` 与 `internal/dispatch/adapter_turn_test.go` 把「默认 Turn / `MINDFS_DISPATCH_ENGINE=legacy|http|off` 回退 / 回执字段一致」锁死，未再改默认路径。
- **dispatchjob Cancel**：`dispatchjob.Service.Cancel(job)` 取消 job context 并标记 `canceled`；`POST /api/dispatch/jobs/{job}/cancel` 暴露给节点间调用；取消后的 job 仍走正常收口（`status=completed`、`canceled=true`、回执状态 `dispatch_failed`），`JobView` 只新增可选 `canceled` 字段，既有状态字符串不变。
- **取消向下传导**：`server/app/turn_runner.go` 监听 Turn context，取消/超时时调用 `usecase.CancelSessionTurn` 中断底层回合，不再只关读循环；origin 侧 `dispatchjob.RunLocal/RunRemote` 在 ctx 结束时分别调用 `Service.Cancel` 与目标节点 cancel 端点，Ctrl-C 不再留下无人查询的远端 turn。
- **运行中回收**：`Service` 的维护逻辑（Submit/Get 时触发）回收超过 `job timeout + 30s` 仍在跑的 job（取消 context、按失败收口、不伪造回执）；存储满且全是运行中 job 时拒绝新提交，不再无限增长。
- **隐藏会话 TTL**：`server/app/dispatch_session_sweeper.go` 每 5 分钟扫描一次（首轮 1 分钟），按 `dispatchjob.DefaultTTL`（10 分钟）删除过期的 `TypeDispatch` 会话；本节点有任意回合在跑时跳过整轮，避免删到正在写入的转录。进程重启遗留的孤儿 dispatch 会话走同一路径回收。`session.Manager.PurgeByTypeBefore` 复用正常删除路径（转录、aux、块流、绑定一起清）。

与计划的偏差：

- **claude/codex 仍未切 Turn**：P1 记录里写「P2 再切」，实际 P2 未做。原因：两者 manifest 条目不带 `Agent`，且短名与 prober 目录的对应关系需要单独的 Turn 预检/模型校验层；放进删除旧 adapter 的 P3 一起验证更稳。P2 的默认切换仅覆盖 mindfs harness。
- **P2 没有做隔离实例跨节点 smoke**：验收改为服务层与 HTTP 层单测（取消、超时、回收、TTL、origin 取消传导）。跨节点真实链路留到 P3/P4 之后按既有 `deploy-all` 流程验证，避免 P2 触碰线上进程。
- **TTL 与 job 生命周期是「同窗同值」而非共享状态**：会话清理与 job 淘汰各自独立触发，只共用 `DefaultTTL` 这个常量；这样进程重启后孤儿 job 消失但隐藏会话仍能被扫掉。

验证：`server/internal/dispatchjob/service_cancel_test.go`（Cancel、超时映射 `dispatch_timeout`、孤儿运行中回收、容量拒绝、RunLocal/RunRemote ctx 取消传导）、`server/internal/api/http_dispatch_jobs_test.go`（cancel 端点 200/404）、`server/internal/session/manager_purge_test.go`（只删过期 dispatch、skip 生效、可见会话不动）、`server/app/dispatch_session_sweeper_test.go`（TTL 清理与空 context）。

#### 4.3.3 P3 实施记录与实际偏差

落地内容：

- **三个 harness 默认走 Turn**：`server/app/dispatch_jobs.go` 的 `dispatchRegistry` 把 `claude`、`codex`、`mindfs` 三个注册表键都替换为 `dispatch.TurnAdapter`；`MINDFS_DISPATCH_ENGINE=legacy|http|off` 仍返回 nil，让 `dispatchjob.NewService` 落回 `dispatch.Registry()` 的旧 argv/HTTP adapter，旧路径可对照。
- **通用 Turn adapter**：P1 的 `MindFSTurnAdapter` 泛化为 `TurnAdapter{Harness, Runner}`；`Name()` / `Manifest()` / `Preflight` / `Dispatch` 都按 Harness 取 manifest 与错误文案，`dispatch_invocation` 变为 `turn://<harness>/<session>`。注册表键、退出码、回执字段名不变。
- **manifest 带 Agent**：`claudeManifest` 每条补上 `Agent: "claude"`（codex/mindfs 原本就有），并新增 `dispatch.ResolveHarnessModel(harness, model)` 统一解析条目的底层 agent；P1 的 `ResolveMindFSModel` 由其取代并删除。
- **harness 预检层**：`server/app/turn_runner.go` 的 `PreflightTurn` 按 `TurnRequest.Harness` 解析 manifest、选 agent、查 prober 状态；`RunTurn` 在 `Agent` 为空时也从 manifest 反解，避免直接调用者打开空 agent 的会话。
- **模型可用性策略对齐旧 adapter**：`catalogAllowsModel` 对 codex/mindfs 要求 prober 目录精确命中（等价旧 `codex debug models` / mindfs HTTP 预检）；claude CLI 没有目录命令，manifest 即白名单，仅在 prober 有模型列表时做家族容错检查（`sonnet ↔ claude-sonnet-5`），目录为空时交运行时判定，与旧 adapter 的「先执行、后核对 self-report」一致。

与计划的偏差：

- **没有删除旧 adapter**：计划原文把 P3 定为「删除 claude/codex/mindfs 旧 adapter 执行路径」，本轮按用户指令保留 `MINDFS_DISPATCH_ENGINE` 回退与旧路径对照，删除推迟到回退开关不再需要时另行确认。`dispatch.Registry()` 仍是旧实现，供回退与 CLI 使用。
- **CLI 无守护进程路径仍用旧 adapter**：`mindfs dispatch` 在本地（`--node local` 或无守护进程）直接调用 `dispatch.Run` 且不注入注册表，走旧 argv/HTTP adapter；计划里的「CLI 进程内起轻量 app 实例执行 Turn」未在本轮落地，守护进程/目标节点侧已全部是 Turn。
- **回执的传输类字段按引擎记录**：`dispatch_invocation`（`turn://…`）、`selected_model_source` / `reported_model_source`（引擎会话记录来源）、`credentials_source`（`mindfs.agent.<agent>.available`）、`catalog_probe`（prober 路径）与旧 argv adapter 的对应字段文本不同；模型、agent、版本、状态、退出码、`gateway_alias` 等判定字段逐字段一致。预检失败时引擎用 `unsupported_on_node`（未安装/不可用）与 `unsupported_model`（不在目录），旧 argv adapter 的凭据缺失用 `preflight_failed`；退出码相同（5/4），状态 token 文本不完全逐字一致。

验证：`internal/dispatch/adapter_turn_test.go` 新增 claude/codex 的旧–新回执对照（模型/agent/版本/状态/退出码/`gateway_alias`）、`dispatch_invocation`、按 harness 的 manifest 拒绝（claude 拒 codex 模型、codex 拒 claude 别名、mindfs 拒 claude 全名）与 `ResolveHarnessModel` 的 agent 映射；`server/app/dispatch_jobs_test.go` 钉住三 harness 都换成 `*dispatch.TurnAdapter`、legacy 开关仍回退整体注册表，并覆盖 `catalogAllowsModel` 的 claude 家族容错 / codex、mindfs 精确命中策略。

#### 4.3.4 P4 实施记录与实际偏差

落地内容：

- **唯一别名表**：`internal/dispatch/manifest.go` 导出 `CanonicalAlias` 与 `IsModelAlias`；manifest 校验（`Validate`、`ResolveHarnessModel`）与 `adapter_mindfs.go` 都改为调用它，包内不再有第二份 of/op/os/ok 映射。
- **会话归一复用同一张表**：`server/internal/agent/claude` 的 `resolveClaudeBaseAlias`、`TierKey`、`displayToTier`、`isClaudeAliasModel` 不再各自维护 switch，改为委托 `dispatch.CanonicalAlias` / `dispatch.IsModelAlias`；`TierKey` / `displayToTier` 保留小写化，`isClaudeAliasModel` 保留 `[1m]` 剥离与 `default` 放行。workflow 节点校验在 P0 已调用 `dispatch.ValidateModel`，本轮无需再改，P4 后 workflow 与会话两条路径读的是同一张表。
- **文档与登记**：本文件补 P4 状态与本节；`docs/upstream-customizations.yaml` 的 G-XE 组补登本轮新增的 dispatch 导出函数锚点与跨包复用测试。

与计划的偏差：

- **无行为变化**：别名映射、大小写与 `[1m]` 处理与既有实现完全一致，测试逐项对照；唯一的差异是代码里只剩一份表。
- **没有删除旧 adapter**：与 P3 相同的边界，删除仍以回退开关不再需要为前提另行确认。
- **CLI 无守护进程路径维持旧 adapter**：P3 记录的偏差继续成立，不在 P4 范围。

验证：`internal/dispatch/dispatch_test.go` 钉住 `CanonicalAlias` / `IsModelAlias` 的映射与大小写语义；`server/internal/agent/claude/session_models_test.go` 钉住会话归一（`CanonicalModel` / `TierKey` / `displayToTier` / `isClaudeAliasModel`）与 dispatch 表逐项一致；`make check-upstream` 绿。

> 上两条在本轮 P6 收口时解除：旧 adapter 已删除，CLI 无守护进程路径改走本机守护进程的 Turn 引擎（见 4.3.6）。

#### 4.3.5 P3/P4 升级后发现的跨节点差异与修复

P4 后把 pc-wsl/fn 升到同版并做跨节点冒烟，发现 Turn 路径与旧 adapter 有两处行为差异（均已修复）：

- **回执语义丢失**：Turn 路径原先对所有 harness 都回填会话记录值（`mindfs.session.model`），网关改写请求模型时回执会把它抹成请求值，`gateway_alias` 永远为 false。现在 claude/codex 的会话把 harness 自报模型经 `MessageComplete.ModelReport` 带出（claude：init 选择器 + 转录 `assistant.message.model`，兜底 `result.modelUsage`；codex：rollout `provenance.model`），Turn 用它们组装 selected/reported；mindfs harness 维持记录值语义。回执比对仍在 `dispatch.Execute` 完成：harness 忽略选择器 → 退出 6，网关改写 → `gateway_alias: true` 且退出 0。
- **远程免 `--root` 失败**：远程请求不带 workdir 时，Turn 预检要求 daemon cwd 精确命中注册根，`mindfs dispatch --node <n> …` 因此退出 5。现在 claude/codex 在无显式 root 时回退旧 adapter 的默认根策略：cwd 精确命中 → 最近祖先根 → 首个注册根，harness 仍在 daemon cwd 运行（`RuntimeRootPath`）；带 `--root` 行为不变；mindfs harness 仍要求目标端已注册 root（与 `cross-node-design.md` 一致）。

验证：`server/internal/agent/claude/session_model_report_test.go`、`server/internal/agent/codex/session_model_report_test.go`（自报模型来源与兜底）、`server/app/dispatch_jobs_test.go` 的 `TestApplyReceiptModelRestoresHarnessSemantics`（gateway_alias 回执映射）与 `TestResolveTurnRoot`（免 root 回退、mindfs 严格、显式 root 不变）。

#### 4.3.6 P6 最终收口：删除旧实现

- **删除**：`internal/dispatch/adapter_claude.go`、`adapter_codex.go`、`adapter_mindfs.go`（argv/HTTP 旧 adapter）、`probe.go`（旧 ingest 探针）、`runner.go`（`ExecRunner`），以及只服务旧路径的 `Env`/`DefaultEnv`/`Runner`/`RunSpec`/`RunResult`、`Globals`、`AdapterOptions` 的 MindFS/凭据字段与 `dispatch.Registry()`。
- **注册表固定 Turn**：`server/app/dispatch_jobs.go::dispatchRegistry` 直接构造 `claude`/`codex`/`mindfs` 三个 `TurnAdapter`，不再调用 `dispatch.Registry()`；`MINDFS_DISPATCH_ENGINE` 解析删除。无 workspace（`ctx.Dirs == nil`）时注册表为 nil，`dispatch.Execute` 以 `preflight_failed`（退出 5）fail-closed，而不是回退旧实现。
- **CLI/MCP 本地路径**：见 4.3「CLI 离线模式（最终决定）」——统一走本机守护进程 `/local/api/agent/dispatch?node=local`，请求体新增可选 `work_dir`（仅 `RootID` 为空时使用），跨节点请求不带。
- **测试**：`internal/dispatch` 保留并重写 Turn 路径用例（回执契约、manifest 校验、gateway_alias、模型不匹配退出 6、超时/取消状态、免 root、无注册表 fail-closed）；`server/app/dispatch_jobs_test.go` 删除回退开关用例，钉住三键均为 `TurnAdapter`；CLI/MCP 测试改为钉住 `node=local`、`work_dir` 与目标裁决透传。
- **验证**：`go build ./...`；`go test ./internal/dispatch/... ./server/internal/dispatchjob/... ./server/app/... ./server/internal/api/... ./cli/cmd/...`；`make check-upstream` 绿。

### 4.4 风险与对策

| 风险 | 对策 |
|---|---|
| 一次性 dispatch 多出引擎启动/DB 成本 | 隐藏会话默认不落历史、按 TTL 回收；测量 P1 冷启动，必要时进程内复用 app 实例 |
| 回执字段与旧 adapter 不一致 | 保留 harness 侧 reported model/usage 解析；P1 做逐字段对照，差异作为门禁 |
| 取消语义新增（旧 dispatch 无取消） | 纯增量；CLI 保持同步等待，job 增加 Cancel 端点 |
| 隐藏会话与用户会话冲突 | 独立 session type + 保留键前缀，不进入会话列表/推送 |
| workflow 回归 | worktree、验收、DAG 留在 kanban；引擎只换执行与模型解析 |
| 依赖方向反转 | `internal/dispatch` 只依赖注入的 `TurnRunner` 接口；加导入守卫测试禁止 `server/*` |
| 节点重启丢在跑 job | 现状保持（内存态 TTL），收束不扩大也不修复该边界 |

- **工作量估计：18–24 人日（单人，含测试与回归）**；P1 约 6–8，P2 约 4–5，P3 约 3–4，P4 约 2–3，加对照与 live 验证 3–4。

## 5. 路线对比与推荐理由

| 维度 | 路线 S（session 基于 dispatch） | 路线 D（dispatch 调 session，推荐） |
|---|---|---|
| 唯一执行实现 | 是 | 是 |
| 唯一模型目录 | 是 | 是 |
| 搬动主产品路径 | 会话/WS/持久化整体下沉 | 不动，只在引擎上开一次性入口 |
| CLI/MCP 外部契约 | 需重新映射 | 原样保留 |
| 回归面 | 最大（UI、pending、子代理、DB） | 集中在 dispatch 与 job |
| 工作量 | 40–55 人日 | 18–24 人日 |
| 回退成本 | 高（数据形态切换） | 低（阶段独立） |

**推荐 D**：

1. session/turn 层已经是唯一同时具备连续性、取消、流式、身份的引擎，主产品路径全靠它；收束应以它为核心，而不是把它搬走。
2. `mindfs` adapter 已经证明「dispatch 经会话执行」可行且有现成协议面；这是把偶发桥接变成唯一路径，不是新造。
3. `cli/cmd` 已链接 `server/app`，进程内可得引擎，不存在依赖方向或打包上的阻碍。
4. 路线 S 的唯一净收益是 CLI 原生会话，而 CLI/MCP 的契约是一次性回执，不需要会话语义。

「一套、无别名」落地为：**一套执行实现（Turn 引擎）+ 一张模型目录；dispatch 保留为协议外壳，dispatchjob 保留为跨节点排队层。** 删除的是重复的执行器与模型表，不是 CLI 契约。

## 6. 落地顺序（待拍板）

1. 批准路线 D 与 P1–P4 范围。
2. P1 先做端口与一次性隐藏会话，旧 adapter 并行对照，不改任何外部契约。
3. P2 切默认并补 job Cancel；跨节点隔离实例 smoke 通过后再进 P3。
4. P3 把 claude/codex 切到 Turn，旧 adapter 留作回退；P4 收敛模型目录并补 `docs/upstream-customizations.yaml` 登记。**P3、P4 已完成。** P6 删除旧 adapter、`dispatch.Registry()` 与 `MINDFS_DISPATCH_ENGINE` 回退开关，CLI 本地 dispatch 改走本机守护进程（4.3.6）。

本文件只定方向与阶段，不包含实现；每阶段的提交按 Conventional Commits 拆分，`Scope: G-XE`。