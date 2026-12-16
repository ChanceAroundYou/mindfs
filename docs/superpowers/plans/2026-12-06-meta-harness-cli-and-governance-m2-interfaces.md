# Milestone M2（跨节点 Agent 互相对话）锁定接口契约

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> 所属计划：[2026-12-06-meta-harness-cli-and-governance.md](2026-12-06-meta-harness-cli-and-governance.md)（Milestone 2 / KT-2，Task 5–8）  
> 设计规范：[2026-12-06-meta-harness-cli-and-governance-design.md](../specs/2026-12-06-meta-harness-cli-and-governance-design.md)（§5.4 / §5.5）  
> **Scope ID**：`G-WN`（已于 `docs/upstream-customizations.yaml` 与计划头部占位，所有 M2 提交必须以 `Scope: G-WN` 结尾）  
> **状态**：接口已锁定（`exec_core` 与 `exec_surface` 必须严格遵守，禁止擅自改签）

---

## 0. 全局工程约束（M2 实施必守）

1. **禁止 push、禁止部署、绝不执行 `sudo systemctl restart mindfs`**。
2. **严格 TDD**：每个任务先写失败测试并观察到 FAIL，再最小实现至 PASS，最后用 Conventional Commits（中文描述）+ `Scope: G-WN` 提交。
3. **500 行文件硬线（`TestAllGoFilesStayBelowTheHardLine` & `web/tests/reviewer-architecture-rules.test.mjs`）**：
   - 全仓所有手写 `.go` / `.ts` / `.tsx` / `.mjs`（含测试文件）**必须 ≤ 500 行**。
   - 当前逼近硬线的存量文件及规避策略：
     - `server/internal/api/usecase/session_send.go`（496 行）→ 辅助函数落新兄弟文件 `session_sender.go`，本文件改动控制在 ≤ 4 行净增（必要时提走相邻 1 个短函数）。
     - `server/internal/api/stream_hub.go`（446 行）→ 回合等待注册表落新兄弟文件 `stream_hub_turns.go`，本文件仅增 1 字段与初始化。
     - `server/internal/api/http_local_agent.go`（214 行）→ 会话类网关 handler 落新兄弟文件 `http_local_agent_sessions.go`。
     - `cli/cmd/agent_cli.go`（422 行）与 `cli/cmd/agent_cli_core.go`（436 行）→ 全部 `session` 子命令落 `cli/cmd/agent_cli_session.go`，`agent_cli_core.go` 仅注册 `"session"` 路由与 1 行 usage。
     - `web/src/app/appSession.ts`（498 行）→ 仅在现有 `import` 并入 `ExchangeSender` 并给 `exchanges` 增 1 行 `sender?: ExchangeSender;`（保持 ≤ 500 行）。
4. **前端分层门禁**：`web/src/components/**/*.tsx` 严禁 import `services/*`；`AgentSenderBadge.tsx` 必须从 `../../shared/sessionTypes` 导入 `ExchangeSender`。
5. **Relay 30s 响应头硬上限**：`relayResponseHeaderTimeout = 30s`（`server/internal/api/relay.go:47`），`turns/{request_id}/wait` 单次 HTTP 等待片**必须卡在 `[1s, 20s]`**（默认 `20s`）。
6. **WS 单读 goroutine 与取消超时**：新增 WS 广播/等待均不可阻塞 `ws.go` 读循环；所有阻塞等待必须响应 `ctx.Done()`。

---

## 1. 涉及文件的完整路径清单

### `exec_core`（`claude/sonnet` — Task 5、6、7）

