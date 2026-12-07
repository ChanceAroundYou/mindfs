package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

func tombstoneRemoteCatalog(id string) kanban.WorkflowRemoteCatalog {
	return kanban.WorkflowRemoteCatalog{
		Deleted: []kanban.WorkflowTombstone{{ID: id, LatestVersion: id + ":v1"}},
	}
}

// 主控删除 → worker 拉取 → 列表不再出现、版本详情 404。
func TestWorkerPullAppliesTombstones(t *testing.T) {
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	src := &fakeRemoteCatalog{catalog: remoteWorkflowCatalog()}
	svc.WorkflowRemote = kanban.NewWorkflowRemotePuller(src, svc.MirrorWorkflows, nil, time.Minute)

	rec := doReq(t, h, http.MethodGet, "/api/workflows/available", "")
	if rec.Code != http.StatusOK || !containsWorkflowID(rec.Body.String(), "wf-pulled") {
		t.Fatalf("seed available status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 主控删除该工作流；下一次拉取目录只带墓碑。
	src.catalog = tombstoneRemoteCatalog("wf-pulled")
	if err := svc.WorkflowRemote.EnsureCatalog(context.Background(), true); err != nil {
		t.Fatalf("force pull: %v", err)
	}

	rec = doReq(t, h, http.MethodGet, "/api/workflows/available", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("available status=%d body=%s", rec.Code, rec.Body.String())
	}
	if containsWorkflowID(rec.Body.String(), "wf-pulled") {
		t.Fatalf("available still lists tombstoned workflow: %s", rec.Body.String())
	}

	rec = doReq(t, h, http.MethodGet, "/api/workflows/published", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("published status=%d body=%s", rec.Code, rec.Body.String())
	}
	var published struct {
		Items []struct {
			Version string `json:"version"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &published); err != nil {
		t.Fatalf("decode published: %v", err)
	}
	for _, item := range published.Items {
		if item.Version == "wf-pulled:v1" {
			t.Fatalf("published still lists tombstoned version: %s", rec.Body.String())
		}
	}

	rec = doReq(t, h, http.MethodGet, "/api/workflows/versions/wf-pulled:v1", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("version detail status=%d, want 404 body=%s", rec.Code, rec.Body.String())
	}
}
