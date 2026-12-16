# 跨节点派发与 harness 间通信：设计方案

- 状态：**方案 C 最小闭环已实现（未部署）**。本地默认行为不变；目标端执行端点默认关闭。harness 互调（H1/H2）仍是设计。
- 日期：2026-12-09
- 范围：`mindfs dispatch` 的跨节点执行；一个 harness 调用另一个 harness
- 非目标：不改 proxy / 模型映射 / 全局路由；不向任何节点部署；不替换现有节点二进制

## 1. 现状与硬约束

### 1.1 本机 dispatch 已有边界

- `dispatch.Run` / `Execute` 的全部预检与执行都在同一进程内完成：
  `internal/dispatch/dispatch.go:54`、`:192`。顺序是参数 → harness → 模型清单 →
  适配器预检（二进制、版本、凭据）→ 子进程或 MindFS 会话 → 选择器校验。
- 退出码固定为 0–6：`internal/dispatch/types.go:23-29`。
- 回执的权威字段是 `selected_model`（harness 承认的选择器）与 `reported_model`
  （上游实际模型）；下游网关改写只记 `gateway_alias`，不判失败。
- CLI 契约是三个位置参数；`--receipt` / `--timeout` 为附加 flag。
  MCP `dispatch` 工具复用同一管线，参数 `harness` / `model` / `prompt`。

当前 dispatch **完全本地**：`cli/cmd/agent_cli_dispatch.go` 直接调用
`dispatch.Run`，不经过 daemon，也不需要节点表。这是本地默认路径必须保留的性质。

### 1.2 可复用的跨节点基础设施

| 能力 | 代码位置 | 语义 |
|---|---|---|
| 节点表 | `server/internal/nodes/store.go`（`NodeConnection`） | `URL` 直连优先，`RelayURL` 兜底 |
| 节点路由 | `server/internal/agentgw/router.go:115` `DoNode` | 直连失败自动回退 relay；TLS 可配 CA |
| 远端会话转发 | `server/internal/api/http_local_agent_sessions.go:89` | local gateway 收请求，`DoNode` 打目标节点的外部 `/api/*` |
| local gateway 鉴权 | `server/internal/api/http_local_agent.go` | loopback + caller token；不是公网入口 |
| 外部 API 信任模型 | AGENTS.md 架构约束 4 | **API 层不鉴权**；`user=` 只分库，不是安全边界 |
| 跨节点 agent 消息 | `server/internal/api/http_local_agent_sessions.go:259`、`http_session_message.go:69` | 服务端盖章 `ExchangeSender`，带 `hop_depth` 防环 |
| 等待切片 | `cli/cmd/agent_cli_session.go:24-40` | 20s 一片、默认 5m、最大 30m；每片都短于路由超时 |
| 路由超时 | `server/internal/agentgw/router.go:300` | **HTTP client 30s**，长任务不能同步穿过 |

结论：节点发现、直连/relay、TLS 和“短请求轮询”的模式已经存在，跨节点派发不应另造
一套传输。

### 1.3 已知设备现实（2026-12-09 实测）

| 设备 | 事实 | 对设计的影响 |
|---|---|---|
| home | claude / codex / mindfs 三路 exit 0 | 本地基线 |
| pc-wsl | 三路 exit 0；已安装二进制**没有** dispatch；codex 需要 `LLMUX_API_KEY` | 旧二进制会 404 → 必须能识别“目标不支持”，并给出升级提示 |
| fn | 三路 exit 0；同样是旧二进制 | 同上；`root` id 可能以 `-` 开头，远端参数不能被本机 shell 解释 |
| pc | claude 被网关 `malformed stream` 打成 exit 1；codex CLI 不存在（daemon 走 codex-sdk）；mindfs exit 0 | 目标端真实失败必须原样回传；`unsupported_on_node` 是正常结果，不是传输失败 |
| hasee | SSH banner exchange 超时，不可达 | 跨节点调用要有明确的 `node_unreachable`，不得静默回落本地 |

另一个跨设备发现：pc 的 `~/.claude/settings.json` 带 UTF-8 BOM，已在本轮修复
（`internal/dispatch/probe.go`）。这提醒所有“在本机判断目标能力”的设计都不可靠：
**预检必须在目标端做。**

## 2. 跨节点派发

### 2.1 对外契约

```text
mindfs dispatch [--node <node>] <harness> <model> <prompt>
```