| 路径 | 动作 | 所属任务 | 职责 |
|---|---|---|---|
| `server/internal/api/http_sessions_create.go` | Create | Task 5 | `POST /api/sessions` 与 `GET /api/sessions/{key}/messages` |
| `server/internal/api/http_local_agent_sessions.go` | Create | Task 5/6/7 | `/local/api/agent/sessions/*` 回环网关路由、本机/远端分发、`sender` 权威盖章与 `wait` 分片转发 |
| `server/internal/api/http_routes.go` | Modify | Task 5/7 | 注册 `POST /api/sessions`、`GET /api/sessions/{key}/messages`、`GET /api/sessions/{key}/turns/{request_id}/wait` |
| `server/internal/api/http_local.go` | Modify | Task 5/7 | 在 `/local/api/agent` 下注册全部 `sessions` 网关子路由 |
| `server/internal/api/http_sessions_create_test.go` | Create | Task 5 | `POST /api/sessions`、`GET /api/sessions/{key}/messages` 与网关透传单测 |
| `server/internal/session/types_exchange.go` | Modify | Task 6 | 新增 `ExchangeSender` 结构体与 `Exchange.Sender` 字段 |
| `server/internal/session/manager_exchange_identity.go` | Modify | Task 6 | 新增 `WithExchangeSender` / `exchangeSenderFromContext` |
| `server/internal/session/manager_exchange_write.go` | Modify | Task 6 | 落盘 `Exchange.Sender`（深拷贝防共享可变指针） |
| `server/internal/agentgw/types.go` | Modify | Task 6 | 新增 `DefaultMaxHopDepth = 5`、`MaxConfiguredHopDepth = 10` 及 `CallerIdentity.Agent` |
| `server/internal/agentgw/caller_registry.go` | Modify | Task 6 | 新增每会话活跃回合 `inboundHop` 读写与清理（`RevokeSession` 同步清理） |
| `server/internal/api/stream_hub_types.go` | Modify | Task 6 | `PendingUserMessage` 增加 `Sender *session.ExchangeSender` |
| `server/internal/api/stream_hub_build.go` | Modify | Task 6 | `session.user_message` WS 载荷在 `sender != nil` 时下发 `"sender"` |
| `server/internal/api/stream_hub_pending.go` | Modify | Task 6 | `BroadcastSessionUserMessageAt` / `setPendingUserAt` 透传 `Sender` |
| `server/internal/api/http_session_message.go` | Modify | Task 6 | 接收入参 `sender`，强校验 `409 target_is_task_session` 与 `409 loop_limit_exceeded`，响应含 `turn_seq` / `hop_depth` |
| `server/internal/api/ws_session_message.go` | Modify | Task 6/7 | 透传 `Sender` 至 `SendMessageInput`；对接 `RegisterTurn` / `MarkTurnRunning` / `FinishTurn` |
| `server/internal/api/ws_session_message_queue.go` | Modify | Task 6 | 队列续跑保留 `item.PendingUserMessage.Sender` |
| `server/internal/api/usecase/session.go` | Modify | Task 6/7 | `SendMessageInput` 增 `Sender` / `OnComplete`；`BuildPromptInput` 增 `Sender`；新增 `MessageComplete` |
| `server/internal/api/usecase/session_sender.go` | Create | Task 6 | `FormatAgentMessagePrefix`、`prependAgentSenderPrefix`、`bindInboundTurnHop`（避免 `session_send.go` 超 500 行） |
| `server/internal/api/usecase/session_send.go` | Modify | Task 6/7 | 极小接线：绑定入站 hop、透传 `Sender`、落盘后回调 `OnComplete`（严守 ≤ 500 行） |
| `server/internal/api/usecase/session_turn_identity_persist.go` | Modify | Task 6 | `persistUserTurnExchange` 接收 `sender` 并经 `session.WithExchangeSender` 落盘 |
| `server/internal/api/usecase/session_prompt.go` | Modify | Task 6 | `BuildPrompt` 在 `in.Sender != nil` 时前附 `[AGENT_MESSAGE ...]` |
| `server/internal/api/http_session_message_sender_test.go` | Create | Task 6 | Task-session `409`、hop 上限 `409`、`Sender` 落盘、prompt 前缀与出站 `hop+1` 联动测试 |
| `server/internal/api/stream_hub.go` | Modify | Task 7 | 挂接 `turnWaiters *turnWaitRegistry` 字段并在 `NewStreamHub()` 初始化 |
| `server/internal/api/stream_hub_turns.go` | Create | Task 7 | `TurnWaitStatus`、`TurnWaitOutcome`、回合注册/运行/等答/终态留存（30m TTL）与唤醒机制 |
| `server/internal/api/appcontext_broadcast.go` | Modify | Task 7 | 在 `ask_user` 流事件到达时调用 `hub.MarkTurnAwaitingUser(rootID, sessionKey, askUserSummary(tc))` |
| `server/internal/api/http_session_turn_wait.go` | Create | Task 7 | `GET /api/sessions/{key}/turns/{request_id}/wait`（`[1s, 20s]` 夹紧与可测包级 var） |
| `server/internal/api/http_session_turn_wait_test.go` | Create | Task 7 | 20s 夹紧、即时完成唤醒、`ask_user` 唤醒、过快完成补读、经 `NewRelayHandler` 跨多片等待集成测试 |

### `exec_surface`（`claude/haiku` — Task 8）

