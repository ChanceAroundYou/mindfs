package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

// isWorkerNode reports whether this HTTP surface belongs to a data-plane worker.
// Only workers get the local workflow workspace; controller and edge keep the
// control-plane store (edge stays a mirror/proxy of it).
func (h *HTTPHandler) workflowStore(w http.ResponseWriter) (*kanban.WorkflowStore, bool) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("app context unavailable"))
		return nil, false
	}
	s := h.AppContext.Kanban.Workflows
	if s == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("workflow store unavailable"))
		return nil, false
	}
	return s, true
}

// workflowDraftListItem 是工作流管理列表的一行：草稿本身 + 可读元数据。
// 名称/描述住在 WorkflowMeta（与修订解耦），列表必须带上它们，否则界面只能
// 显示去掉 workflow- 前缀的内部 id。
type workflowDraftListItem struct {
	kanban.WorkflowDraft
	Name        string `json:"name"`
	Description string `json:"description"`
	// Source marks where a merged worker listing came from: local, mirror or
	// control. Empty on controller/edge (single-store response).
	Source string `json:"source,omitempty"`
}

func (h *HTTPHandler) handleWorkflowsList(w http.ResponseWriter, r *http.Request) {
	if h.isWorkerNode() {
		h.handleWorkerWorkflowsList(w, r)
		return
	}
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	drafts, err := s.ListDrafts(r.Context())
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	items := make([]workflowDraftListItem, 0, len(drafts))
	for _, draft := range drafts {
		item := workflowDraftListItem{WorkflowDraft: draft}
		if meta, metaErr := s.GetMeta(r.Context(), draft.WorkflowID); metaErr == nil && meta != nil {
			item.Name = meta.Name
			item.Description = meta.Description
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleWorkerWorkflowsList merges local drafts, the read-only mirror and the
// control-plane cache. Same id: local wins, then mirror, then control.
func (h *HTTPHandler) handleWorkerWorkflowsList(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("app context unavailable"))
		return
	}
	type source struct {
		name  string
		store *kanban.WorkflowStore
	}
	sources := []source{
		{"local", h.localWorkflowStore()},
		{"mirror", h.mirrorWorkflowStore()},
		{"control", h.AppContext.Kanban.Workflows},
	}
	items := make([]workflowDraftListItem, 0)
	seen := map[string]bool{}
	for _, src := range sources {
		if src.store == nil {
			continue
		}
		drafts, err := src.store.ListDrafts(r.Context())
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
		for _, draft := range drafts {
			if seen[draft.WorkflowID] {
				continue
			}
			seen[draft.WorkflowID] = true
			item := workflowDraftListItem{WorkflowDraft: draft, Source: src.name}
			if meta, metaErr := src.store.GetMeta(r.Context(), draft.WorkflowID); metaErr == nil && meta != nil {
				item.Name = meta.Name
				item.Description = meta.Description
			}
			items = append(items, item)
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleWorkflowMetaUpdate 重命名 / 改描述。只写 WorkflowMeta，不推进草稿修订，
// 因此不影响 CAS、发布版本与历史运行快照。
func (h *HTTPHandler) handleWorkflowMetaUpdate(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		Name              *string `json:"name"`
		Description       *string `json:"description"`
		AutoSelectEnabled *bool   `json:"auto_select_enabled"`
	}
	if err := decodeStrictJSON(r, &req, 1<<20); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body: "+err.Error()))
		return
	}
	meta, err := s.GetMeta(r.Context(), id)
	if err != nil {
		if errors.Is(err, kanban.ErrWorkflowMetaNotFound) {
			respondError(w, http.StatusNotFound, err)
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			respondError(w, http.StatusBadRequest, errInvalidRequest("name cannot be empty"))
			return
		}
		meta.Name = name
	}
	if req.Description != nil {
		meta.Description = strings.TrimSpace(*req.Description)
	}
	if req.AutoSelectEnabled != nil {
		meta.AutoSelectEnabled = *req.AutoSelectEnabled
	}
	if err := s.UpdateMeta(r.Context(), id, meta); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"meta": meta})
}

