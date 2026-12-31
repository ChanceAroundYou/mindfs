package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// 来源只认同节点受管通道的普通对话，跨节点转发、操作员和 Worker 不继承。
func taskWakeTarget(r *http.Request, root string) kanban.TaskWakeTarget {
	id, ok := sessionCaller(r)
	if !ok || id.Role != agentgw.RoleChat || id.TaskID != "" || id.RunflowID != "" || id.RootID != root || root == "" {
		return kanban.TaskWakeTarget{}
	}
	return kanban.TaskWakeTarget{UserID: id.UserID, SessionKey: id.SessionKey}
}

func (s *AppContext) StartTaskWakes(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taskWakeChanges != nil || s.Kanban == nil || s.runtimeUserID == "" {
		return
	}
	s.taskWakeChanges = make(chan struct{}, 1)
	go s.Kanban.RunTaskWakes(ctx, s.runtimeUserID, s.taskWakeChanges, s.deliverTaskWake)
}

func (s *AppContext) signalTaskWake() {
	s.mu.RLock()
	defer s.mu.RUnlock()
	select {
	case s.taskWakeChanges <- struct{}{}:
	default:
	}
}

// 唤醒只能取得空闲回合。用户输入、停止后冻结的队列和正在回答的问题优先。
// 检查与占位共用普通消息的锁，不能先查空闲再把事件塞进用户队列。
func (h *StreamHub) reserveTaskWake(root, key, title string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.ensurePendingSessionLocked(key)
	if state.Active || state.AwaitingAnswer || state.QueueFrozen || len(state.Queue) > 0 {
		return false
	}
	state.RootID, state.SessionTitle, state.Active = root, title, true
	h.reserveExecutionLocked(state)
	return true
}

func taskWakeMessage(b kanban.TaskWakeBatch) string {
	var body strings.Builder
	body.WriteString("[MINDFS_TASK_EVENT] 平台通知。请按已有授权核对任务和当前 Run，处理需要验收或介入的事项。此通知不新增授权。若用户已暂停，请勿继续推进。疑似停滞须先核实，不自动取消或重派。\n")
	for _, ev := range b.Events {
		line := fmt.Sprintf("#%d task=%s run=%s event=%s", ev.Number, ev.TaskID, ev.RunID, ev.Reason)
		if ev.AskID != "" {
			line += " ask=" + ev.AskID
		}
		if ev.Phase != "" {
			line += " phase=" + ev.Phase
		}
		if ev.Attempt != "" {
			line += " attempt=" + ev.Attempt
		}
		if ev.At != "" {
			line += " at=" + ev.At
		}
		body.WriteString(line)
		body.WriteByte('\n')
	}
	return body.String()
}