| 路径 | 动作 | 所属任务 | 职责 |
|---|---|---|---|
| `cli/cmd/agent_cli_session.go` | Create | Task 8 | `mindfs session list\|get\|read\|create\|send\|fork\|compact\|archive\|delete\|repoint\|diagnose` 与 `--wait` 分片循环 |
| `cli/cmd/agent_cli_core.go` | Modify | Task 8 | `splitAgentCLIVerb` / `agentCLIDispatch` 注册 `"session"` 并更新 `agentCLIUsage` |
| `cli/cmd/agent_cli_session_test.go` | Create | Task 8 | 异步发送、多片 `--wait`、`awaiting_user` 退 13、`409 target_is_task_session` 提示、子命令覆盖测试 |
| `internal/agentskills/skills/mindfs-sessions.md` | Modify | Task 8 | 对齐精确 `mindfs session ...` 子命令、标志与退出码（保持 ≤ 120 行、零硬编码 `/api/`） |
| `web/src/shared/sessionTypes.ts` | Modify | Task 8 | 新增 `ExchangeSender` 类型与 `Session["exchanges"][number].sender` |
| `web/src/hooks/sessionBlocks.ts` | Modify | Task 8 | `TimelineItem` 的 `user_text` 分支增加 `sender?: ExchangeSender` |
| `web/src/hooks/sessionTimeline.ts` | Modify | Task 8 | `ExchangeLike` 增 `sender?: ExchangeSender`，`buildTimelineItems` 透传到 `user_text` |
| `web/src/app/appSession.ts` | Modify | Task 8 | `SessionItem["exchanges"][number]` 增 `sender?: ExchangeSender`（严守 ≤ 500 行） |
| `web/src/app/realtimeWsUserMessage.ts` | Modify | Task 8 | 实时 `session.user_message` 保留并合并 `exchange.sender` |
| `web/src/components/session/AgentSenderBadge.tsx` | Create | Task 8 | 轻标签 `来自 <from_node> / <from_session_key>`（含可选 agent 名） |
| `web/src/components/session/SessionViewerUserMessage.tsx` | Modify | Task 8 | 在用户消息气泡元信息处渲染 `<AgentSenderBadge sender={item.sender} />` |
| `web/src/components/session/SessionViewerTimeline.tsx` | Modify | Task 8 | 确保 `item.sender` 透传至 `SessionViewerUserMessage`（已通过 `item` 传入，按需补类型） |
| `web/tests/agent-sender-badge.test.mjs` | Create | Task 8 | Vitest SSR 渲染与 `buildTimelineItems` 透传测试 |

---

## 2. 锁定 Go 签名（类型、字段、方法）

### 2.1 `server/internal/session`

```go
// server/internal/session/types_exchange.go
type ExchangeSender struct {
	FromNode       string `json:"from_node,omitempty"`
	FromRootID     string `json:"from_root_id,omitempty"`
	FromSessionKey string `json:"from_session_key,omitempty"`
	FromAgent      string `json:"from_agent,omitempty"`
	FromRole       string `json:"from_role,omitempty"`
	FromTaskID     string `json:"from_task_id,omitempty"`
	HopDepth       int    `json:"hop_depth,omitempty"`
	ReplyMode      string `json:"reply_mode,omitempty"`
}

// Exchange 新增字段（omitempty 保持存量 JSONL 完全兼容）：
//   Sender *ExchangeSender `json:"sender,omitempty"`

// server/internal/session/manager_exchange_identity.go
func WithExchangeSender(ctx context.Context, sender *ExchangeSender) context.Context
func exchangeSenderFromContext(ctx context.Context) *ExchangeSender
```

### 2.2 `server/internal/agentgw`

```go
// server/internal/agentgw/types.go
const (
	DefaultMaxHopDepth    = 5
	MaxConfiguredHopDepth = 10
)

// CallerIdentity 新增字段（omitempty）：
//   Agent string `json:"agent,omitempty"`

// server/internal/agentgw/caller_registry.go
func (r *CallerRegistry) SetSessionInboundHop(sessionKey string, hopDepth int)
func (r *CallerRegistry) ClearSessionInboundHop(sessionKey string)
func (r *CallerRegistry) SessionInboundHop(sessionKey string) int
```
- 语义：`SessionInboundHop` 在无记录时返回 `0`；`SetSessionInboundHop(key, k)` 在 `k <= 0` 时等价于 `ClearSessionInboundHop(key)`；`RevokeSession(key)` 同步删除 `inboundHop[key]`。
- 当 `http_local_agent_sessions.go` 代表某调用方发送跨会话消息时，自动计算 `hop_depth = r.SessionInboundHop(identity.SessionKey) + 1`，**忽略并覆盖**客户端自报的任意 `sender` / `hop_depth`。

### 2.3 `server/internal/api/usecase`

```go
// server/internal/api/usecase/session.go
type MessageComplete struct {
	AgentExchangeSeq int
	ReplyText        string
	Err              error
	Cancelled        bool
}

// SendMessageInput 新增字段：
//   Sender     *session.ExchangeSender
//   OnComplete func(MessageComplete)

// BuildPromptInput 新增字段：
//   Sender *session.ExchangeSender

// server/internal/api/usecase/session_sender.go
func FormatAgentMessagePrefix(sender *session.ExchangeSender) string
func prependAgentSenderPrefix(prompt string, sender *session.ExchangeSender) string
func (s *Service) bindInboundTurnHop(sessionKey string, sender *session.ExchangeSender) func()
```
- `FormatAgentMessagePrefix` 精确输出格式：
  - 当 `sender == nil` 返回 `""`。
  - 标准格式：`[AGENT_MESSAGE from=<from_node>/<from_session_key> (agent=<from_agent>, role=<from_role>)]`
  - 示例：`[AGENT_MESSAGE from=home/sess-1 (agent=antigravity, role=chat)]`
  - `from_node` / `from_session_key` 任一为空时仅输出非空段（都空退回 `"unknown"`）；`from_agent` / `from_role` 仅输出非空项，全空时省略括号段。
  - `prependAgentSenderPrefix` 在 `prefix != ""` 时返回 `prefix + "\n\n" + prompt`。
