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

// workflowAvailableEntry pairs a listed meta with the store that listed it
// (provenance: local, mirror, or control cache). Latest refs are not resolved
// per entry; see latestWorkflowRef.
type workflowAvailableEntry struct {
	meta  *kanban.WorkflowMeta
	store *kanban.WorkflowStore
}

func (h *HTTPHandler) handleWorkflowsAvailable(w http.ResponseWriter, r *http.Request) {
	var (
		s          *kanban.WorkflowStore
		draftStore *kanban.WorkflowStore
		entries    []workflowAvailableEntry
	)
	if h.isWorkerNode() {
		// local drafts + mirror + control cache; same id local wins.
		// 先尽力刷新目录；主控不可达时继续服务本地数据。
		_ = h.refreshWorkerWorkflowCatalog(r.Context(), false)
		s = h.controlWorkflowStore()
		draftStore = h.localWorkflowStore()
		entries = h.workerAvailableEntries(r.Context())
	} else {
		var ok bool
		s, ok = h.workflowStore(w)
		if !ok {
			return
		}
		draftStore = s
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
		item.LatestRef, item.LatestRefKind = h.latestWorkflowRef(r.Context(), draftStore, wf.ID)
		if rec != nil && rec.WorkflowID == wf.ID {
			item.Recommended = true
			item.MatchScore = rec.MatchScore
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"workflows": items})
}

// latestWorkflowRef picks the reference a new task should execute, matching
// what resolveWorkflowVersion does with a bare workflow id: the numerically
// greatest published version across every published store (control and mirror;
// a worker's local draft never shadows a published version), and only when no
// published version exists anywhere does it fall back to the role's draft store
// (worker: local drafts; controller: control store). A resolution failure
// degrades to an empty ref so the catalog still renders; it never hides a meta.
func (h *HTTPHandler) latestWorkflowRef(ctx context.Context, draftStore *kanban.WorkflowStore, workflowID string) (ref, kind string) {
	bestSeq := 0
	for _, store := range h.workflowPublishedStores() {
		if store == nil {
			continue
		}
		versions, err := store.ListVersions(ctx)
		if err != nil {
			continue
		}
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
	}
	if ref != "" {
		return ref, "published"
	}
	if draftStore == nil {
		return "", ""
	}
	draft, err := draftStore.GetDraft(ctx, workflowID)
	if err != nil {
		return "", ""
	}
	return workflowID + ":draft-" + draft.Revision, "draft"
}
