package api

import (
	"context"
	"errors"
	"mindfs/server/internal/kanban"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"mindfs/server/internal/agentgw"
)

// approvalWaitMaxSlice 是长轮询单片上限；与 /api/sessions/.../wait 一致
// （relay 30s 头超时下留余量）。CLI 的 --timeout 是跨片总预算，不在这里实现。
const approvalWaitMaxSlice = 20 * time.Second

// approvalWaitSlice 把请求的 timeout 夹紧到单次 HTTP 响应能等待的时长。
func approvalWaitSlice(requested time.Duration) time.Duration {
	if requested <= 0 {
		return approvalWaitMaxSlice
	}
	if requested > approvalWaitMaxSlice {
		return approvalWaitMaxSlice
	}
	return requested
}

// handleLocalAgentApprovals 是本地 CLI 网关的审批面。全部先过 localAgentCaller
// （回环 + 主机 + CLI 令牌）。decide 不在此暴露 —— 决定权只在浏览器。
func (h *HTTPHandler) handleLocalAgentApprovals(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.localAgentCaller(w, r); !ok {
		return
	}
	if h.pendingAskApprovalLifecycle() == nil || h.approvalUserID() == "" {
		respondApprovalError(w, agentgw.ErrApprovalStoreNotReady)
		return
	}
	const marker = "/local/api/agent/approvals"
	rest := strings.TrimPrefix(r.URL.Path, marker)
	rest = strings.Trim(rest, "/")

	userID := h.approvalUserID()
	if rest == "" {
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		h.localAgentApprovalsList(w, r, userID)
		return
	}

	parts := strings.Split(rest, "/")
	id := strings.TrimSpace(parts[0])
	action := ""
	if len(parts) > 1 {
		action = strings.TrimSpace(parts[1])
	}
	if id == "" || len(parts) > 2 {
		respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
		return
	}

	switch action {
	case "":
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		a, err := h.localApproval(r.Context(), userID, id)
		if err != nil {
			respondApprovalError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, a)
	case "wait":
		if r.Method != http.MethodGet {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		h.localAgentApprovalsWait(w, r, userID, id)
	case "cancel":
		if r.Method != http.MethodPost {
			respondError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		if _, err := h.localApproval(r.Context(), userID, id); err != nil {
			respondApprovalError(w, err)
			return
		}
		ask, err := h.pendingAskApprovalLifecycle().CancelTaskApprovalForUser(r.Context(), id, userID, "approval_cancelled")
		if err != nil {
			respondPendingAskApprovalError(w, err)
			return
		}
		h.AppContext.PendingApprovalChanged(r.Context(), ask)
		respondJSON(w, http.StatusOK, map[string]any{"approval": localApprovalView(ask)})
	default:
		// decide 及任何未知子路径一律 404 route_not_found：工具面不暴露决定权。
		respondJSON(w, http.StatusNotFound, map[string]any{
			"error": "route_not_found",
			"code":  "route_not_found",
		})
	}
}

func (h *HTTPHandler) localAgentApprovalsList(w http.ResponseWriter, r *http.Request, userID string) {
	opts := agentgw.ApprovalListOptions{
		UserID: userID,
		RootID: strings.TrimSpace(r.URL.Query().Get("root")),
		Status: agentgw.ApprovalStatus(strings.TrimSpace(r.URL.Query().Get("status"))),
		After:  strings.TrimSpace(r.URL.Query().Get("after")),
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
			return
		}
		opts.Limit = n
	}
	asks, err := h.pendingAskApprovalLifecycle().ListTaskApprovals(r.Context())
	if err != nil {
		respondPendingAskApprovalError(w, err)
		return
	}
	var after time.Time
	if opts.After != "" {
		after, err = time.Parse(time.RFC3339Nano, opts.After)
		if err != nil {
			respondApprovalCode(w, 400, "invalid_request")
			return
		}
	}
	rows := []agentgw.Approval{}
	seen := map[string]bool{}
	for _, ask := range asks {
		if !ownedAction(ask, userID) || seen[ask.ID] || opts.RootID != "" && ask.RootID != opts.RootID || !ask.UpdatedAt.After(after) {
			continue
		}
		row := localApprovalView(ask)
		if opts.Status != "" && row.Status != opts.Status {
			continue
		}
		seen[ask.ID] = true
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].UpdatedAt.Equal(rows[j].UpdatedAt) {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].UpdatedAt.Before(rows[j].UpdatedAt)
	})
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	rows = rows[:min(len(rows), opts.Limit, 200)]
	respondJSON(w, http.StatusOK, map[string]any{"approvals": rows})
}

func (h *HTTPHandler) localAgentApprovalsWait(w http.ResponseWriter, r *http.Request, userID, id string) {
	var requested time.Duration
	if raw := strings.TrimSpace(r.URL.Query().Get("timeout")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			respondApprovalCode(w, http.StatusBadRequest, "invalid_request")
			return
		}
		requested = d
	}
	timer := time.NewTimer(approvalWaitSlice(requested))
	defer timer.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	timedOut := false
	for {
		row, err := h.localApproval(r.Context(), userID, id)
		if err != nil {
			respondApprovalError(w, err)
			return
		}
		terminal := row.Status != agentgw.ApprovalPending && row.Status != agentgw.ApprovalApproved && row.Status != agentgw.ApprovalExecuting
		if terminal || timedOut {
			respondJSON(w, 200, map[string]any{"approval": row, "timed_out": !terminal})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
			timedOut = true
		case <-tick.C:
		}
	}
}

func ownedAction(a kanban.PendingAsk, user string) bool {
	return user != "" && a.UserID == user && a.Kind == kanban.PendingAskKindApproval && a.Source == kanban.PendingAskSourceActionGate
}

func (h *HTTPHandler) localApproval(ctx context.Context, user, id string) (agentgw.Approval, error) {
	a, err := h.pendingAskApprovalLifecycle().GetTaskApproval(ctx, id)
	if errors.Is(err, kanban.ErrPendingAskNotFound) || err == nil && !ownedAction(a, user) {
		return agentgw.Approval{}, agentgw.ErrApprovalNotFound
	}
	if err != nil {
		return agentgw.Approval{}, err
	}
	return localApprovalView(a), nil
}

// Preserve CLI response fields without exposing a claim token or action payload.
func localApprovalView(a kanban.PendingAsk) agentgw.Approval {
	node, _ := a.ActionTarget["node_id"].(string)
	root, _ := a.ActionTarget["root_id"].(string)
	row := agentgw.Approval{ID: a.ID, UserID: a.UserID, OriginNode: a.OriginNode, OriginRootID: a.RootID, OriginTaskID: a.TaskID, OriginSession: a.SessionKey,
		CallerAgent: a.CallerAgent, CallerRole: a.CallerRole, DecisionID: a.DecisionID, TargetNode: node, TargetRootID: root, ActionKind: a.ActionKind, Summary: a.ActionSummary, Reason: a.ActionReason,
		Status: agentgw.ApprovalStatus(a.Status), CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, DecisionNote: a.DecisionNote, DecidedBy: string(a.DecidedBy), DecidedAt: a.DecidedAt, ExecutionError: a.ExecutionError}
	if a.ExpiresAt != nil {
		row.ExpiresAt = *a.ExpiresAt
		if row.Status == agentgw.ApprovalPending && !time.Now().Before(row.ExpiresAt) {
			row.Status = agentgw.ApprovalExpired
		}
	}
	if status, ok := a.ExecutionResult["status"].(float64); ok {
		row.ExecutionStatus = int(status)
	}
	return row
}
