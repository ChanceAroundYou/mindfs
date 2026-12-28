package types

// EventType defines the type of a session event.
type EventType string

// Event is a normalized session update emitted by any agent backend.
type Event struct {
	Type      EventType
	SessionID string
	Data      any
}

// RouterActivity carries a display phase only. Deltas stay inside the adapter.
type RouterActivity string

const (
	RouterThinking   RouterActivity = "thinking"
	RouterGenerating RouterActivity = "generating"
)

type MessageChunk struct {
	Content         string `json:"content"`
	ParentToolUseID string `json:"parentToolUseId,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	SubagentType    string `json:"subagentType,omitempty"`
	TaskDescription string `json:"taskDescription,omitempty"`
	// MessageID 是 ACP `AgentMessageChunk.MessageId` —— 「这条文本属于哪一条 agent
	// 原生消息」。同一轮的文本可能分属多条消息（dsh 一轮常有多条 `assistant/message`
	// 记录，各自带独立 `messageId`），所以它是**步级**身份，由实时路径随回合结束
	// 写进 `agent_id`，导入侧据此认出「这条已经写过了」（D2/D3/D7）。
	//
	// 只对 ACP 协议有意义；claude 不暴露 assistant message id，恒为空。
	MessageID string `json:"messageId,omitempty"`
	ItemID    string `json:"-"`
}

// MessageCorrection replaces a cumulative provider item. The session layer
// supplies TurnContent for replay. Native routing keys stay process-local.
type MessageCorrection struct {
	ParentToolUseID string `json:"-"`
	TaskID          string `json:"-"`
	ItemID          string `json:"-"`
	Previous        string `json:"-"`
	Content         string `json:"content"`
	TurnContent     string `json:"turnContent"`
}

type ThoughtChunk struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	// Start 是「推理已开始」的时序信号，Content 为空。Codex 的 reasoning summary
	// 要等 item.completed 才完整（流式 summaryTextDelta 被 SDK 攒进 item.text，
	// typed ReasoningItem 只解析 summary），只有 item.started / item.updated 能给出
	// 真实起点。它不进入 WS/前端，由 usecase 用来锚定思考块的位置。
	Start           bool   `json:"start,omitempty"`
	ParentToolUseID string `json:"parentToolUseId,omitempty"`
	TaskID          string `json:"taskId,omitempty"`
	SubagentType    string `json:"subagentType,omitempty"`
	TaskDescription string `json:"taskDescription,omitempty"`
}

type MessageDone struct {
	ContextWindow   ContextWindow `json:"contextWindow"`
	TokenUsage      *TokenUsage   `json:"tokenUsage,omitempty"`
	ParentToolUseID string        `json:"parentToolUseId,omitempty"`
	TaskID          string        `json:"taskId,omitempty"`
	SubagentType    string        `json:"subagentType,omitempty"`
	TaskDescription string        `json:"taskDescription,omitempty"`
}

type RecoveryStatus struct {
	Message string `json:"message"`
}

type TodoItem struct {
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm,omitempty"`
	Status     string `json:"status"`
}

type TodoUpdate struct {
	Items []TodoItem `json:"items"`
}

type PlanUpdate struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	Delta   bool   `json:"delta,omitempty"`
}

type CompactNotice struct {
	ID      string `json:"id,omitempty"`
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
	// PostTokens 是 harness 报告的压缩后上下文大小。Claude 的 SDK 不暴露
	// compact boundary 原始 JSON 里的 postTokens，适配器从转录文件补读；
	// Codex 的 compact item 没有这个数，保持 0 由后续 token_count 更新。
	PostTokens int `json:"post_tokens,omitempty"`
}

type LoginNotice struct {
	Status          string `json:"status"`
	LoginID         string `json:"loginId,omitempty"`
	VerificationURL string `json:"verificationUrl,omitempty"`
	UserCode        string `json:"userCode,omitempty"`
	Error           string `json:"error,omitempty"`
	AuthMode        string `json:"authMode,omitempty"`
	PlanType        string `json:"planType,omitempty"`
	// InputRequired 表示登录进程正在等用户把浏览器里拿到的授权码粘贴回终端；
	// 前端据此渲染输入框，并通过 session.login_input 写回子进程 stdin。
	InputRequired bool `json:"inputRequired,omitempty"`
}

type AskUserQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskUserQuestionItem struct {
	Question    string                  `json:"question"`
	Header      string                  `json:"header,omitempty"`
	Options     []AskUserQuestionOption `json:"options,omitempty"`
	MultiSelect bool                    `json:"multiSelect,omitempty"`
}

type AskUserAnswer struct {
	ToolUseID string            `json:"toolUseId"`
	Answers   map[string]string `json:"answers"`
}

const (
	EventTypeMessageChunk      EventType = "message_chunk"
	EventTypeMessageCorrection EventType = "message_correction"
	EventTypeThoughtChunk      EventType = "thought_chunk"
	EventTypeToolCall          EventType = "tool_call"
	EventTypeToolUpdate        EventType = "tool_update"
	EventTypeTodoUpdate        EventType = "todo_update"
	EventTypePlanUpdate        EventType = "plan_update"
	EventTypeCompact           EventType = "compact_notice"
	EventTypeLogin             EventType = "login_notice"
	EventTypeMessageDone       EventType = "message_done"
	EventTypeRecovery          EventType = "recovery"
	EventTypeRouterActivity    EventType = "router_activity" // 刷新活动时间和当前阶段，不带模型正文。
)
const (
	ToolKindRead       ToolKind = "read"
	ToolKindEdit       ToolKind = "edit"
	ToolKindDelete     ToolKind = "delete"
	ToolKindMove       ToolKind = "move"
	ToolKindSearch     ToolKind = "search"
	ToolKindWebSearch  ToolKind = "web_search"
	ToolKindExecute    ToolKind = "execute"
	ToolKindThink      ToolKind = "think"
	ToolKindFetch      ToolKind = "fetch"
	ToolKindTask       ToolKind = "task"
	ToolKindAskUser    ToolKind = "ask_user"
	ToolKindTodo       ToolKind = "todo"
	ToolKindSwitchMode ToolKind = "switch_mode"
	ToolKindOther      ToolKind = "other"
)
