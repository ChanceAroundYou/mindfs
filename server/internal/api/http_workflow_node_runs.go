package api

import (
	"context"
	"net/http"
	"strings"

	"mindfs/server/internal/mindfs"

	"github.com/go-chi/chi/v5"
)

// runWithRunflowNodes 是运行视图里的一轮：Run 快照（含 graph/node_states）+ 这一轮
// 的节点执行行。任务每发一条留言就可能新建一条 Run，只回当前绑定 Run 会让运行
// 视图每轮把上一轮整块覆盖掉。
//
// WorkflowID/Name/Source 是给运行视图表头用的：Run 只存版本 id（"wf2:v1" 或
// "adhoc:..."），不带名字。缺省时留给前端回落到版本 id，因此这里不阻断请求。
type runWithRunflowNodes struct {
	Status string `json:"status"`
	*mindfs.Runflow
	RunflowNodes   []mindfs.RunflowNode        `json:"runflow_nodes"`
	Trajectory     *mindfs.RouterRunProjection `json:"trajectory,omitempty"`
	WorkflowID     string                      `json:"workflow_id,omitempty"`
	WorkflowName   string                      `json:"workflow_name,omitempty"`
	WorkflowSource string                      `json:"workflow_source,omitempty"`
}

// workflowDisplayMeta 把 Run 上的版本 id 解析成「工作流 id / 名字 / 来源」。
// 控制面 WorkflowStore 在 worker/edge 上是副本，可能还没有这条版本；解析失败
// 只退化到版本 id，不影响运行记录本身。
func workflowDisplayMeta(ctx context.Context, store *mindfs.WorkflowStore, run *mindfs.Runflow) (id, name, source string) {
	version := strings.TrimSpace(run.Version)
	if strings.HasPrefix(version, "adhoc:") {
		return mindfs.AdhocWorkflowID(), "", "adhoc"
	}
	if version == "" {
		return "", "", ""
	}
	if store != nil {
		if v, err := store.GetVersion(ctx, version); err == nil {
			id = strings.TrimSpace(v.WorkflowID)
		}
	}
	if id == "" {
		// 版本 id 约定是 "<workflow_id>:<revision>"；解析不到时退回这个约定。
		if idx := strings.LastIndex(version, ":"); idx > 0 {
			id = version[:idx]
		} else {
			id = version
		}
	}
	name = id
	if store != nil && id != "" {
		if meta, err := store.GetMeta(ctx, id); err == nil && strings.TrimSpace(meta.Name) != "" {
			name = strings.TrimSpace(meta.Name)
		}
	}
	return id, name, "published"
}

func (h *HTTPHandler) handleTaskRunflowNodesGet(w http.ResponseWriter, r *http.Request) {
	svc, store, rootID, ok := h.taskWorkflowStore(w, r)
	if !ok {
		return
	}
	// A detail-panel prefetch only needs the current run. Recheck the engine
	// after reading so a replaced run cannot be presented as current.
	if current := strings.TrimSpace(r.URL.Query().Get("current_run_id")); current != "" {
		taskID := chi.URLParam(r, "id")
		engine, err := store.TaskEngine(r.Context(), taskID)
		if err != nil || engine.Engine != mindfs.EngineWorkflow || engine.RunflowID != current {
			respondError(w, http.StatusConflict, mindfs.ErrRunflowNotFound)
			return
		}
		run, err := store.RunflowByID(r.Context(), current)
		if err != nil || run == nil || run.TaskID != taskID {
			respondError(w, http.StatusNotFound, mindfs.ErrRunflowNotFound)
			return
		}
		nodes, err := store.ListRunflowNodes(r.Context(), current)
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		engine, err = store.TaskEngine(r.Context(), taskID)
		if err != nil || engine.Engine != mindfs.EngineWorkflow || engine.RunflowID != current {
			respondError(w, http.StatusConflict, mindfs.ErrRunflowNotFound)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"current_only": true, "runflow_nodes": nodes,
			"runs": []runWithRunflowNodes{{Runflow: run, RunflowNodes: nodes}}})
		return
	}
	runs, err := store.ListRunflowsForTask(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	if len(runs) == 0 {
		respondError(w, http.StatusNotFound, mindfs.ErrRunflowNotFound)
		return
	}
	// ListRunflowsForTask 是新的在前；运行视图按对话顺序展示，翻成旧的在前，
	// 前端据此把「第 N 轮」标成 1..N。
	// Router events are the append-only source for diagnostic Run/Agent Turn
	// details. Keep the existing node-run response as the compatibility shape,
	// and attach a compact projection to each matching Run when available.
	trajectoryByRun := map[string]*mindfs.RouterRunProjection{}
	if events, eventErr := svc.ListRouterEventsForTask(r.Context(), rootID, chi.URLParam(r, "id")); eventErr == nil {
		eventsByRun := make(map[string][]mindfs.RouterEvent)
		for _, event := range events {
			if event.RunID != "" {
				eventsByRun[event.RunID] = append(eventsByRun[event.RunID], event)
			}
		}
		for runID, runEvents := range eventsByRun {
			projection, projectionErr := mindfs.ProjectRouterRun(runEvents)
			if projectionErr == nil {
				trajectoryByRun[runID] = &projection
			}
		}
	}
	groups := make([]runWithRunflowNodes, 0, len(runs))
	flat := make([]mindfs.RunflowNode, 0)
	var workflows *mindfs.WorkflowStore
	if svc != nil {
		workflows = svc.Workflows
	}
	for i := len(runs) - 1; i >= 0; i-- {
		nodes, err := store.WorkflowNodesWithHistory(r.Context(), runs[i].ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		workflowID, workflowName, workflowSource := workflowDisplayMeta(r.Context(), workflows, runs[i])
		stopped, err := store.RunflowHasEvent(r.Context(), runs[i].ID, mindfs.WorkflowEventRunCancelled)
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		groups = append(groups, runWithRunflowNodes{
			Status:         runs[i].RunflowStatus(nodes, stopped),
			Runflow:        runs[i],
			RunflowNodes:   nodes,
			Trajectory:     trajectoryByRun[runs[i].ID],
			WorkflowID:     workflowID,
			WorkflowName:   workflowName,
			WorkflowSource: workflowSource,
		})
		flat = append(flat, nodes...)
	}
	// runflow_nodes 是平铺的全部节点行；runs 是给历史运行视图用的分组。
	respondJSON(w, http.StatusOK, map[string]any{"runflow_nodes": flat, "runs": groups})
}