- `SendMessage` 结束落盘后（无论 `sendErr == nil` 或失败/取消），调用 `in.OnComplete(MessageComplete{AgentExchangeSeq: agentSeq, ReplyText: turnContent, Err: sendErr, Cancelled: isCanceledTurnError(sendErr)})`（在 `agentSeq` 尚未写入就提前返回错误时也应通过 `defer` 或出口回调 `OnComplete`，确保 waiter 绝不挂死）。

### 2.4 `server/internal/api`（`HTTPHandler` & `StreamHub`）

```go
// server/internal/api/http_sessions_create.go
type createSessionHTTPRequest struct {
	RootID       string `json:"root_id"`
	Agent        string `json:"agent"`
	Model        string `json:"model,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Name         string `json:"name,omitempty"`
	WorktreeMode string `json:"worktree_mode,omitempty"`
	Branch       string `json:"branch,omitempty"`
}

type createSessionHTTPResponse struct {
	SessionKey string `json:"session_key"`
	RootID     string `json:"root_id"`
	Name       string `json:"name"`
	Agent      string `json:"agent"`
	Model      string `json:"model,omitempty"`
}

type sessionStructuredMessage struct {
	Seq       int                     `json:"seq"`
	Role      string                  `json:"role"`
	Agent     string                  `json:"agent,omitempty"`
	Sender    *session.ExchangeSender `json:"sender,omitempty"`
	Text      string                  `json:"text"`
	Timestamp time.Time               `json:"timestamp"`
}

type sessionMessagesHTTPResponse struct {
	RootID         string                     `json:"root_id"`
	SessionKey     string                     `json:"session_key"`
	TotalExchanges int                        `json:"total_exchanges"`
	Truncated      bool                       `json:"truncated"`
	Messages       []sessionStructuredMessage `json:"messages"`
}

func (h *HTTPHandler) handleSessionCreate(w http.ResponseWriter, r *http.Request)
func (h *HTTPHandler) handleSessionMessagesGet(w http.ResponseWriter, r *http.Request)

// server/internal/api/http_session_message.go
// HTTPHandler 可选字段（0 使用默认 5，>10 夹紧到 10）：
//   MaxHopDepth int

// server/internal/api/stream_hub_turns.go
type TurnWaitStatus string

const (
	TurnWaitQueued       TurnWaitStatus = "queued"
	TurnWaitRunning      TurnWaitStatus = "running"
	TurnWaitCompleted    TurnWaitStatus = "completed"
	TurnWaitFailed       TurnWaitStatus = "failed"
	TurnWaitCancelled    TurnWaitStatus = "cancelled"
	TurnWaitAwaitingUser TurnWaitStatus = "awaiting_user"
)

type TurnWaitOutcome struct {
	Status          TurnWaitStatus `json:"status"`
	ReplyText       string         `json:"reply_text,omitempty"`
	ExchangeSeq     int            `json:"exchange_seq,omitempty"`
	QuestionSummary string         `json:"question_summary,omitempty"`
	Error           string         `json:"error,omitempty"`
	ElapsedMS       int64          `json:"elapsed_ms"`
}

func (h *StreamHub) RegisterTurn(rootID, sessionKey, requestID string, queued bool)
func (h *StreamHub) MarkTurnRunning(rootID, sessionKey, requestID string)
func (h *StreamHub) MarkTurnAwaitingUser(rootID, sessionKey, questionSummary string)
func (h *StreamHub) FinishTurn(rootID, sessionKey, requestID string, outcome TurnWaitOutcome)
func (h *StreamHub) WaitTurn(ctx context.Context, rootID, sessionKey, requestID string, timeout time.Duration) (TurnWaitOutcome, bool)

// server/internal/api/http_session_turn_wait.go
// 包级可测计时 var（生产值：[1s, 20s]，默认 20s；测试可调毫秒级）：
var (
	turnWaitMinTimeout     = 1 * time.Second
	turnWaitDefaultTimeout = 20 * time.Second
	turnWaitMaxTimeout     = 20 * time.Second
)

func (h *HTTPHandler) handleSessionTurnWait(w http.ResponseWriter, r *http.Request)
```

### 2.5 `cli/cmd`（Task 8）

```go
// cli/cmd/agent_cli_session.go
func agentCLISession(args []string, client *agentCLIClient, stdout, stderr io.Writer) int
```
- 内部常量：`sessionWaitDefaultTimeout = 5 * time.Minute`、`sessionWaitMaxTimeout = 30 * time.Minute`、`sessionWaitSliceTimeout = 20 * time.Second`（可测包级 var `sessionWaitSliceDuration`）。
- `--wait` 循环：支持 `signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)` 干净退出；每次循环调 `GET /local/api/agent/sessions/{key}/turns/{request_id}/wait?root=...&timeout=20s`（加 `&node=<N>` 若有 `--node`），单次请求超时与剩佘总预算取小值（不低于 1s）。

---

## 3. 锁定 TypeScript 签名（Task 8）

```ts
// web/src/shared/sessionTypes.ts
export type ExchangeSender = {
  from_node?: string;
  from_root_id?: string;
  from_session_key?: string;
  from_agent?: string;
  from_role?: string;
  from_task_id?: string;
  hop_depth?: number;
  reply_mode?: string;
};
// Session["exchanges"][number] 增加：sender?: ExchangeSender;