func (h *HTTPHandler) handleWorkflowVersionsList(w http.ResponseWriter, r *http.Request) {
	if h.isWorkerNode() {
		if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
			respondError(w, http.StatusServiceUnavailable, errInvalidRequest("app context unavailable"))
			return
		}
		// mirror ∪ control: the mirror is the pulled copy; the control file is
		// the pre-P3 worker cache. Union keeps manually copied libraries visible.
		// 先尽力刷新目录；主控不可达时继续服务本地数据。
		_ = h.refreshWorkerWorkflowCatalog(r.Context(), false)
		items := make([]kanban.WorkflowVersion, 0)
		seen := map[string]bool{}
		for _, store := range []*kanban.WorkflowStore{h.mirrorWorkflowStore(), h.AppContext.Kanban.Workflows} {
			if store == nil {
				continue
			}
			versions, err := store.ListVersions(r.Context())
			if err != nil {
				respondError(w, http.StatusBadRequest, err)
				return
			}
			for _, v := range versions {
				if seen[v.Version] {
					continue
				}
				seen[v.Version] = true
				items = append(items, v)
			}
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Version < items[j].Version })
		respondJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	items, err := s.ListVersions(r.Context())
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// workflowRecommender resolves the recommender for one request. A nil
// h.WorkflowLLM makes the recommender fall back to the first available
// workflow, which is today's production behavior.
func (h *HTTPHandler) workflowRecommender(s *kanban.WorkflowStore) *kanban.WorkflowRecommender {
	return kanban.NewWorkflowRecommender(s, h.WorkflowLLM)
}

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
}

func (h *HTTPHandler) handleWorkflowsAvailable(w http.ResponseWriter, r *http.Request) {
	var (
		s         *kanban.WorkflowStore
		workflows []*kanban.WorkflowMeta
		err       error
	)
	if h.isWorkerNode() {
		// local drafts + mirror + control cache; same id local wins.
		// 先尽力刷新目录；主控不可达时继续服务本地数据。
		_ = h.refreshWorkerWorkflowCatalog(r.Context(), false)
		s = h.controlWorkflowStore()
		workflows = h.workerAvailableMetas(r.Context())
	} else {
		var ok bool
		s, ok = h.workflowStore(w)
		if !ok {
			return
		}
		workflows, err = s.ListAvailable(r.Context())
		if err != nil {
			respondError(w, http.StatusBadRequest, err)
			return
		}
	}
	var rec *kanban.WorkflowRecommendation
	if userInput := strings.TrimSpace(r.URL.Query().Get("user_input")); userInput != "" && s != nil {
		// 推荐失败不阻断列表：端点仍返回可用 workflow，只是没有标记。
		rec, _ = h.workflowRecommender(s).RecommendWorkflow(r.Context(), userInput)
	}
	items := make([]workflowAvailableItem, 0, len(workflows))
	for _, wf := range workflows {
		item := workflowAvailableItem{
			ID:                wf.ID,
			Name:              wf.Name,
			Description:       wf.Description,
			UseCases:          wf.UseCases,
			Tags:              wf.Tags,
			AutoSelectEnabled: wf.AutoSelectEnabled,
		}
		if rec != nil && rec.WorkflowID == wf.ID {
			item.Recommended = true
			item.MatchScore = rec.MatchScore
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"workflows": items})
}

