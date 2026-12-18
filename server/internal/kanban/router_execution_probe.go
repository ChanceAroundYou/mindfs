package kanban

import (
	"context"
	"time"
)

// SessionLiveState 是 api 层 StreamHub 暴露的只读快照。
//
// Active 表示这条会话此刻有在飞回合（pending 且未收尾）；EventSeq 是输出事件
// 水位（单调递增，跨回合不清零）；LastEventAt 是最后一次事件到达的时刻。
type SessionLiveState struct {
	Active      bool
	EventSeq    uint64
	LastEventAt time.Time
}

// ExecutionObservation 是执行层此刻的实测事实，挂在每份 Router brief 上：
// 任务会话还开着没有、是不是在回复、输出水位到哪、空闲了多久、还有多少条
// 留言没投递出去。它只读内存与库，不写状态、不发事件。
//
// 与 SupervisionObservation 的分工：Supervision 是「Run/节点投影 + 预算」，
// 本结构是「进程此刻到底有没有在动」。supervision.mode 不再决定它挂不挂。
type ExecutionObservation struct {
	// SessionAlive 表示 StreamHub 里有这条会话的 pending 记录（活着，可能在回复也可能空闲）。
	SessionAlive bool `json:"session_alive"`
	Replying     bool `json:"replying"`
	// OutputSeq 是会话输出事件水位。两次 brief 之间数值不动 = 没有新输出。
	OutputSeq uint64 `json:"output_seq,omitempty"`
	// IdleSeconds 是距最后一次可观察活动（流式事件）的秒数。
	IdleSeconds int `json:"idle_seconds,omitempty"`
	// PendingDeliveries 是 outbox 里尚未 consumed 的留言条数（排队留痕）。
	PendingDeliveries int `json:"pending_deliveries,omitempty"`
	// PendingComments 是还没投递的那几条留言本身。只给条数时 Router 知道有排队
	// 却指不到具体哪条，也就撤不了；这里给出 id 与正文摘录。
	PendingComments []QueuedComment `json:"pending_comments,omitempty"`
	ObservedAt      string          `json:"observed_at"`
}

// attachExecutionObservation 把执行层实测挂到 brief 上。
//
// 不按 supervision.mode 开关：事实始终可见，是否据此采取控制动作由动作校验决定。
func (rs *RouterService) attachExecutionObservation(ctx context.Context, store *TaskStore, task Task, brief *SituationBrief) {
	if rs == nil || rs.service == nil || brief == nil {
		return
	}
	obs := &ExecutionObservation{ObservedAt: nowUTC().Format(time.RFC3339)}
	if live, ok := rs.service.sessionLiveState(task.MainSessionKey); ok {
		obs.SessionAlive = true
		obs.Replying = live.Active
		obs.OutputSeq = live.EventSeq
		if !live.LastEventAt.IsZero() {
			if idle := int(time.Since(live.LastEventAt).Seconds()); idle > 0 {
				obs.IdleSeconds = idle
			}
		}
	}
	if store != nil {
		if pending, err := (&OutboxService{Store: store}).ListPending(ctx, task.ID); err == nil {
			obs.PendingDeliveries = len(pending)
		}
		if queued, err := pendingComments(ctx, store, task.ID); err == nil && len(queued) > 0 {
			obs.PendingComments = queued
		}
	}
	brief.Execution = obs
}