- 不带 `--node`，或 `--node` 解析为本节点：走现有本地路径，行为、退出码、回执完全不变；
  仍然不依赖 daemon。
- `--node` 已由 `extractAgentCLIGlobals` 解析（`cli/cmd/agent_cli_core.go:111`），
  只是 dispatch 目前忽略它。无需新增位置参数。
- MCP `dispatch` 工具新增可选 `node`；缺省或 `local` 时仍是本地调用。
- `root_id` 在远端语义是**目标节点的 root id**，不是发起端路径。远端 claude/codex
  用它决定工作目录；`mindfs` harness 仍要求目标端已注册该 root。
- prompt 只走 JSON body，不经过 shell；沿用 8 MiB 上限。禁止拼接 SSH 命令。

### 2.2 传输方式比较

| 方案 | 预检位置 | 凭据 | 可达性 | 结论 |
|---|---|---|---|---|
| SSH 执行 | 目标端 | 依赖发起端 SSH key；Windows 落 Session 0 | 直接 TCP 22；hasee 已不可达 | 只作运维兜底，不作产品能力 |
| 目标外部 `/api/dispatch` 同步 | 目标端 | 不传凭据 | 复用节点表 + relay | 被 30s 路由超时卡死；只能跑极短任务 |
| 目标异步 job + 发起端轮询 | 目标端 | 不传凭据 | 复用节点表 + relay | **推荐**；每次 HTTP 都短于 30s |
| 新轻量 RPC / 消息队列 | 目标端 | 需另建 | 需另建 | 与现有架构重复，不推荐 |

SSH 方案在本次实测里证明可行，但依赖发起端持有目标机的 SSH 私钥、Windows 非交互会话
行为不稳定（Session 0、PowerShell 编码），且完全没有 relay / 观测 / 节点表语义。
它适合设计验证，不适合作为 `mindfs dispatch` 的公开语义。

### 2.3 推荐架构：daemon 转发 + 目标端异步 job

```text
CLI / MCP
   │  (loopback, caller token)
   ▼
发起端 daemon  /local/api/agent/dispatch?node=pc-wsl
   │  参数校验；解析节点；不判断目标 harness/模型
   │  POST /api/dispatch/jobs        （AgentRouter.DoNode，直连→relay）
   ▼
目标端 daemon  /api/dispatch/jobs
   │  目标端预检 + internal/dispatch.Run（异步 goroutine）
   │  回执写入目标端 meta 目录，保留 TTL
   ◀── 202 {job_id}
发起端 daemon
   │  GET /api/dispatch/jobs/{id}    （每 20s 一片，总预算来自 --timeout）
   ◀── running / completed + receipt
   ▼
CLI / MCP 返回回执；退出码 = 目标回执 exit_code
```

关键点：

1. **预检只在目标端执行。** 发起端只做：参数个数、harness 名是否非空、节点是否存在于
   节点表、请求体大小。模型清单、实时目录、harness 二进制、provider 凭据全部以目标端
   为准。发起端的 manifest 可能比目标新或旧，用它判断会产生假阴性/假阳性。
2. **凭据不跨节点。** 请求只包含 `harness`、`model`、`prompt`、`root_id`、`timeout`、
   `user`（审计用）。目标端用自己的二进制与凭据；回执里的 `credentials_source` 只描述
   来源类型，不包含值。
3. **异步 job 解决 30s 超时。** 目标端立即返回 job id，真正执行在后台；发起端按
   session `--wait` 同样的 20s 切片轮询。发起端断开不会杀死目标端任务；job 完成后回执
   保留 10 分钟供重取。
4. **目标回执原样返回。** 发起端不改写 `selected_model` / `reported_model` / `exit_code`
   / `status` / `error`。只在顶层增加传输元数据：
   `executed_on`、`origin_node`、`transport {route, job_id, submit_ms, wait_ms}`。
   若目标端 claude 因网关 malformed stream 退出 1，远端调用也必须是 exit 1 /
   `dispatch_failed`，不能包装成节点错误。
5. **本地路径不经过 daemon。** 只有 `--node` 指向其它节点时才需要本地 daemon 提供节点表
   与路由；本地 dispatch 继续保持现在的独立可用性。

### 2.4 回执存放

- 目标端是权威方：回执落在目标端 MetaDir（例如 `<meta>/dispatch/jobs/<id>.json`），
  随 job 记录一起 TTL 清理。