func (h *HTTPHandler) handleWorkflowRecommend(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	var req struct {
		UserInput   string `json:"user_input"`
		TaskContext *struct {
			TaskID string `json:"task_id"`
		} `json:"task_context"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	if strings.TrimSpace(req.UserInput) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("user_input required"))
		return
	}
	rec, err := h.workflowRecommender(s).RecommendWorkflow(r.Context(), req.UserInput)
	if err != nil {
		if errors.Is(err, kanban.ErrNoAvailableWorkflows) {
			respondError(w, http.StatusNotFound, err)
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"recommended": rec})
}

// decodeStrictJSON rejects unknown fields at every nesting level. Draft graphs
// are authored by agents, and a silently dropped field (for example an agent
// node's top-level "input") produces a graph that validates but fails at run
// time. Failing the request is cheaper than debugging the run.
func decodeStrictJSON(r *http.Request, dst any, limit int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func (h *HTTPHandler) handleWorkflowDraftCreate(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	var req struct {
		WorkflowID  string                    `json:"workflow_id"`
		RootID      string                    `json:"root_id"`
		Author      string                    `json:"author"`
		Graph       kanban.WorkflowDefinition `json:"graph"`
		FromVersion string                    `json:"from_version"`
	}
	if err := decodeStrictJSON(r, &req, 2<<20); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body: "+err.Error()))
		return
	}
	graph := req.Graph
	// from_version forks a new draft from an existing immutable version. It is
	// a worker affordance; controller keeps the old create-only semantics.
	if h.isWorkerNode() && strings.TrimSpace(req.FromVersion) != "" {
		version, found := h.lookupWorkflowVersion(r.Context(), strings.TrimSpace(req.FromVersion))
		if !found {
			respondError(w, http.StatusNotFound, kanban.ErrVersionNotFound)
			return
		}
		graph = version.Graph
	}
	d, err := s.CreateDraft(r.Context(), req.WorkflowID, req.RootID, req.Author, graph)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"draft": d})
}

// lookupWorkflowVersion resolves an immutable version from the control plane,
// then the mirror, then the local draft store (draft refs included).
func (h *HTTPHandler) lookupWorkflowVersion(ctx context.Context, version string) (kanban.WorkflowVersion, bool) {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return kanban.WorkflowVersion{}, false
	}
	local := h.localWorkflowStore()
	if v, ok, err := kanban.DraftWorkflowVersion(ctx, local, version); ok {
		if err != nil {
			return kanban.WorkflowVersion{}, false
		}
		return v, true
	}
	for _, store := range []*kanban.WorkflowStore{h.AppContext.Kanban.Workflows, h.mirrorWorkflowStore()} {
		if store == nil {
			continue
		}
		if v, err := store.GetVersion(ctx, version); err == nil {
			return v, true
		}
	}
	return kanban.WorkflowVersion{}, false
}

func (h *HTTPHandler) handleWorkflowDraftUpdate(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		BaseRevision string                    `json:"base_revision"`
		Author       string                    `json:"author"`
		Graph        kanban.WorkflowDefinition `json:"graph"`
	}
	if err := decodeStrictJSON(r, &req, 2<<20); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body: "+err.Error()))
		return
	}
	d, err := s.UpdateDraft(r.Context(), id, req.BaseRevision, req.Author, req.Graph)
	if err != nil {
		if errors.Is(err, kanban.ErrDraftConflict) {
			respondJSON(w, http.StatusConflict, map[string]any{"error": "draft conflict: base_revision stale", "current": d})
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"draft": d})
}

func (h *HTTPHandler) handleWorkflowDraftDelete(w http.ResponseWriter, r *http.Request) {
	s, ok := h.workflowWriteStore(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.DeleteWorkflow(r.Context(), id); err != nil {
		if errors.Is(err, kanban.ErrDraftNotFound) {
			respondError(w, http.StatusNotFound, err)
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *HTTPHandler) handleWorkflowDraftPublish(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req struct {
		ConfirmedRevision string `json:"confirmed_revision"`
		PublishedBy       string `json:"published_by"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	if strings.TrimSpace(req.ConfirmedRevision) == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("confirmed_revision required"))
		return
	}
	if h.isWorkerNode() {
		h.publishWorkerDraftViaRelay(w, r, id, req.ConfirmedRevision)
		return
	}
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	v, err := s.PublishDraft(r.Context(), id, req.ConfirmedRevision, req.PublishedBy)
	if err != nil {
		if errors.Is(err, kanban.ErrPublishStale) {
			respondJSON(w, http.StatusConflict, map[string]any{"error": "stale confirmation: draft changed since confirm"})
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"version": v})
}

func (h *HTTPHandler) handleWorkflowVersionGet(w http.ResponseWriter, r *http.Request) {
	version := chi.URLParam(r, "version")
	if h.isWorkerNode() {
		// control → mirror → local draft ("<id>:draft-rN").
		v, found := h.lookupWorkflowVersion(r.Context(), version)
		if !found && h.refreshWorkerWorkflowCatalog(r.Context(), false) == nil {
			v, found = h.lookupWorkflowVersion(r.Context(), version)
		}
		if !found {
			respondError(w, http.StatusNotFound, kanban.ErrVersionNotFound)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"version": v})
		return
	}
	s, ok := h.workflowStore(w)
	if !ok {
		return
	}
	v, err := s.GetVersion(r.Context(), version)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"version": v})
}