// web/src/hooks/sessionBlocks.ts
// TimelineItem 的 "user_text" | "assistant_text" 变体增加：sender?: ExchangeSender;

// web/src/hooks/sessionTimeline.ts
// ExchangeLike 增加：sender?: ExchangeSender;
// buildTimelineItems 在构建 type: "user_text" 条目时透传：
//   ...(ex.sender ? { sender: ex.sender } : {}),

// web/src/app/appSession.ts
// SessionItem["exchanges"][number] 增加：sender?: ExchangeSender;

// web/src/components/session/AgentSenderBadge.tsx
import type { ExchangeSender } from "../../shared/sessionTypes";

export type AgentSenderBadgeProps = {
  sender?: ExchangeSender | null;
};

export function AgentSenderBadge({ sender }: AgentSenderBadgeProps): React.ReactElement | null
```
- 展示文本契约：
  - `sender` 为空或 `from_node` 与 `from_session_key` 同时空白 → 返回 `null`。
  - 文本格式：`来自 <from_node> / <from_session_key>`（任一缺失仅显示非空段）；若 `from_agent` 非空，追加 ` (<from_agent>)`。
  - 根元素带 `data-testid="agent-sender-badge"`，采用轻量胶囊样式，不破坏用户气泡布局。

---

## 4. HTTP 路由与请求/响应 JSON 形状

### 4.1 数据面公共端点（`/api/*`，`server/internal/api/http_routes.go`）

| 方法与路径 | 请求形状 | 成功响应 | 说明 |
|---|---|---|---|
| `POST /api/sessions` | `{"root_id":"mindfs","agent":"claude","model?":"","mode?":"","effort?":"","name?":"","worktree_mode?":"","branch?":""}` | `201 Created` `{"session_key":"...","root_id":"...","name":"...","agent":"...","model?":"..."}` | 创建 `TypeChat` 会话，按需建 worktree 并广播 `session.created` |
| `GET /api/sessions/{key}/messages?root=<id>&tail=10&max_chars=16000` | Query: `root`（必填）, `tail`（默认 10, 范围 1..200）, `max_chars`（默认 16000, 范围 1..200000） | `200 OK` `{"root_id":"...","session_key":"...","total_exchanges":20,"truncated":true,"messages":[{"seq":16,"role":"user","agent":"claude","sender?":{...},"text":"...","timestamp":"RFC3339"}]}` | 仅从权威块流（含既有 window backfill）组装文本；超 `max_chars` 优先保留最新消息并置 `truncated:true` |
| `POST /api/sessions/{key}/messages`（扩展） | `{"root_id":"mindfs","message":"...","sender?":{"from_node":"home","from_root_id":"mindfs","from_session_key":"sess-1","from_agent":"antigravity","from_role":"chat","from_task_id":"","hop_depth":1,"reply_mode":"async|wait"}}` | `202 Accepted` `{"root_id":"...","session_key":"...","request_id":"cli-...","turn_seq":17,"queued":false,"hop_depth":1}` | `sender == nil` 时保持人类 UI 原行为（`hop_depth: 0`）；`queued == true` 时 `turn_seq` 可为 `0` |
| `GET /api/sessions/{key}/turns/{request_id}/wait?root=<id>&timeout=20s` | Query: `root`（必填）, `timeout`（Go duration 或整数秒，夹紧到 `[1s, 20s]`，缺省 `20s`） | `200 OK` `{"status":"queued\|running\|completed\|failed\|cancelled\|awaiting_user","reply_text?":"...","exchange_seq?":18,"question_summary?":"...","error?":"...","elapsed_ms":125}` | 单片恒 ≤ 20s，绝不触发 `relayResponseHeaderTimeout=30s`；终态结果保留 30m 防快回合竞态 |

### 4.2 本机 Agent 回环网关端点（`/local/api/agent/*`，`server/internal/api/http_local.go`）

所有路径统一要求 `localGuard` + `X-MindFS-Local-CLI-Token` +（写请求）`X-MindFS-Local: 1`，解析 `X-MindFS-Caller-Token`，并支持 `?node=<name>` 跨节点转发（目标为本机则进程内直调 `h.Routes()`，否则走 `h.AgentRouter.DoNode`）。当 `?root=` 或 body `root_id` 省略且目标为本机时，自动回落 `identity.RootID`。

| 网关路径 | 转发目标（数据面） | 网关附加行为 |
|---|---|---|
| `GET /local/api/agent/sessions` | `GET /api/sessions` | 透传 `root`/`limit`/`top_level`/`include_children`/`archived`/`multi_root` |
| `POST /local/api/agent/sessions` | `POST /api/sessions` | 缺省补 `root_id = identity.RootID` |
| `GET /local/api/agent/sessions/{key}` | `GET /api/sessions/{key}` | 透传 `root`/`latest`/`limit`/`seq`/`before_seq` |
| `GET /local/api/agent/sessions/{key}/messages` | `GET /api/sessions/{key}/messages` | 透传 `root`/`tail`/`max_chars` |
| `POST /local/api/agent/sessions/{key}/messages` | `POST /api/sessions/{key}/messages` | **服务端权威盖章 `sender`**：由 `identity` 填 `from_node`/`from_root_id`/`from_session_key`/`from_agent`/`from_role`/`from_task_id`，`hop_depth = CallerRegistry.SessionInboundHop(identity.SessionKey) + 1`，保留调用方 `reply_mode`（`"async"` 或 `"wait"`） |
| `GET /local/api/agent/sessions/{key}/turns/{request_id}/wait` | `GET /api/sessions/{key}/turns/{request_id}/wait` | 夹紧 `timeout <= 20s` 后转发 |
| `POST /local/api/agent/sessions/fork` | `POST /api/sessions/fork` | 缺省补 `root_id` |
| `POST /local/api/agent/sessions/{key}/compact` | `POST /api/sessions/{key}/compact` | 透传 `root` |
| `POST /local/api/agent/sessions/{key}/archive` | `POST /api/sessions/{key}/archive` | 透传 `root` 与 `{"archived": bool}` |
| `DELETE /local/api/agent/sessions/{key}` | `DELETE /api/sessions/{key}` | M2 透传；M3 Task 9 在此处插 L3 策略拦截 |
| `POST /local/api/agent/sessions/{key}/repoint` | `POST /api/sessions/{key}/repoint` | 缺省补 `root_id` |
| `GET /local/api/agent/sessions/diagnose` | `GET /api/sessions/maintenance/diagnose` | 透传 `root` 与可选 `session` |

---

## 5. 错误码与 CLI 退出码语义

### 5.1 HTTP 错误码

| HTTP 状态码 | JSON `code` | 触发条件 | 响应附加字段 / 语义 |
|---|---|---|---|
| `400 Bad Request` | — | 缺必填参数（`root_id`/`agent`/`key`/`message`/`root`）、未知 `agent`、未知 JSON 字段、非法 `tail`/`max_chars`/`timeout` | `{"error":"..."}` |
| `401 Unauthorized` | — | `X-MindFS-Caller-Token` 非空但失效（如 daemon 重启） | `{"error":"caller_token_expired"}` |
| `403 Forbidden` | — | 缺少或错误 `X-MindFS-Local-CLI-Token` / 非回环 | `{"error":"..."}` |
| `404 Not Found` | `turn_not_found`（仅 wait） | 会话不存在、root 不存在、或 `request_id` 未登记/已过期 | `{"error":"...","code":"turn_not_found"}` |
| `409 Conflict` | `target_is_task_session` | `POST /api/sessions/{key}/messages` 带非空 `sender` 且目标会话 `TaskID != ""` | `{"error":"target session is bound to a kanban task; use mindfs task message instead","code":"target_is_task_session","task_id":"...","hint":"mindfs task message"}` |
| `409 Conflict` | `loop_limit_exceeded` | `POST /api/sessions/{key}/messages` 的 `sender.hop_depth > maxHopDepth`（默认 `5`，最大 `10`） | `{"error":"agent message hop_depth exceeds limit","code":"loop_limit_exceeded","hop_depth":6,"max_hop_depth":5}` |
| `409 Conflict` | — | 目标会话非开放 `TypeChat` 会话或无 agent | 保持既有 `http_session_message.go` 语义 |
| `502 Bad Gateway` / `503 Service Unavailable` | — | 跨节点目标不可达 / edge 离线无 relay 隧道 | `AgentRouter` 透传 |

### 5.2 CLI 退出码（`cli/cmd/agent_cli_session.go`）

| 退出码 | 场景 |
|---|---|
| `0` | 异步 `session send` 返回 `202`；`session send --wait` 到达 `completed`；其余查询/维护成功 |
| `1` | 运行时/网络错误；`409 target_is_task_session`（stderr 必含 `mindfs task message` 指引）；`409 loop_limit_exceeded`；`turns/wait` 返回 `failed` 或 `cancelled`；`401 caller_token_expired` |
| `2` | 参数缺失、未知子命令、非法 `--timeout`（如 `<= 0` 或不可解析）或非法数字标志 |
| `10` / `11` / `12` | 复用 `agentCLIClient` 既有 `action_status` 映射（为 M3/M4 预留无缝衔接） |
| `13` | `session send --wait` 遇到 `status:"awaiting_user"`（打印 `question_summary`）或总 `--timeout`（默认 5m，上限 30m）耗尽 |

---

## 6. 逐任务拆分（`exec_core` vs `exec_surface`）

### `exec_core`（`claude/sonnet`）— 串行完成 Task 5 → Task 6 → Task 7，每任务严格 TDD + 独立提交（`Scope: G-WN`）

#### Task 5：`POST /api/sessions`、`GET /api/sessions/{key}/messages` 与本机网关会话路由
- **输入**：本契约 §2.4、§4.1、§4.2、§5.1。
- **涉及文件**：`server/internal/api/http_sessions_create.go`、`server/internal/api/http_local_agent_sessions.go`、`server/internal/api/http_routes.go`、`server/internal/api/http_local.go`、`server/internal/api/http_sessions_create_test.go`。
- **必含测试**：
  - `TestHTTPSessionCreateCreatesAndBroadcasts`（持久化 `TypeChat` + `201` + `session.created` 广播 + 缺 `root_id` / 未知 `agent` 返 `400`）
  - `TestHTTPSessionMessagesTailAndCharCap`（20 轮会话 `tail=5&max_chars=500` → ≤5 条、总字符 ≤500、`truncated: true`、保留 `sender`）
  - `TestLocalAgentGatewaySessionRoutesLocalAndRemote`（本机直调 + `?node=<remote>` 走 `AgentRouter.DoNode`）
- **验收命令**：
  ```bash
  go test ./server/internal/api -run 'TestHTTPSessionCreate|TestHTTPSessionMessages|TestLocalAgentGatewaySession' -v
  ```
- **提交**：`feat(session): 新增 POST /api/sessions 与结构化消息读取端点`（尾行 `Scope: G-WN`）

#### Task 6：`ExchangeSender` 落盘、防环跳数、`409 target_is_task_session` 与 Prompt 前缀
- **输入**：Task 5 产物 + 本契约 §2.1、§2.2、§2.3、§4.1、§4.2、§5.1。
- **涉及文件**：`server/internal/session/types_exchange.go`、`manager_exchange_identity.go`、`manager_exchange_write.go`；`server/internal/agentgw/types.go`、`caller_registry.go`；`server/internal/api/stream_hub_types.go`、`stream_hub_build.go`、`stream_hub_pending.go`、`http_session_message.go`、`http_local_agent_sessions.go`、`ws_session_message.go`、`ws_session_message_queue.go`；`server/internal/api/usecase/session.go`、`session_sender.go`、`session_send.go`、`session_turn_identity_persist.go`、`session_prompt.go`；`server/internal/api/http_session_message_sender_test.go`。
- **必含测试**（含 Review Focus #4）：
  - `TestSessionMessageRejectsTaskSessionFromAgent`（非空 `sender` 打任务会话返 `409 target_is_task_session` + `mindfs task message`；nil `sender` 人类 UI 不受阻）
  - `TestSessionMessageEnforcesHopDepthLimit`（`hop_depth=5` 返 `202`；`hop_depth=6` 返 `409 loop_limit_exceeded`）
  - `TestSessionMessagePersistsSenderAndPrefixesPrompt`（落盘 `Exchange.Sender` + prompt 以 `[AGENT_MESSAGE from=home/sess-1 (agent=antigravity, role=chat)]` 开头）
  - `TestLocalAgentGatewayStampsAuthoritativeSenderAndIncrementsHop`（入站 `hop=2` 的活跃回合经网关出站时自动盖 `hop_depth=3`，无视客户端伪造）
- **验收命令**：
  ```bash
  go test ./server/internal/session/... ./server/internal/agentgw/... ./server/internal/api/... -run 'TestSessionMessage|TestExchange|TestLocalAgentGatewayStamps|TestAllGoFilesStayBelowTheHardLine' -v
  ```
- **提交**：`feat(session): 支持跨会话消息来源信封、防环跳数与任务会话隔离护栏`（尾行 `Scope: G-WN`）

#### Task 7：Relay 安全 20s 分片回合等答 `GET /api/sessions/{key}/turns/{request_id}/wait`
- **输入**：Task 5–6 产物 + 本契约 §2.3、§2.4、§4.1、§4.2、§5.1。
- **涉及文件**：`server/internal/api/stream_hub.go`、`stream_hub_turns.go`、`http_session_turn_wait.go`、`http_routes.go`、`http_local.go`、`http_local_agent_sessions.go`、`ws_session_message.go`、`appcontext_broadcast.go`、`usecase/session.go`、`usecase/session_send.go`、`http_session_turn_wait_test.go`。
- **必含测试**（含 Review Focus #3）：
  - `TestTurnWaitClampsSliceTo20SecondsAndReturnsRunning`（`timeout=120s` 被夹紧至 `turnWaitMaxTimeout` 返回 `200 {status:"running"}`）
  - `TestTurnWaitReturnsReplyTextImmediatelyOnCompletion`（完成即唤醒，带精确 `reply_text` 与 `exchange_seq`；完成后迟到的 waiter 也能立即命中 30m 留存）
  - `TestTurnWaitReturnsAwaitingUserOnAskUser`（目标会话发 `ask_user` 即唤醒并返回 `status:"awaiting_user"` 与 `question_summary`）
  - `TestTurnWaitOverRelaySurvivesMultiSliceWait`（经 `NewRelayHandler` 跨 2 个等待片完成，无 30s 超时且无重复提交）
- **验收命令**：
  ```bash
  go test ./server/internal/api/... -run 'TestTurnWait|TestAllGoFilesStayBelowTheHardLine' -v
  ```
- **提交**：`feat(session): 新增适配 relay 30s 限制的 20s 分片回合等答接口`（尾行 `Scope: G-WN`）

---

### `exec_surface`（`claude/haiku`）— 在 `exec_core` 完成后执行 Task 8，不改动核心导出签名，提交 `Scope: G-WN`

#### Task 8：`mindfs session ...` CLI 子命令、前端 Agent 来源标签与 `mindfs-sessions` Skill 同步
- **输入**：`exec_core` 落地的全部 `/local/api/agent/sessions/*` 网关端点 + `Exchange.Sender` JSON 形状 + 本契约 §2.5、§3、§5.2。
- **涉及文件**：`cli/cmd/agent_cli_session.go`、`cli/cmd/agent_cli_core.go`、`cli/cmd/agent_cli_session_test.go`、`internal/agentskills/skills/mindfs-sessions.md`、`web/src/shared/sessionTypes.ts`、`web/src/hooks/sessionBlocks.ts`、`web/src/hooks/sessionTimeline.ts`、`web/src/app/appSession.ts`、`web/src/app/realtimeWsUserMessage.ts`、`web/src/components/session/AgentSenderBadge.tsx`、`web/src/components/session/SessionViewerUserMessage.tsx`、`web/src/components/session/SessionViewerTimeline.tsx`、`web/tests/agent-sender-badge.test.mjs`。
- **必含测试**（含 Review Focus #3）：
  - `TestCLISessionSendAsyncAndWaitMultiSlice`（异步退 `0` 带 `request_id`；`--wait` 跨两次 `running` 在第三次 `completed` 退 `0` 打印 `reply_text`；`awaiting_user` 退 `13` 打印 `question_summary`；总超时退 `13`）
  - `TestCLISessionSendTaskTargetPrintsRedirectHint`（`409 target_is_task_session` 退 `1`，stderr 含 `mindfs task message`）
  - `TestCLISessionSubcommandsWiring`（覆盖 `list/get/read/create/fork/compact/archive/delete/repoint/diagnose` 与 `--node` 透传，且不破坏存量 `<rootid> -task <n>`）
  - `web/tests/agent-sender-badge.test.mjs`（Vitest：有 `sender` 渲染 `"来自 home / sess-1"` 与 agent 名；人类消息无 `sender` 返回空；`buildTimelineItems` 透传 `sender`）
- **验收命令**：
  ```bash
  go test ./cli/cmd -run 'TestCLISession|TestCoreSubcommands|TestCLIExitCode' -v
  go test ./internal/agentskills/... -v
  go test ./server/internal/api -run 'TestAllGoFilesStayBelowTheHardLine' -v
  (cd web && npx tsc --noEmit && npx vitest run tests/agent-sender-badge.test.mjs tests/reviewer-architecture-rules.test.mjs)
  ```
- **提交**：`feat(cli,web): 新增跨节点 session CLI 子命令与前端 Agent 来源标签`（尾行 `Scope: G-WN`）

---

## 7. 基线测试记录（2026-12-07，`task-161` = `main` @ `b0792faf`）

| 命令 | 真实结果 |
|---|---|
| `go run ./scripts/scope-id check` | PASS：`✓ 全部通过：540 个组号唯一，计划引用全部已登记` |
| `go test -count=1 ./server/internal/session/... ./server/internal/agentgw/... ./cli/cmd/... ./internal/agentskills/...` | PASS：`session` 4.633s / `agentgw` 0.014s / `cli/cmd` 1.639s / `agentskills` 0.010s |
| `go test ./server/internal/api` | PASS：`mindfs/server/internal/api` 70.110s（含 `TestAllGoFilesStayBelowTheHardLine` / `TestLocalAgentGateway` / `TestHTTPSessionMessage` / `TestReplyingSessionsWait` 复跑 0.230s） |
| `go test -count=1 -skip 'TestSendMessageRecordsRouterStepsFromRealAgentCallback' ./server/internal/api/usecase/...` | PASS：`mindfs/server/internal/api/usecase` 26.382s（M2 直接相关定向集 `TestBuildPrompt\|TestBuildRuntimePreamble\|TestClaudeAndCodex\|TestACP\|TestFork\|TestSessionLifecycle\|TestEarlyUser` 0.108s PASS） |
| `go test -count=1 -timeout=45s ./server/internal/api/usecase/...` | 既有阻塞观测：`TestSendMessageRecordsRouterStepsFromRealAgentCallback`（`session_router_steps_test.go:91`，stub `claude-sdk` 子进程握手）卡在打开阶段超过 20s 上限，属 M2 开工前存量环境问题，非 M2 回归；`exec_core` 验收 `usecase` 时可用定向 `-run` 或 `-skip 'TestSendMessageRecordsRouterStepsFromRealAgentCallback'` |
| `cd web && npx tsc --noEmit && npx vitest run tests/activity-meta-pill-unify.test.mjs tests/reviewer-architecture-rules.test.mjs` | PASS：`tsc --noEmit` 0 错误；Vitest 2 files / 8 tests passed (2.58s) |
