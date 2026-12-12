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
// per entry; see latestWorkflowRefs.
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
	// Index the runnable reference once per request: each store is read once,
	// not once per catalog item.
	latestRefs := h.latestWorkflowRefs(r.Context())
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
		if ref, ok := latestRefs[wf.ID]; ok {
			item.LatestRef, item.LatestRefKind = ref.ref, ref.kind
		}
		if rec != nil && rec.WorkflowID == wf.ID {
			item.Recommended = true
			item.MatchScore = rec.MatchScore
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"workflows": items})
}

// workflowLatestRef is the runnable reference advertised for one workflow id.
type workflowLatestRef struct {
	ref  string
	kind string
}

// latestWorkflowRefs indexes the reference a new task should execute for every
// workflow id in the catalog, matching what resolveWorkflowVersion does with a
// bare workflow id. Published versions win: the numerically greatest ":vN"
// across every published store (control and mirror; a worker's local draft never
// shadows a published version). Only ids without a published version fall back
// to the first draft store holding them (local -> control -> mirror, the
// resolver's order). One store read per source per request, not per item. A
// store read failure degrades that source (no published data, or drafts skipped)
// so the catalog still renders; it never hides a meta.
func (h *HTTPHandler) latestWorkflowRefs(ctx context.Context) map[string]workflowLatestRef {
	out := make(map[string]workflowLatestRef)
	bestSeq := make(map[string]int)
	for _, store := range h.workflowPublishedStores() {
		if store == nil {
			continue
		}
		versions, err := store.ListVersions(ctx)
		if err != nil {
			continue
		}
		for _, v := range versions {
			// "Latest" is the numerically greatest sequence: v10 is newer than v9
			// even though "v10" sorts before "v9" lexically.
			seq, err := kanban.WorkflowVersionSeq(v.WorkflowID, v.Version)
			if err != nil || seq <= bestSeq[v.WorkflowID] {
				continue
			}
			bestSeq[v.WorkflowID] = seq
			out[v.WorkflowID] = workflowLatestRef{ref: v.Version, kind: "published"}
		}
	}
	for _, store := range h.workflowDraftResolverStores() {
		drafts, err := store.ListDrafts(ctx)
		if err != nil {
			continue
		}
		for _, draft := range drafts {
			if _, ok := out[draft.WorkflowID]; ok {
				continue
			}
			out[draft.WorkflowID] = workflowLatestRef{ref: draft.WorkflowID + ":draft-" + draft.Revision, kind: "draft"}
		}
	}
	return out
}

// workflowDraftResolverStores is the draft read order used by the catalog,
// mirroring ActivityService.draftReadStores: local data plane (workers) first,
// then the control store (controller/edge authoring), then the pulled mirror.
// Nil and duplicate stores are skipped.
func (h *HTTPHandler) workflowDraftResolverStores() []*kanban.WorkflowStore {
	out := make([]*kanban.WorkflowStore, 0, 3)
	seen := make(map[*kanban.WorkflowStore]bool, 3)
	for _, store := range []*kanban.WorkflowStore{h.localWorkflowStore(), h.controlWorkflowStore(), h.mirrorWorkflowStore()} {
		if store == nil || seen[store] {
			continue
		}
		seen[store] = true
		out = append(out, store)
	}
	return out
}
