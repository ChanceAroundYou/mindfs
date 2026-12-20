package usecase

import (
	"context"
)

// PendingQuestionClaim 是统一 PendingAsk 对一次回答领取的结果。
// Managed=false 表示这条会话/工具调用没有登记 PendingAsk（例如纯聊天会话），
// 调用方沿用旧路径即可。
type PendingQuestionClaim struct {
	Managed          bool
	AskID            string
	ClaimToken       string
	AlreadyDelivered bool
}

// PendingAskQuestionCoordinator 由 api.AppContext 实现：WS/HTTP 回答入口与
// Router 回答前先经统一 pending_asks 表做 CAS 领取，避免两处同时答同一题。
type PendingAskQuestionCoordinator interface {
	ClaimSessionQuestionAnswer(ctx context.Context, rootID, sessionKey, toolCallID string, answers map[string]string, actor string) (PendingQuestionClaim, error)
	AcknowledgeSessionQuestionAnswer(ctx context.Context, rootID string, claim PendingQuestionClaim, sessionKey, toolCallID string) error
	ReleaseSessionQuestionAnswer(ctx context.Context, rootID string, claim PendingQuestionClaim)
}
