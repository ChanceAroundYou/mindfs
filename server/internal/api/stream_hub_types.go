package api

import (
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

type PendingUserMessage struct {
	Agent            string                  `json:"agent,omitempty"`
	Model            string                  `json:"model,omitempty"`
	ModelDisplayName string                  `json:"model_display_name,omitempty"`
	Mode             string                  `json:"mode,omitempty"`
	Effort           string                  `json:"effort,omitempty"`
	FastService      string                  `json:"fast_service,omitempty"`
	PlanMode         bool                    `json:"plan_mode,omitempty"`
	Content          string                  `json:"content"`
	Timestamp        time.Time               `json:"timestamp"`
	Sender           *session.ExchangeSender `json:"sender,omitempty"`
}

type QueuedUserMessage struct {
	steerOrder    uint64
	waitExecution string
	steerDefaults *PendingUserMessage
	Placement     *SteerPlacement `json:"steer_placement,omitempty"`
	SteerMode     string          `json:"steer_mode,omitempty"`
	SteerToken    string          `json:"steer_token,omitempty"`
	SteerState    string          `json:"steer_state,omitempty"`
	steer         *chatSteerTarget
	autoSteer     bool
	webChat       bool
	ID            string `json:"id"`
	PendingUserMessage
	ClientCtx usecase.ClientContext `json:"-"`
}

type SessionPendingState struct {
	steerSerial           uint64
	steerUser             *PendingUserMessage
	steerNotices          []QueuedUserMessage
	runningCommands       map[string]struct{}
	Activity              SessionActivity
	activityCallID        string
	activityTimers        map[string]int64
	activityRunning       map[string]bool
	activitySubagents     map[string]bool
	activityAGYDispatches map[string]bool
	activityUpdatedAt     time.Time
	ExecutionID           string
	Starting, Finishing   bool
	RootID                string
	SessionTitle          string
	Active                bool
	QueueFrozen           bool
	queueFreezeGeneration uint64
	queueCancelInFlight   bool
	queuePinnedID         string
	User                  *PendingUserMessage
	Queue                 []QueuedUserMessage
	ReplyingList          []StreamEvent
	steerLastTool         string
	steerSeenTools        map[string]bool
	steerAnchorTurn       string
	steerAnchorKind       string
	steerAnchorOffset     int
	steerTextOffset       int
	steerThoughtOffset    int
	BaseExchangeSeq       int
	NextEventSeq          uint64
	Summary               string
	// TurnExcerpt 是当前文本段未截断的累积文本，专供回合结算给 Router；
	// Summary 保持通知/预览用的末尾 1000 字，两者不能互相顶替。
	TurnExcerpt string
	UpdatedAt   time.Time
	// MindFSID 是本条目所属回合的身份（每次 SetPending* 刷新为一个新 mindfs_id）。
	// 清理时带上同一个 id 才生效 —— 见 ClearSessionPending。
	// G-BI 起它沿用主日志行的 mindfs_id 表示（确定性 UUIDv5），不再有第二套编号。
	MindFSID string
	// AwaitingAnswer 表示「有一个 ask_user 提问还没被回答」。
	//
	// 它必须**活过回合结束**：AskUserQuestion 把一个逻辑任务切成两轮，提问轮 done
	// 之后才是它该显示的时候（Agent 在等用户，不是任务结束）。所以回合结束时它
	// 不是被删掉，而是把条目降级成「非 Active 但保留」——见 ClearSessionPending。
	// 与之配套：它**不**参与 Active，于是 IsSessionReplying 为假、不进
	// /api/replying-sessions（那是实心灯），只经 sessionListResponse 的
	// awaiting_answer 字段表达成空心灯。
	AwaitingAnswer bool
	AwaitingCallID string
	// StreamActive 表示「没有在途回合，但回合边界之后仍有活事件在到达」。
	//
	// 回合边界之后的后台任务 / 自主循环仍会经 BroadcastSessionStream 推事件，
	// 但那时 pending 条目已被 ClearSessionPending 删掉，AppendReplyEvent 惰性重建的
	// 新条目 RootID 为空、Active=false —— ListReplyingSessions 正好把它跳过，
	// 客户端 5s 轮询于是每轮误判「刚完成」。这里把「仍在吐流」单独记下来，
	// 只用于 sidecar 上报，**不参与 Active**：
	//   · Active=true 会让 reserveOrQueueSessionMessage 把用户新消息排进队列，
	//     而队列要等下一轮 EndSessionTurn 才排空 —— 而流活跃恰恰没有下一轮；
	//   · Active 也是回合身份门的一部分，流活跃条目不该参与回合结算。
	// 静默上限见 StreamOnlyActiveTTL（真实回合不受静默降级，见 PendingSessionSnapshot）。
	StreamActive bool
	// SubSession 表示这条 pending 属于**子会话**（Claude Code Task / 看板节点 attach 出来的
	// 子代理），不是用户正看着的那条会话。子会话的完成不该弹提醒：父会话那一轮还在跑，
	// 用户要的是「活干完了」，不是「其中一个子任务回来了」。
	//
	// 由 SetPendingReply（首次子代理 attach）或 SetPendingTurnOrigin（续轮按会话
	// 元数据补标）置位。顶层的用户留言在会话没有 parent_session_key 时才是 false。
	SubSession bool
	// TaskSession 表示这条 pending 属于看板任务会话（会话元数据有 task_id）。
	// 它仍会收到「会话完成」（这一轮确实结束了），但任务进入终态时另有独立的
	// 「任务完成」提醒；ask_user 也会标成「任务需要你回答」。
	TaskSession bool
	// SilentCompletion 表示这一轮的完成**不对外提醒**（看板工作流节点等任务子步骤）。
	// 与 SubSession 的区别：子会话是「父回合里派生出来的会话」，这里是一条正常会话，
	// 只是这一轮属于任务的中间步骤，用户要的是任务收尾那一条提醒。
	//
	// 由 executeWorkflowTurn 在节点回合开始时显式置位；顶层对话与直连回合保持 false。
	SilentCompletion bool
	// ToolCalls 数的是**本轮**发起过多少次工具调用。
	//
	// 用途只有一个：回合结算时告诉 Router「这一轮到底有没有真干活」。纯闲聊回合
	// 最后一条 say 不该被提升成任务结论，而 has_output / Summary 都区分不了「读了
	// 三个文件后给出四条待决策项」和「回了一句好的」。每轮在 SetPendingUserAt
	// 重置，AppendReplyEvent 见到工具调用就加一。
	ToolCalls int
	// replyBytes 是 ReplyingList 的近似载荷字节数（文本 + 工具内容），只用于给
	// 待发历史设上限；不需要与真实 JSON 长度逐字相等。
	replyBytes int
}

type ClientStreamStatus string

const (
	ClientStreamStatusReplay ClientStreamStatus = "replay"
	ClientStreamStatusLive   ClientStreamStatus = "live"
)

type ClientReplayState struct {
	Status       ClientStreamStatus
	LastEventSeq uint64
	snapshotSent bool
	conn         *websocket.Conn
}

type ReplyingSessionState struct {
	Activity     *SessionActivity `json:"activity,omitempty"`
	ExecutionID  string           `json:"execution_id,omitempty"`
	Background   bool             `json:"background,omitempty"`
	RootID       string           `json:"rootId"`
	SessionKey   string           `json:"sessionKey"`
	SessionTitle string           `json:"sessionTitle"`
	Status       string           `json:"status"`
	Summary      string           `json:"summary"`
	UpdatedAt    time.Time        `json:"updatedAt"`
	// AwaitingAnswer 表示「该会话有一个 ask_user 提问尚未回答」（空心灯）。
	// 与 Status="replying"（实心灯）互斥表达：一个会话可以 awaiting 但不 replying。
	// 随 /api/replying-sessions 一并下发，避免为这一位单独开第二条状态通道。
	AwaitingAnswer bool `json:"awaiting_answer,omitempty"`
	// SubSession 标记这条属于子会话（见 SessionPendingState.SubSession）。
	// 客户端（安卓后台轮询、Web Push 消费端）据此跳过完成提醒。
	SubSession bool `json:"subSession,omitempty"`
	// TaskSession 标记这条属于任务会话（见 SessionPendingState.TaskSession）。
	// 客户端用它把 ask_user 标成「任务需要你回答」；这一轮完成仍按「会话完成」显示，
	// 任务的终态提醒另走完成账本的 kind:"task:<status>"。
	TaskSession bool `json:"taskSession,omitempty"`
	// Silent 标记这一轮属于任务子步骤（见 SessionPendingState.SilentCompletion）。
	// 消费端同样只跳过完成提醒，不影响「正在回复」指示灯。
	Silent bool `json:"silent,omitempty"`
}

type PendingSessionSnapshot struct {
	RootID       string
	SessionTitle string
	Summary      string
	TurnExcerpt  string
	UpdatedAt    time.Time
	// MindFSID 是这条 pending 所属回合的身份。收尾侧用它交给 EndSessionTurn，
	// 让「无活跃轮的残留 pending」也能走唯一终结器（身份比对仍然生效，
	// 期间若已开出新轮，这次清理由 PendingTurnIDMatches 丢掉）。
	MindFSID string
	// SubSession 与 SessionPendingState.SubSession 同义；Web Push 用它跳过子会话完成。
	SubSession bool
	// TaskSession 与 SessionPendingState.TaskSession 同义；ask_user 用它把标题标成
	// 「任务需要你回答」。完成仍走「会话完成」，任务终态另有「任务完成」。
	TaskSession bool
	// SilentCompletion 与 SessionPendingState.SilentCompletion 同义；Web Push 用它跳过
	// 任务子步骤（工作流节点）的完成提醒。
	SilentCompletion bool
	// ToolCalls 与 SessionPendingState.ToolCalls 同义；回合结算时用作「这一轮真的
	// 干了活」的判据（turn_settled 事件载荷的 tool_calls）。
	ToolCalls int
}

type replayStep struct {
	through     uint64
	activity    *SessionActivity
	executionID string
	turnID      string
	revision    uint64
	epoch       any
	events      []StreamEvent
	live        bool
}

func blank(value string) bool {
	return strings.TrimSpace(value) == ""
}

func cloneEvent(ev StreamEvent) StreamEvent {
	// Timestamp 必须一起搬。重放路径（ReplyingList → collectReplayStep）只走 cloneEvent，
	// 漏掉它客户端就只能回退到「恢复页面的接收时刻」，回复时长把整段后台时间算进去。
	return StreamEvent{Type: ev.Type, Data: ev.Data, EventCursor: ev.EventCursor, Timestamp: ev.Timestamp, MindFSID: ev.MindFSID}
}
