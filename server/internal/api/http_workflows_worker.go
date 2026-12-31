package api

import (
	"context"
	"net/http"
	"sort"

	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodeinfo"
)

func (h *HTTPHandler) isWorkerNode() bool {
	return h != nil && nodeinfo.Normalize(string(h.NodeRole)).IsWorker()
}

// workflowAuthoringStore is where draft authoring reads and writes land: the
// worker-local store on workers, the control-plane store everywhere else.
func (h *HTTPHandler) workflowAuthoringStore() *mindfs.WorkflowStore {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	if h.isWorkerNode() && h.AppContext.Kanban.LocalWorkflows != nil {
		return h.AppContext.Kanban.LocalWorkflows
	}
	return h.AppContext.Kanban.Workflows
}

// workflowWriteStore picks the store CRUD handlers write to. Workers write only
// workflows.local.json; controller/edge keep the control-plane store.
func (h *HTTPHandler) workflowWriteStore(w http.ResponseWriter) (*mindfs.WorkflowStore, bool) {
	if s := h.workflowAuthoringStore(); s != nil {
		return s, true
	}
	return h.workflowStore(w)
}

// workflowDraftReadStores is the draft read order. Workers must see their own
// drafts first (snapshot/patch authoring), then the controller cache and the
// pulled mirror.
func (h *HTTPHandler) workflowDraftReadStores() []*mindfs.WorkflowStore {
	if h.isWorkerNode() {
		return []*mindfs.WorkflowStore{h.localWorkflowStore(), h.controlWorkflowStore(), h.mirrorWorkflowStore()}
	}
	return []*mindfs.WorkflowStore{h.controlWorkflowStore()}
}

// workflowPublishedStores is where a published version can be found. On workers
// a relay-published draft lands in the mirror (and may also be cached in the
// control file).
func (h *HTTPHandler) workflowPublishedStores() []*mindfs.WorkflowStore {
	if h.isWorkerNode() {
		return []*mindfs.WorkflowStore{h.mirrorWorkflowStore(), h.controlWorkflowStore()}
	}
	return []*mindfs.WorkflowStore{h.controlWorkflowStore()}
}

func (h *HTTPHandler) localWorkflowStore() *mindfs.WorkflowStore {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	return h.AppContext.Kanban.LocalWorkflows
}

func (h *HTTPHandler) mirrorWorkflowStore() *mindfs.WorkflowStore {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	return h.AppContext.Kanban.MirrorWorkflows
}

func (h *HTTPHandler) controlWorkflowStore() *mindfs.WorkflowStore {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil
	}
	return h.AppContext.Kanban.Workflows
}

// refreshWorkerWorkflowCatalog 在请求路径上触发一次主控目录拉取（TTL 内命中
// 缓存）。失败只返回错误；调用方继续服务本地镜像/缓存，不回 5xx。
func (h *HTTPHandler) refreshWorkerWorkflowCatalog(ctx context.Context, force bool) error {
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil {
		return mindfs.ErrWorkflowRemoteUnavailable
	}
	return h.AppContext.Kanban.EnsureWorkflowCatalog(ctx, force)
}

// workerAvailableEntries merges auto-select metas from local drafts, the mirror
// and the control cache, keeping the source store with each meta. Same id:
// local wins, then mirror, then control.
func (h *HTTPHandler) workerAvailableEntries(ctx context.Context) []workflowAvailableEntry {
	out := make([]workflowAvailableEntry, 0)
	seen := map[string]bool{}
	for _, store := range []*mindfs.WorkflowStore{h.localWorkflowStore(), h.mirrorWorkflowStore(), h.controlWorkflowStore()} {
		if store == nil {
			continue
		}
		metas, err := store.ListAvailable(ctx)
		if err != nil {
			continue
		}
		for _, meta := range metas {
			if meta == nil || seen[meta.ID] {
				continue
			}
			seen[meta.ID] = true
			out = append(out, workflowAvailableEntry{meta: meta, store: store})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].meta.ID < out[j].meta.ID })
	return out
}

// workerAvailableMetas is the G-WJ fork anchor: the catalog list without the
// per-entry store provenance. Keep this shape; the upstream customization
// registry resolves against it.
func (h *HTTPHandler) workerAvailableMetas(ctx context.Context) []*mindfs.WorkflowMeta {
	entries := h.workerAvailableEntries(ctx)
	out := make([]*mindfs.WorkflowMeta, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.meta)
	}
	return out
}