- 发起端 `--receipt` 写的是“目标回执 + transport 元数据”的副本，供调用方留档。
- 仓库里的 `docs/dispatch/receipts/<node>/` 只用于 smoke / 验收证据，不是运行时存储。
- MCP 返回同一份 JSON；不额外落盘。

### 2.5 退出码扩展

保留 0–6 不变，新增：

| 退出码 | status | 含义 |
|---|---|---|
| 7 | `node_unreachable` | 连接失败、relay 503、TLS 失败、轮询超时；**不回落本地** |
| 8 | `node_incompatible` | 目标 404（旧二进制无 dispatch）、版本/协议不匹配、鉴权拒绝、响应非 JSON |

传输失败时生成的是一份**发起端回执**，字段包含 `harness`、`requested_model`、
`prompt_sha256`、`executed_on`、`status`、`error`；`selected_model` 等保持为空，绝不伪造
目标端结果。hasee 这类不可达节点因此得到明确的 exit 7，而不是一条看似成功的记录。

### 2.6 可达性与能力探测

- 不为每次 dispatch 增加独立 `/health` 握手：直接提交 job，按错误分类。
- `404` / `405` → `node_incompatible`，提示目标节点升级（pc-wsl / fn 当前就是这种状态）。
- 连接拒绝、DNS、TLS、relay 503 → `node_unreachable`。
- 401 / 403 → `node_incompatible` + `error=auth_rejected`。
- 目标返回 200 但 job 一直 running 到总预算 → exit 7 `node_unreachable`
  （实际是超时；`error` 写明 `poll_timeout`），保留 job id 供人工查询。

### 2.7 信任边界

这是本设计最大的新增风险，必须显式处理：

- 现有外部 `/api/*` 按用户决定**不鉴权**。新增 `/api/dispatch/jobs` 若直接暴露，任何能
  访问目标端口的人都能让目标机用本地 provider 凭据执行任意 prompt，并消耗额度。
  这比“创建会话”更直接：dispatch 绕过 agent 池与治理审批，直接拉起原生 CLI。
- 因此建议：
  1. **默认关闭**：目标端配置 `dispatch.remote.enabled=false`；未启用时端点返回 404，
     与旧二进制行为一致。
  2. 启用时必须带节点链路令牌：配对时生成，请求头
     `X-MindFS-Node-Token`，常量时间比较；发起端的令牌从本地配置读取，不写入回执、
     不打印、不进日志。
  3. `user` 仅作审计字段；多账户不是安全边界（AGENTS.md 约束 4），不得据此宣称隔离。
  4. 目标端对 prompt、harness、root 做与本机 dispatch 相同的校验；远端不获得额外权限。
- 如果暂不实现 token，则只能把远端 dispatch 限制在 loopback + 已经鉴权的 relay 路径，
  不应在 fn 这种 `0.0.0.0` 监听上默认开放。

### 2.8 超时

- CLI `--timeout` 是**端到端预算**，默认 10m，范围 1s–6h。
- 目标 job 自身也带超时（取请求值与目标端上限的较小者），到点后杀死子进程并写
  `dispatch_timeout` 回执。
- 发起端每 20s 轮询一次，单片 HTTP 远短于 `agentgw.Router` 的 30s client timeout；
  不修改 Router 的全局超时。
- 断开与重连：job 在目标端继续；调用方可用 job id 重取回执（设计预留，
  首版可只由 CLI 内部使用）。

## 3. harness 间通信

### 3.1 已有能力：会话消息总线

跨节点 agent 消息已经实现，且不是实验代码：

- 服务端在转发时盖章发送者身份：
  `server/internal/api/http_local_agent_sessions.go:259`。客户端传入的 `sender` 不可信。
- 消息体包含 `node`、`session_key`、`agent`、`task_id`、`hop_depth`、`reply_mode`：
  `server/internal/session/types_exchange.go`。
- 防环：`hop_depth` 默认上限 5，可配到 10，超限 400：
  `server/internal/api/http_session_message.go:16-75`。
- 目标若是在跑的任务会话，返回 409 `target_is_task_session`，要求改用 task message。
- `reply_mode=wait` 使用 20s 等待切片，默认预算 5m、最大 30m；退出码 13（等待超时）、
  130（目标失败）：`cli/cmd/agent_cli_session.go:24-40`。
