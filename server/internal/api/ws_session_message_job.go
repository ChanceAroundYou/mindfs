package api

import (
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

type sessionMessageJob struct {
	webChat          bool
	RootID           string
	RuntimeRootPath  string
	Key              string
	RequestID        string
	TurnOwner        string
	SessionType      string
	SessionName      string
	Shell            string
	TerminalCols     int
	User             PendingUserMessage
	ClientCtx        usecase.ClientContext
	ExcludeClientID  string
	Queued           bool
	DisableAutoSteer bool
	// OverflowResume 表示这一轮是「上下文溢出、压缩成功后自动重发」（G-QT）：
	// 不广播 user_message（原消息已经在列表里），改用 pending 续上同一个回合。
	OverflowResume bool
	// ReuseUserTurn 非空时复用已落盘的用户回合，不新增 user 行。
	ReuseUserTurn *usecase.UserTurnIdentity
	// Sender 是跨节点 agent 互聊的来源信封（CUSTOM(M2)）；人类 UI 为 nil。
	Sender *session.ExchangeSender
	// DirectInterventionKind 非空表示受管会话的人类直接干预；consultation 不改委托。
	DirectInterventionKind string
}
