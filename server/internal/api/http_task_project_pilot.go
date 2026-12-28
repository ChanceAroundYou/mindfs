package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// 只读返回任务的试点资格。服务层的原因可能含有内部错误、其他任务或绑定标识，
// 因此只投影结构化事实。资格不代替动作授权。
func (h *HTTPHandler) handleTaskProjectPilotPreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	rootID := taskActivityRootID(r)
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || rootID == "" || taskID == "" || len(q["root_id"]) > 1 || len(q["root"]) > 1 ||
		(q.Has("root") && strings.TrimSpace(q.Get("root")) != rootID) ||
		(q.Has("root_id") && strings.TrimSpace(q.Get("root_id")) != rootID) {
		respondError(w, http.StatusBadRequest, errInvalidRequest("task id and unambiguous root_id required"))
		return
	}
	// 先核对当前账户登记的根，不能只依赖服务缓存中可能仍在的任务库。
	if svc.Roots == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("preflight unavailable"))
		return
	}
	if !h.projectPilotRootExists(svc, rootID) {
		respondError(w, http.StatusNotFound, errInvalidRequest("task not found"))
		return
	}
	result, err := svc.ProjectPilotPreflight(r.Context(), rootID, taskID)
	if errors.Is(err, kanban.ErrProjectCutoverTaskNotFound) || errors.Is(err, kanban.ErrProjectCutoverTargetMismatch) {
		respondError(w, http.StatusNotFound, errInvalidRequest("task not found"))
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, errInvalidRequest("preflight unavailable"))
		return
	}
	out := map[string]any{
		"root_id":                       result.RootID,
		"task_id":                       result.TaskID,
		"binding_state":                 result.BindingState,
		"owner":                         result.Owner,
		"owner_recorded":                result.OwnerRecorded,
		"phase":                         result.Phase,
		"frozen":                        result.Frozen,
		"generation":                    result.Generation,
		"unresolved_claims":             result.UnresolvedClaims,
		"main_same_generation":          result.MainSameGeneration,
		"explicit_pilot":                result.ExplicitPilot,
		"eligible":                      result.Pilot.Eligible,
		"action_authorization_required": result.ActionAuthorizationRequired,
	}
	if result.BindingState == kanban.ProjectPilotBindingBound && result.MainSameGeneration && !lifecycleForwarded(r) {
		if recovery := svc.TaskAcceptanceRecovery(r.Context(), rootID, taskID); recovery != nil {
			out["recovery"] = recovery
		}
	}
	if result.ExplicitPilot {
		out["pilot_reason"] = result.Pilot.Reason
		out["pilot_expired"] = result.PilotExpired
		if !result.PilotExpiresAt.IsZero() {
			out["pilot_expires_at"] = result.PilotExpiresAt
		}
		out["pilot_renewable"] = result.PilotRenewable
	}
	if c := h.AppContext.ProjectPilotControl; c != nil && c.Snapshot != nil && !lifecycleForwarded(r) {
		out["pilot_unavailable"] = true
		if view, err := c.Snapshot(r.Context(), result); err == nil && view.Token != "" {
			delete(out, "pilot_unavailable")
			out["can_propose"] = view.Propose != nil
			out["can_initialize"] = view.Initialize != nil
			out["controls_enabled"] = true
			out["binding_token"] = view.Token
			out["adapter_ready"] = view.AdapterReady
			out["read_mandate_active"] = view.Active
			out["read_mandate_generation"] = view.Generation
			out["pilot_registered"] = result.ExplicitPilot
		}
	}
	respondJSON(w, http.StatusOK, out)
}

// AppContext.GetRoot 会清理已消失目录的登记，预检只读核对。
func (h *HTTPHandler) projectPilotRootExists(svc *kanban.Service, rootID string) bool {
	if dirs := h.AppContext.Dirs; dirs != nil {
		root, ok := dirs.Get(rootID)
		if !ok || root.ID != rootID {
			return false
		}
		exists, err := managedRootExists(root)
		return err == nil && exists
	}
	root, err := svc.Roots.GetRoot(rootID)
	return err == nil && root.ID == rootID
}