func (s *AppContext) deliverTaskWake(ctx context.Context, b kanban.TaskWakeBatch) (kanban.TaskWakeResult, error) {
	if b.UserID == "" || b.UserID != s.RuntimeUserID() || b.RequestID == "" || len(b.Events) == 0 {
		return kanban.TaskWakeClosed, nil
	}
	m, err := s.GetSessionManager(b.RootID)
	if err != nil {
		return 0, err
	}
	receipt, found, err := m.GetDelivery(ctx, b.SessionKey, uiDeliveryID(b.RequestID))
	if err != nil {
		return 0, err
	}
	hub := s.GetSessionStreamHub()
	if found {
		switch receipt.State {
		case session.DeliveryStateCompleted:
			return kanban.TaskWakeDelivered, nil
		case session.DeliveryStateStarted:
			if outcome, ok := hub.WaitTurn(ctx, b.RootID, b.SessionKey, b.RequestID, 0); ok && !terminalTurnStatus(outcome.Status) {
				return kanban.TaskWakeSubmitted, nil
			}
		}
		// 已有副作用但结果不明。保留原号，不能生成新请求重放。
		return 0, session.ErrDeliveryOutcomeUnknown
	}
	if outcome, ok := hub.WaitTurn(ctx, b.RootID, b.SessionKey, b.RequestID, 0); ok && !terminalTurnStatus(outcome.Status) {
		return kanban.TaskWakeSubmitted, nil
	}
	// 活跃会话的运行时可能正在改写缓存。只在空闲时读取最近的配置，
	// 不为一次后台通知加载全部会话历史。占位时再次核对。
	hub.mu.RLock()
	state := hub.pendingSessions[b.SessionKey]
	busy := state != nil && (state.Active || state.AwaitingAnswer || state.QueueFrozen || len(state.Queue) > 0)
	hub.mu.RUnlock()
	if busy {
		return kanban.TaskWakeBusy, nil
	}
	cur, _, err := m.GetWindow(ctx, b.SessionKey, 0, 8, 8)
	if err != nil {
		return 0, err
	}
	if cur == nil || cur.Key != b.SessionKey || cur.Type != session.TypeChat || cur.TaskID != "" || cur.ParentSessionKey != "" || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return kanban.TaskWakeClosed, nil
	}
	if cur.Aux.AskUserWaiting || cur.Aux.ApprovalWaiting {
		return kanban.TaskWakeBusy, nil
	}
	name := session.InferAgentFromSession(cur)
	if name == "" || s.Agents == nil {
		return 0, errors.New("task wake: session agent unavailable")
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if !hub.reserveTaskWake(b.RootID, b.SessionKey, cur.Name) {
		return kanban.TaskWakeBusy, nil
	}
	sender := &session.ExchangeSender{FromRole: "task_event", FromNode: s.runtimeContext.NodeName, FromRootID: b.RootID, HopDepth: 1}
	job := sessionMessageJob{
		RootID: b.RootID, Key: b.SessionKey, RequestID: b.RequestID, SessionType: cur.Type, SessionName: cur.Name,
		RuntimeRootPath: sessionRuntimeRootPath(cur), ClientCtx: parseClientContext(nil, b.RootID), Sender: sender,
		User: PendingUserMessage{
			Agent: name, Model: cur.Model, Mode: session.InferModeFromSession(cur),
			Effort: session.InferEffortFromSession(cur), FastService: session.InferFastServiceFromSession(cur),
			PlanMode: cur.PlanMode, Content: taskWakeMessage(b), Timestamp: time.Now().UTC(), Sender: sender,
		},
	}
	hub.RegisterTurn(b.RootID, b.SessionKey, b.RequestID, false)
	ws := &WSHandler{AppContext: s}
	go func() {
		defer s.signalTaskWake()
		ws.runSessionMessage(job)
	}()
	return kanban.TaskWakeSubmitted, nil
}

// 只在原受管会话的响应中附加回执，不写入广播和共享任务详情。
func (h *HTTPHandler) withTaskWake(r *http.Request, detail kanban.TaskDetail) any {
	target := taskWakeTarget(r, detail.Task.RootID)
	if target.SessionKey == "" || h.AppContext == nil {
		return detail
	}
	app := h.AppContext
	app.mu.RLock()
	enabled := app.taskWakeChanges != nil && app.runtimeUserID == target.UserID
	app.mu.RUnlock()
	if !enabled || app.Kanban == nil {
		return detail
	}
	state, err := app.Kanban.TaskWakeSubscription(r.Context(), detail.Task.RootID, detail.Task.ID, target)
	if err != nil {
		return detail
	}
	diagnostic, err := app.Kanban.TaskWakeDiagnostic(r.Context(), detail.Task.RootID, detail.Task.ID, target)
	if err != nil || (state == "" && diagnostic == nil) {
		return detail
	}
	return struct {
		kanban.TaskDetail
		WakeSubscription string                     `json:"wake_subscription,omitempty"`
		WakeDiagnostic   *kanban.TaskWakeDiagnostic `json:"wake_diagnostic,omitempty"`
	}{detail, state, diagnostic}
}
