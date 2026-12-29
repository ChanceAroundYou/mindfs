package api

// SessionStreamActive 报告会话是否处在「没有登记回合、但仍在出流」的窗口内。
//
// 这就是停止按钮此前够不着的状态：CLI 自发代次（task-notification / 后台子代理
// 回执 / 自动压缩后续跑）不经过 SendMessage，activeTurns 里没有条目，取消请求
// 落到 active==nil 分支静默丢弃，而流事件还在把这条会话报成「回复中」
// （2026-12-12 现场：三次 session.cancel 全部 target_turn=0）。
func (h *StreamHub) SessionStreamActive(sessionKey string) bool {
	if blank(sessionKey) {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return streamOnlyActiveLocked(h.pendingSessions[sessionKey])
}

// ClearStreamActivePending 丢弃「只有流事件撑着」的会话投影，返回是否删除。
//
// 只在 Active / AwaitingAnswer / 队列都为空时生效：这些字段任一非空说明条目还背着
// 真实回合或用户留言，删除会丢状态。若删除后仍有事件抵达，AppendStreamEvent 会
// 惰性重建条目并重新点亮 —— 调用方不需要等待流真正静默。
func (h *StreamHub) ClearStreamActivePending(sessionKey string) bool {
	if blank(sessionKey) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.pendingSessions[sessionKey]
	if state == nil || state.Active || state.AwaitingAnswer || len(state.Queue) > 0 || len(state.steerNotices) > 0 {
		return false
	}
	delete(h.pendingSessions, sessionKey)
	h.clearReplayStatesForSessionLocked(sessionKey)
	return true
}
