package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

func steerEligibleOrigin(job sessionMessageJob, start usecase.MessageStart) bool {
	if !job.webChat || job.User.Agent != "antigravity" {
		return job.webChat
	}
	u := job.User
	return job.ClientCtx.Selection == nil && !strings.Contains(u.Content, "[file:") && !strings.Contains(u.Content, ".mindfs/upload/") &&
		(u.Model == "" || u.Model == start.Model) && (u.Mode == "" || u.Mode == start.Mode) && (u.Effort == "" || u.Effort == start.Effort)
}

func (h *WSHandler) chatSteerTarget(job sessionMessageJob) *chatSteerTarget {
	if !job.webChat || job.RequestID == "" || !chatSteerAgent(job.User.Agent) || job.Sender != nil || job.DirectInterventionKind != "" {
		return nil
	}
	pool := h.AppContext.GetAgentPool()
	if pool == nil {
		return nil
	}
	runtime, ok := pool.Get(wsAgentPoolSessionKey(job.Key, job.User.Agent))
	if !ok {
		return nil
	}
	agent, ok := runtime.(types.ChatSteerer)
	if !ok {
		return nil
	}
	turn, send := agent.ChatSteerTarget()
	if turn == "" || send == nil {
		return nil
	}
	return &chatSteerTarget{root: job.RootID, turn: turn, send: send}
}

func deliverChatSteer(ctx context.Context, send func(context.Context, string) (types.SteerReceipt, error), text, mode string) (status string) {
	status = "unknown"
	defer func() {
		if recover() != nil {
			status = "unknown"
		}
	}()
	receipt, err := send(ctx, text)
	if receipt == types.SteerReceiptRejected {
		return "rejected"
	}
	if mode == batchSteerMode || mode == agySteerMode {
		if receipt == types.SteerReceiptSent && err == nil {
			if mode == agySteerMode {
				return "agy_sent"
			}
			return "sent"
		}
		return "unknown"
	}
	if receipt == types.SteerReceiptConfirmed && err == nil {
		return "confirmed"
	}
	return status
}

func (h *WSHandler) handleSessionQueueSteer(clientID string, req WSRequest) {
	root := getString(req.Payload, "root_id")
	key := getString(req.Payload, "session_key")
	id := getString(req.Payload, "queue_id")
	hub := h.AppContext.GetSessionStreamHub()
	result := WSResponse{Type: "session.queue.steer_result", Payload: map[string]any{"root_id": root, "session_key": key, "queue_id": id, "status": "stale"}}
	q, ok := hub.claimChatSteer(root, key, id, getString(req.Payload, "steer_token"), getString(req.Payload, "steer_mode"))
	if !ok {
		hub.SendToClient(clientID, result)
		hub.replayQueueToClient(root, clientID, key)
		return
	}
	ctx, cancel := q.steer.ctx, q.steer.cancel
	if ctx == nil {
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	}
	defer cancel()
	hub.BindSessionClient(key, clientID)
	hub.BroadcastSessionQueueUpdated(root, key, nil)
	h.deliverClaimedChatSteerWithContext(root, key, q, ctx)
}

func (h *WSHandler) deliverClaimedChatSteer(root, key string, q QueuedUserMessage) {
	ctx, cancel := q.steer.ctx, q.steer.cancel
	if ctx == nil {
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	}
	defer cancel()
	h.deliverClaimedChatSteerWithContext(root, key, q, ctx)
}

func (h *WSHandler) deliverClaimedChatSteerWithContext(root, key string, q QueuedUserMessage, ctx context.Context) {
	hub := h.AppContext.GetSessionStreamHub()
	id := q.ID
	result := WSResponse{Type: "session.queue.steer_result", Payload: map[string]any{"root_id": root, "session_key": key, "queue_id": id, "status": "stale"}}
	// Delivery outlives a disconnected tab. The adapter bounds both pipe writes
	// and response waits and rejects a target that has already ended.
	finish, err := h.startSteerJournal(root, key, q)
	settled := make(chan struct{})
	defer func() {
		if settled != nil {
			close(settled)
		}
	}()
	status := "unknown"
	if err == nil {
		if q.SteerMode == agySteerMode {
			ctx = types.WithSteerSettled(ctx, settled)
			ctx = types.WithSteerSubmitted(ctx, func() {
				if hub.markAGYSubmitted(root, key, q) {
					h.resumeAfterSteer(root, key)
				}
			})
		}
		status = deliverChatSteer(ctx, q.steer.send, q.Content, q.SteerMode)
	} else if !errors.Is(err, session.ErrChatSteerConflict) {
		// No transport attempted. Keep the original input for ordinary delivery.
		status = "rejected"
	}
	if status == "confirmed" || status == "sent" || status == "agy_sent" {
		manager, err := h.AppContext.GetSessionManager(root)
		if err != nil || manager == nil || manager.AppendChatSteerAt(key, q.steer.seq, q.steer.turn, id, q.Content, q.steer.anchorTool, status, q.steer.anchorKind, q.steer.anchorOffset, q.steer.anchorTimestamp) != nil {
			status = "record_failed"
		} else {
			result.Payload["content"] = q.Content
			result.Payload["user_seq"] = q.steer.seq
			result.Payload["mindfs_id"] = q.steer.turn
			result.Payload["steer_anchor_tool"] = q.steer.anchorTool
			result.Payload["steer_anchor_kind"] = q.steer.anchorKind
			result.Payload["steer_anchor_offset"] = q.steer.anchorOffset
			result.Payload["steer_timestamp"] = q.steer.anchorTimestamp
		}
	}
	status = hub.finishChatSteer(root, key, q, status)
	if finish != nil {
		finish(status)
	}
	close(settled)
	settled = nil
	result.Payload["status"] = status
	for _, cid := range hub.GetSessionClientIDs(key, false) {
		hub.SendToClient(cid, result)
	}
	if status == "confirmed" || status == "sent" || status == "agy_sent" {
		h.resumeAfterSteer(root, key)
		return
	}
	hub.BroadcastSessionQueueUpdated(root, key, nil)
	h.startNextQueuedSessionMessage(root, key)
}

func (h *WSHandler) resumeAfterSteer(root, key string) {
	hub := h.AppContext.GetSessionStreamHub()
	next, ok := hub.claimNextAutoSteer(root, key)
	hub.BroadcastSessionQueueUpdated(root, key, nil)
	if ok {
		go h.deliverClaimedChatSteer(root, key, next)
		return
	}
	h.startNextQueuedSessionMessage(root, key)
}