- 会话关联：目标会话能看到发送者的 node/session/agent；回复自然回到目标会话的下一轮，
  发送方需要按 session key 取回或继续 `--wait`。

这已经覆盖“claude 会话把子任务交给 codex 会话”的多轮场景，只差把调用方式产品化。

### 3.2 三种实现路径

| 路径 | 机制 | 优点 | 缺点 |
|---|---|---|---|
| **H1 会话总线（推荐）** | 创建/复用目标 agent 会话，`session send --wait` | 多轮、有上下文、已有防环与身份盖章；跨节点已验证 | 需要目标会话；任务是会话语义，不是一次性调用 |
| H2 递归 dispatch | agent 调用 `mindfs dispatch --node ... <other-harness> ...` | 无状态、回执明确、天然适合 fan-out | 单轮；本地递归无法服务端盖章 `hop_depth`；需要额外调用链/深度控制 |
| H3 ACP hub | 把 ACP 适配器聚合成消息总线 | 协议统一 | MindFS 是 ACP client，不是 ACP server；两个适配器未安装；ACP 没有 agent↔agent 路由。见 `docs/archive/analysis/dispatch-acp-decision.md:53-87` |

### 3.3 推荐

- **多轮协作走 H1**：把“给另一个 harness 发消息”正式化为 CLI/MCP 命令
  （例如 `mindfs session ask <agent> <prompt> --node ... --wait`），内部复用现有
  session create + send + wait；消息格式沿用 `ExchangeSender`，不新增私有协议。
- **一次性 fan-out 走 H2**：`dispatch` 增加显式 `--call-chain` / `hop-depth` 字段。
  远端 job 由目标端在鉴权后的信封上盖章并递增；本地递归只能自报，因此首版建议对
  “dispatch 再 dispatch”加显式 `--allow-nested`，默认拒绝，避免无限递归。
- **H3 暂不采用**：除非未来 MindFS 需要作为 ACP server 对外提供能力，否则引入 ACP
  hub 只会增加一个与现有会话总线并行的消息系统。

### 3.4 消息、关联、超时与失败语义（H1）

- 消息体：`{"content": "...", "sender": {node, session_key, agent, task_id, hop_depth, reply_mode}}`；
  `sender` 由 daemon 盖章，客户端字段不可信。
- 会话关联：目标会话记录发送者身份；发送方用目标 `session_key` 取回结果。
  一次性调用可在返回中带 `session_key`，方便后续追问。
- 超时：单次 `--wait` 20s 一片；总预算默认 5m；超时退出 13，任务仍在目标端继续。
- 失败：目标 409（任务会话）、404（会话不存在）、hop 超限、目标 agent 不可用，
  分别映射为明确错误；不能把目标失败包装成“消息已送达”。
- 与 dispatch 的边界：dispatch 返回一次回执，不产生可继续的对话；session 总线产生可
  继续的会话。两者不互相替代。

## 4. 方案对比

### 方案 A：SSH 直跑（最小改动）

- 改动面：只改 CLI；`--node` 映射到 ssh host，远端执行临时二进制或已安装二进制。
- 风险：发起端必须持有 SSH 私钥；Windows Session 0 行为不一致；prompt 引号/编码；
  没有 relay、审计、版本协商；hasee 不可达时只能报 SSH 错误。
- 与 ACP / proxy 的关系：不涉及。**结论：仅作运维兜底，不进入产品契约。**

### 方案 B：daemon 同步转发

- 改动面：目标端 `/api/dispatch` + 发起端 local gateway 路由 + CLI/MCP `node` 参数。
- 风险：`agentgw.Router` 30s 超时；实测 claude 7–36s、mindfs 9–43s，会随机超时；
  外部端点新增执行面。若强行调大 Router 超时，长连接会拖住 relay。
- **结论：仅适合“短 prompt”内测，不作为最终形态。**

### 方案 C：daemon 异步 job + 轮询（推荐）

- 改动面：
  - 目标端 job 端点（submit / get / cancel）+ 内存或 SQLite job store + TTL；
  - 发起端 local gateway `/local/api/agent/dispatch` 编排提交与轮询；
  - CLI/MCP `--node` / `node` 参数；退出码 7/8；回执 transport 字段；
  - 节点链路 token + `dispatch.remote.enabled` 开关；
  - 测试：目标端预检仍在目标执行、旧二进制 404、不可达、超时、目标失败原样回传。
