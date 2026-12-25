package api

import (
	"context"
	"strings"
	"time"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// ReadRunningToolCall 是 kanban.TaskWakeLiveToolReader 的生产实现：StreamHub 当前活
// 回合/代次闸门 + 可信已解析工具块里该回合显式 running 的长工具。
//
// 只读结构化状态：不访问 Meta["input"]/Text，不扫描转录正文，不新开轮询或 goroutine。
// 失败关闭语义见 kanban.TaskWakeLiveToolReader 的注释。now 为本次观察时刻（探针是
// 事件/身份驱动，不做静默超时，理由同 StreamHub 快照：长工具执行期间本就长时间无事件）。
func (r routerTranscriptReader) ReadRunningToolCall(ctx context.Context, rootID, sessionKey string, now time.Time) (kanban.TaskWakeLiveTool, bool, error) {
	var zero kanban.TaskWakeLiveTool
	if r.app == nil {
		return zero, false, nil
	}
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	if rootID == "" || sessionKey == "" {
		return zero, false, nil
	}
	hub := r.app.GetSessionStreamHub()
	if hub == nil {
		return zero, false, nil
	}
	// 回合/代次闸门：pending 条目只在当前活回合存在。回合结束 ClearSessionPending、
	// 换绑/新回合（MindFSID 变化）、或 StreamHub 重启（内存 pendingSessions 清空）都拿
	// 不到匹配的活回合 → found=false；不回退磁盘 stale running（GetFullToolCall 的磁盘
	// 回退在重启后会把已死工具读成 running）。
	snap, found := hub.PendingSessionSnapshotFound(sessionKey)
	if !found {
		return zero, false, nil
	}
	if snap.RootID != "" && snap.RootID != rootID {
		return zero, false, nil
	}
	turnID := strings.TrimSpace(snap.MindFSID)
	if turnID == "" {
		return zero, false, nil
	}
	live, liveOK := hub.SessionLiveState(sessionKey)
	if !liveOK || !live.Active {
		return zero, false, nil
	}
	manager, err := r.app.GetSessionManager(rootID)
	if err != nil {
		return zero, false, err
	}
	blocks, err := manager.ReadResolvedBlocks(ctx, sessionKey)
	if err != nil {
		return zero, false, err
	}
	// 只在当前 hub 回合的已解析工具块里找显式 running。完成的工具以更高 revision 的
	// complete 取代 running（resolveBlocks 同 (seq,pos) 只留最高 revision）；反复读文件
	// 都是 complete read；静默心跳只动 hub 活跃位/UpdatedAt、不产生 running 块——三者都
	// 不会命中。不读 Body/Meta["input"]/Text，不扫描转录全文。
	for _, block := range blocks {
		if block.Type != session.BlockTypeToolCall || block.ToolCall == nil {
			continue
		}
		call := block.ToolCall
		if strings.TrimSpace(call.Status) != "running" || strings.TrimSpace(call.CallID) == "" {
			continue
		}
		if strings.TrimSpace(block.MindFSID) != turnID {
			// 历史回合/旧绑定残留 running：当前 hub 回合已不同，失败关闭不豁免。
			continue
		}
		return kanban.TaskWakeLiveTool{
			RootID:     rootID,
			SessionKey: sessionKey,
			TurnID:     turnID,
			CallID:     strings.TrimSpace(call.CallID),
			Kind:       string(call.Kind),
			Title:      call.Title,
		}, true, nil
	}
	return zero, false, nil
}

var _ kanban.TaskWakeLiveToolReader = routerTranscriptReader{}
