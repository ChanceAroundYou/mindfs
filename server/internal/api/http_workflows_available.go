package api

import (
	"context"
	"net/http"
	"strings"

	"mindfs/server/internal/kanban"
)

// workflowAvailableItem is the response shape for /api/workflows/available. The
// recommendation hints are transient response fields; they never reach the
// persisted WorkflowMeta.
type workflowAvailableItem struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	UseCases          []string `json:"use_cases"`
	Tags              []string `json:"tags"`
	AutoSelectEnabled bool     `json:"auto_select_enabled"`
	Recommended       bool     `json:"recommended,omitempty"`
	MatchScore        float64  `json:"match_score,omitempty"`
	// LatestRef is the reference a new task should execute for this workflow:
	// "<id>:vN" for the latest published version, "<id>:draft-rN" for a draft.
	// Empty when the source store could not resolve one; the meta still lists.
	LatestRef     string `json:"latest_ref,omitempty"`
	LatestRefKind string `json:"latest_ref_kind,omitempty"`
}

// workflowAvailableEntry pairs a listed meta with the store that supplied it.
// The runnable reference must be resolved from that same store: on a worker a
// local draft may have no matching version in the control cache.
type workflowAvailableEntry struct {
	meta  *kanban.WorkflowMeta
	store *kanban.WorkflowStore
}

func (h *HTTPHandler) handleWorkflowsAvailable(w http.ResponseWriter, r *http.Request) {
	var (
		s       *kanban.WorkflowStore
		entries []workflowAvailableEntry
	)
	if h.isWorkerNode() {
		// local drafts + mirror + control cache; same id local wins.
		// 先尽力刷新目录；主控不可达时继续服务本地数据。
		_ = h.refreshWorkerWorkflowCatalog(r.Context(), false)
		s = h.controlWorkflowStore()
		entries = h.workerAvailableEntries(r.Context())
	} else {
		var ok bool
		s, ok = h.workflowStore(w)
		if !ok {
			return
		}
		workflows, err := s.ListAvailable(r.Context())
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		entries = make([]workflowAvailableEntry, 0, len(workflows))
		for _, wf := range workflows {
			entries = append(entries, workflowAvailableEntry{meta: wf, store: s})
		}
	}
	var rec *kanban.WorkflowRecommendation
	if userInput := strings.TrimSpace(r.URL.Query().Get("user_input")); userInput != "" && s != nil {
		// 推荐失败不阻断列表：端点仍返回可用 workflow，只是没有标记。
		rec, _ = h.workflowRecommender(s).RecommendWorkflow(r.Context(), userInput)
	}
	items := make([]workflowAvailableItem, 0, len(entries))
	for _, entry := range entries {
		wf := entry.meta
		if wf == nil {
			continue
		}
		item := workflowAvailableItem{
			ID:                wf.ID,
			Name:              wf.Name,
			Description:       wf.Description,
			UseCases:          wf.UseCases,
			Tags:              wf.Tags,
			AutoSelectEnabled: wf.AutoSelectEnabled,
		}
		item.LatestRef, item.LatestRefKind = latestWorkflowRef(r.Context(), entry.store, wf.ID)
		if rec != nil && rec.WorkflowID == wf.ID {
			item.Recommended = true
			item.MatchScore = rec.MatchScore
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"workflows": items})
}

// latestWorkflowRef picks the reference a new task should execute: the latest
// published version of the workflow in the store that supplied the meta, or
// that store's draft when it has no published version. A resolution failure
// degrades to an empty ref so the catalog still renders; it never hides a meta.
func latestWorkflowRef(ctx context.Context, store *kanban.WorkflowStore, workflowID string) (ref, kind string) {
	if store == nil {
		return "", ""
	}
	versions, err := store.ListVersions(ctx)
	if err != nil {
		return "", ""
	}
	bestSeq := 0
	for _, v := range versions {
		if v.WorkflowID != workflowID {
			continue
		}
		// "Latest" is the numerically greatest sequence: v10 is newer than v9
		// even though "v10" sorts before "v9" lexically.
		seq, err := kanban.WorkflowVersionSeq(workflowID, v.Version)
		if err != nil || seq <= bestSeq {
			continue
		}
		bestSeq = seq
		ref = v.Version
	}
	if ref != "" {
		return ref, "published"
	}
	draft, err := store.GetDraft(ctx, workflowID)
	if err != nil {
		return "", ""
	}
	return workflowID + ":draft-" + draft.Revision, "draft"
}
