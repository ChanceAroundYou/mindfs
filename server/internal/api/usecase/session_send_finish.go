package usecase

import (
	"context"
	"strings"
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
	// 只解除已溢出恢复的失败标记。正常回合结束不调度压缩。
	if sendErr == nil && !in.hygieneCompact && hygieneAppliesToSession(current) && !strings.HasPrefix(strings.TrimSpace(in.Content), "/") {
		s.hygieneTracker().clearRecoveredFailure(in.RootID, in.Key, hygieneHarnessForSession(current), lastContextWindow.TotalTokens, lastContextWindow.ModelContextWindow)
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
