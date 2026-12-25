package api

import (
	"context"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
)

// 只在当前执行的内存状态中保留仍在执行的命令 ID。磁盘残留、读取、
// 搜索、提问或静默心跳均不能延长豁免。调用方持有 StreamHub 写锁。
func (s *SessionPendingState) trackWakeTool(event StreamEvent) {
	if !s.Active || s.Finishing || s.MindFSID == "" || s.MindFSID != event.MindFSID {
		return
	}
	if event.Type != "tool_call" && event.Type != "tool_call_update" {
		return
	}
	call, ok := event.Data.(agenttypes.ToolCall)
	if !ok {
		return
	}
	id := strings.TrimSpace(call.CallID)
	if id == "" {
		return
	}
	if call.Status != "running" || call.Kind != agenttypes.ToolKindExecute {
		delete(s.runningCommands, id)
		return
	}
	if s.runningCommands == nil {
		s.runningCommands = make(map[string]struct{})
	}
	s.runningCommands[id] = struct{}{}
}

func (r routerTranscriptReader) ReadRunningToolCall(ctx context.Context, rootID, sessionKey string, _ time.Time) (kanban.TaskWakeLiveTool, bool, error) {
	var zero kanban.TaskWakeLiveTool
	if r.app == nil || rootID == "" || sessionKey == "" || ctx.Err() != nil {
		return zero, false, ctx.Err()
	}
	hub := r.app.GetSessionStreamHub()
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	s := hub.pendingSessions[sessionKey]
	if s == nil || !s.Active || s.Starting || s.Finishing || s.RootID != rootID || s.MindFSID == "" {
		return zero, false, nil
	}
	for id := range s.runningCommands {
		return kanban.TaskWakeLiveTool{RootID: rootID, SessionKey: sessionKey, TurnID: s.MindFSID, CallID: id, Kind: string(agenttypes.ToolKindExecute)}, true, nil
	}
	return zero, false, nil
}

var _ kanban.TaskWakeLiveToolReader = routerTranscriptReader{}
