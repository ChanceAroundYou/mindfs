package api

import (
	"net/http"
	"strings"

	"mindfs/server/internal/controlsync"
)

// publishWorkerDraftViaRelay 把 worker 本地草稿送到主控发布，绝不写控制面库。
// 发布成功后把返回版本写入只读镜像，供本机解析使用。
func (h *HTTPHandler) publishWorkerDraftViaRelay(w http.ResponseWriter, r *http.Request, id, confirmedRevision string) {
	if h.AppContext == nil || h.AppContext.WorkflowRelay == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("workflow relay not configured"))
		return
	}
	local := h.localWorkflowStore()
	if local == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("local workflow store unavailable"))
		return
	}
	draft, err := local.GetDraft(r.Context(), id)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	if draft.Revision != confirmedRevision {
		respondJSON(w, http.StatusConflict, map[string]any{"error": "stale confirmation: draft changed since confirm"})
		return
	}
	name, description := id, ""
	if meta, err := local.GetMeta(r.Context(), id); err == nil {
		if strings.TrimSpace(meta.Name) != "" {
			name = meta.Name
		}
		description = meta.Description
	}
	req := controlsync.WorkflowPublishRequest{
		WorkflowID:  id,
		Name:        name,
		Description: description,
		RootID:      draft.Graph.RootID,
		Graph:       draft.Graph,
		Parameters:  draft.Parameters,
		RequestID:   id + ":" + draft.Revision,
	}
	v, err := h.AppContext.WorkflowRelay.Publish(r.Context(), req)
	if err != nil {
		respondError(w, http.StatusBadGateway, err)
		return
	}
	if mirror := h.mirrorWorkflowStore(); mirror != nil {
		_ = mirror.ApplyVersionForSync(v)
	}
	// 发布后强制刷新目录：其它节点可能也发布了版本，镜像该跟上。
	_ = h.refreshWorkerWorkflowCatalog(r.Context(), true)
	respondJSON(w, http.StatusOK, map[string]any{"version": v})
}
