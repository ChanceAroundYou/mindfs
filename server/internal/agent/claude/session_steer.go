package claude

import (
	"context"
	"strings"

	types "mindfs/server/internal/agent/types"
)

// SupportsSteer 声明 Claude 适配器支持中途注入：CLI 在忙时会把 stdin 上的
// 用户消息折叠进正在跑的 generation（见 handleUserMessage 的 absorbed_mid_turn
// 分支），所以留言不必等回合结束再排 FIFO。
func (s *session) SupportsSteer() bool {
	return s != nil && s.stream != nil
}

// Steer 把一条用户留言写进活动回合的 stdin。
//
// 只在这条会话确实有回合在跑时注入：空闲时写入会开启一个没有 waiter 的
// generation，结果会被当作未知回声处理。写入成功只代表消息进了 CLI 的输入队列，
// 不代表 provider 已确认，因此回执是 sent 而不是 confirmed。
func (s *session) Steer(ctx context.Context, sessionKey, msg string) (types.SteerReceipt, error) {
	if s == nil || s.stream == nil {
		return types.SteerReceiptRejected, nil
	}
	body := strings.TrimSpace(msg)
	if body == "" {
		return types.SteerReceiptRejected, nil
	}
	if !s.hasActiveTurn() {
		return types.SteerReceiptRejected, nil
	}
	if err := s.stream.Send(ctx, body); err != nil {
		return types.SteerReceiptUnknown, err
	}
	return types.SteerReceiptSent, nil
}

func (s *session) hasActiveTurn() bool {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	return len(s.turns) > 0
}
