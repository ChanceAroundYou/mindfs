package usecase

import (
	"context"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

// finishSendTurn 处理回合收尾：运行时成功/失败上报与会话卫生推进。
func (s *Service) finishSendTurn(in SendMessageInput, current *session.Session, sendErr error, lastContextWindow agenttypes.ContextWindow) error {
	prober := s.Registry.GetProber()
	if sendErr != nil && !isCanceledTurnError(sendErr) {
		if prober != nil {
			prober.ReportRuntimeFailure(in.Agent, sendErr)
		}
		return sendErr
	} else if prober != nil {
		prober.ReportSuccess(in.Agent)
	}
	// 回合正常结束才推进会话卫生：取消的回合不算「用户又聊了一轮」。
	if sendErr == nil && s.finishHygieneTurn(in, current, lastContextWindow.TotalTokens, lastContextWindow.ModelContextWindow) {
		s.scheduleHygieneAutoCompact(in, hygieneHarnessForSession(current))
	}
	return nil
}

// turnPersistenceTimeout 是回合结束后落盘阶段自己的上限：它只覆盖本地写库，
// 不该跟模型调用共用一个死线。
const turnPersistenceTimeout = 30 * time.Second

// turnPersistenceContext 剥掉回合 ctx 的死线与取消，给落盘阶段一个独立上限。
// 值（trace、exchange 元数据等）保留，所以日志与块流身份不变。
func turnPersistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), turnPersistenceTimeout)
}
