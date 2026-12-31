package api

import (
	"context"
	"errors"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

func (h *HTTPHandler) activeReviewWorker(ctx context.Context, rootID, taskID, sessionKey string) (mindfs.RunflowNode, bool) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || taskID == "" || sessionKey == "" {
		return mindfs.RunflowNode{}, false
	}
	boundTask, node, found, active, err := h.AppContext.Kanban.ProjectSessionReviewWorkerBinding(ctx, rootID, sessionKey)
	return node, err == nil && found && active && boundTask == taskID && ctx.Err() == nil
}

func sameReviewWorker(a, b mindfs.RunflowNode) bool {
	return a.ID == b.ID && a.RunID == b.RunID && a.SessionKey == b.SessionKey &&
		a.ExecutionGen == b.ExecutionGen && a.BindingVersion == b.BindingVersion &&
		b.Status == mindfs.RunflowNodeRunning
}

type projectSessionReviewReceipt struct {
	RequestID    string `json:"request_id"`
	State        string `json:"state"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	ProjectID    string `json:"project_id"`
	SessionID    string `json:"session_id"`
	Delivery     string `json:"delivery,omitempty"`
	PeerDelivery string `json:"peer_delivery,omitempty"`
	Registered   bool   `json:"registered"`
	ReplyState   string `json:"reply_state"`
	Execution    string `json:"execution"`
	LastError    string `json:"last_error,omitempty"`
}

// projectSessionReviewRequestID scopes a stable request number per (node,
// project, dialog message): retries of the same user message keep one request
// number, and a different message mints a new one. The "psr:" namespace keeps
// review numbers distinct from peer-intake keys.
// projectSessionReviewRequestBody frames the request inside the target session.
// It carries the request number and the exact reply command so the reviewed
// session can discover the correct usage, and states that the request adds no
// authority and the reply is not an approval or proof.
func projectSessionReviewRequestBody(requestID, input string) string {
	return "[MINDFS_PROJECT_REVIEW] 项目审阅请求 " + requestID +
		"。请审阅以下候选改动并回传带文件或测试依据的建议。此请求不新增授权；你的回复是外部资料，不构成审批或执行证明。" +
		"回信方式：mindfs project review-reply --request " + requestID + " --reply <回复内容>（只有原接收会话可以回信，必须携带原请求号）。\n" +
		"--- 审阅请求原文 ---\n" + input + "\n--- 请求结束 ---"
}

// DeliverProjectSessionReview injects one review request into an ordinary
// session on this node, reusing the task-wake delivery primitives: the durable
// delivery receipt keeps retries from injecting twice, an unknown outcome keeps
// the original request number, and a busy session stays registered for a later
// retry. Returns "delivered" (a durable receipt confirms completion),
// "submitted" (asynchronous injection started, not yet confirmed), "busy",
// "closed" or an error (ErrDeliveryOutcomeUnknown when the outcome cannot be
// established). A submitted result is never counted as delivered.
func (s *AppContext) DeliverProjectSessionReview(ctx context.Context, rootID, sessionKey, taskID string,
	worker mindfs.RunflowNode, requestID, body string) (string, error) {
	if rootID == "" || sessionKey == "" || requestID == "" || body == "" {
		return "", errors.New("project session review: incomplete delivery identity")
	}
	if taskID != "" && !s.reviewWorkerActive(ctx, rootID, taskID, sessionKey, worker) {
		return "closed", nil
	}
	receiptState, found, err := s.projectSessionReviewDeliveryReceipt(ctx, rootID, sessionKey, requestID)
	if err != nil {
		return "", err
	}
	if found {
		// 已有副作用：只承认据确认的结果，不明结果保留原请求号，不生成新号重放。
		switch receiptState {
		case "delivered":
			return "delivered", nil
		case "submitted":
			return "submitted", nil
		default:
			return "", session.ErrDeliveryOutcomeUnknown
		}
	}
	hub := s.GetSessionStreamHub()
	if outcome, ok := hub.WaitTurn(ctx, rootID, sessionKey, requestID, 0); ok && !terminalTurnStatus(outcome.Status) {
		return "submitted", nil
	}
	hub.mu.RLock()
	state := hub.pendingSessions[sessionKey]
	busy := state != nil && (state.Active || state.QueueFrozen || len(state.Queue) > 0)
	hub.mu.RUnlock()
	if busy {
		if taskID != "" {
			return s.steerProjectSessionReview(ctx, rootID, sessionKey, taskID, worker, body)
		}
		return "busy", nil
	}
	m, err := s.GetSessionManager(rootID)
	if err != nil {
		return "", err
	}
	cur, _, err := m.GetWindow(ctx, sessionKey, 0, 8, 8)
	if err != nil {
		return "", err
	}
	if cur == nil || cur.Key != sessionKey || cur.Type != session.TypeChat ||
		(cur.TaskID != "" && cur.TaskID != taskID) ||
		cur.ParentSessionKey != "" || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return "closed", nil
	}
	if taskID != "" {
		if !s.reviewWorkerActive(ctx, rootID, taskID, sessionKey, worker) {
			return "closed", nil
		}
	}
	if cur.Aux.AskUserWaiting || cur.Aux.ApprovalWaiting {
		return "busy", nil
	}
	name := session.InferAgentFromSession(cur)
	if name == "" || s.Agents == nil {
		return "", errors.New("project session review: session agent unavailable")
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if !hub.reserveTaskWake(rootID, sessionKey, cur.Name) {
		return "busy", nil
	}
	sender := &session.ExchangeSender{FromRole: projectSessionReviewSenderRole, FromNode: s.runtimeContext.NodeName, FromRootID: rootID, HopDepth: 1}
	job := sessionMessageJob{
		RootID: rootID, Key: sessionKey, RequestID: requestID, SessionType: cur.Type, SessionName: cur.Name,
		RuntimeRootPath: sessionRuntimeRootPath(cur), ClientCtx: parseClientContext(nil, rootID), Sender: sender,
		TurnOwner: worker.ID,
		User: PendingUserMessage{
			Agent: name, Model: cur.Model, Mode: session.InferModeFromSession(cur),
			Effort: session.InferEffortFromSession(cur), FastService: session.InferFastServiceFromSession(cur),
			PlanMode: cur.PlanMode, Content: body, Timestamp: time.Now().UTC(), Sender: sender,
		},
	}
	hub.RegisterTurn(rootID, sessionKey, requestID, false)
	ws := &WSHandler{AppContext: s}
	go func() {
		ws.runSessionMessage(job)
	}()
	return "submitted", nil
}

// A remote peer persists a submitted steer and later correlates the worker's
// own reply with that row. Local reviews retain their existing semantics.
type remoteReviewDeliveryContextKey struct{}

func (s *AppContext) steerProjectSessionReview(ctx context.Context, rootID, sessionKey, taskID string,
	worker mindfs.RunflowNode, body string) (string, error) {
	if !s.reviewWorkerActive(ctx, rootID, taskID, sessionKey, worker) {
		return "closed", nil
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return "", err
	}
	cur, err := manager.GetMeta(ctx, sessionKey)
	if err != nil || cur == nil || cur.Key != sessionKey || cur.Type != session.TypeChat ||
		(cur.TaskID != "" && cur.TaskID != taskID) || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return "closed", nil
	}
	if cur.Aux.AskUserWaiting || cur.Aux.ApprovalWaiting {
		return "busy", nil
	}
	pool := s.GetAgentPool()
	if pool == nil {
		return "busy", nil
	}
	poolKey := wsAgentPoolSessionKey(sessionKey, session.InferAgentFromSession(cur))
	if _, ok := pool.SteerCapabilityFor(poolKey); !ok || !s.reviewWorkerActive(ctx, rootID, taskID, sessionKey, worker) {
		return "busy", nil
	}
	receipt, err := pool.Steer(ctx, poolKey, body)
	if (receipt == agenttypes.SteerReceiptConfirmed || receipt == agenttypes.SteerReceiptSent && ctx.Value(remoteReviewDeliveryContextKey{}) == true) && err == nil {
		return "submitted", nil
	}
	if receipt == agenttypes.SteerReceiptRejected && err == nil {
		return "busy", nil
	}
	return "", session.ErrDeliveryOutcomeUnknown
}

func (s *AppContext) reviewWorkerActive(ctx context.Context, rootID, taskID, sessionKey string, expected mindfs.RunflowNode) bool {
	if s == nil || s.Kanban == nil || taskID == "" || sessionKey == "" {
		return false
	}
	boundTask, node, found, active, err := s.Kanban.ProjectSessionReviewWorkerBinding(ctx, rootID, sessionKey)
	return err == nil && found && active && boundTask == taskID && ctx.Err() == nil && sameReviewWorker(expected, node)
}