- 风险：新增网络执行面与 job 生命周期；需要明确鉴权和默认关闭。
- 与 ACP / proxy 的关系：不改变 ACP 决定，不触碰 proxy / 模型映射；模型选择仍由目标端
  自己的 harness 与网关配置决定（gateway alias 继续记为 `gateway_alias`）。

### 方案 D：控制面统一 job（完整版）

- 在 C 之上把 job 记录放主控、前端可见、支持重试/取消/配额；worker 只执行。
- 改动面大，属于产品化阶段；当前没有必要。

### harness 通信对比

| 方案 | 改动面 | 风险 | 推荐 |
|---|---|---|---|
| H1 会话总线 | 小：复用现有 create/send/wait | 需要目标会话；多轮语义 | **首选** |
| H2 递归 dispatch | 中：调用链、hop 盖章、嵌套开关 | 本地无法服务端防环 | 一次性任务可用 |
| H3 ACP hub | 大：ACP server + 适配器安装 | 与现有总线重复；当前无 ACP server | 暂不采用 |

## 5. 推荐路线

1. **先做 C 的最小闭环**：`--node` → 发起端 local gateway → 目标 job → 轮询回执；
   `dispatch.remote.enabled=false` 默认关闭；节点链路 token 就绪后才允许外部监听节点开启。
2. **再做 H1 产品化**：把会话消息包装成显式的 agent-to-agent 调用，复用 identity 盖章、
   hop depth、20s 切片与 409/13 语义。
3. 最后评估 **D**（控制面 job 历史/取消/配额）与 H2 的递归 fan-out。
4. 跨节点验收矩阵沿用本轮实测：home / pc-wsl / fn 三路成功；pc 的 claude 目标端失败要
   原样回传 exit 1；pc codex 记 `unsupported_on_node`；hasee 记 `node_unreachable`；
   pc-wsl / fn 旧二进制先得到 `node_incompatible`，升级后重跑。

## 6. 实现状态（方案 C 最小闭环）

本轮落地的是「能跑通的跨节点单跳」，刻意不含 D 与 H2：

**已实现**

- 目标端 job store：`server/internal/dispatchjob`。内存 TTL（10 分钟、上限 100 个），
  异步执行 `dispatch.Run`，预检/模型清单/凭据全部在目标进程内完成。
- 目标端端点：`POST /api/dispatch/jobs`、`GET /api/dispatch/jobs/{id}?wait=20s`。
  默认 `dispatch.remote.enabled=false` → 404，与旧二进制一致。
- 鉴权：启用后优先要求 `X-MindFS-Node-Token`（常量时间比较）；未配置令牌时只接受
  直连回环且非 relay 的请求（`X-MindFS-Relay-Edge` 为空），relay 一律拒绝。
- 发起端编排：CLI/MCP → 本机 `/local/api/agent/dispatch?node=<name>` → `AgentRouter.DoNodeHeaders`
  → 目标 job → 20s 时间片轮询。`--node` 缺省或 `local` 仍走原有本地路径，不依赖守护进程。
- 回执：目标回执为权威，原样返回 0–6；发起端只追加 `executed_on` / `origin_node` /
  `transport` / `job_id`。新增退出码 7 `node_unreachable`、8 `node_incompatible`，
  传输失败不伪造目标字段，也不静默回落本地。
- 配置：`config.json` 的 `dispatch.remote.enabled` 与 `dispatch.remote.node_token_file`；
  令牌只从文件读取，不进日志、不进回执。

**未实现（后续方案）**

- 方案 D：跨重启的持久 job 历史、显式取消、配额与并发上限。
- H2：harness 递归 fan-out 与 hop 预算；当前只做「一个调用方派发一个目标」。
- 每目标独立令牌：当前是所有参与节点共享一个链路令牌文件，配对/轮换生命周期待定。

## 7. 待决问题

- 节点链路 token 复用 control-sync 配对 token，还是单独生成？前者改动小，但 token 生命周期
  与权限范围需要确认。
- 远端 `--root` 是只接受目标端已注册 root id，还是允许目标端按路径自动匹配？前者更安全。
- job store 用内存 TTL 还是复用 SQLite？若要跨重启保留回执，选 SQLite。
- 远端 dispatch 是否需要在回执中记录调用者 `user` 与 `origin_node` 的完整链路
  （审计 vs 隐私）。