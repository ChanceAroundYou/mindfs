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

type fakeRemoteCatalog struct {
	catalog kanban.WorkflowRemoteCatalog
	err     error
	calls   int
}

func (f *fakeRemoteCatalog) PullWorkflowCatalog(ctx context.Context) (kanban.WorkflowRemoteCatalog, error) {
	f.calls++
	if f.err != nil {
		return kanban.WorkflowRemoteCatalog{}, f.err
	}
	return f.catalog, nil
}

func remoteWorkflowCatalog() kanban.WorkflowRemoteCatalog {
	return kanban.WorkflowRemoteCatalog{
		Metas: []kanban.WorkflowMeta{{
			ID:                "wf-pulled",
			Name:              "拉取流程",
			AutoSelectEnabled: true,
		}},
		Versions: []kanban.WorkflowVersion{{
			Version:    "wf-pulled:v1",
			WorkflowID: "wf-pulled",
			Revision:   "r1",
			Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{
				ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"},
			}}},
			Author: "node:wsl-1",
		}},
	}
}

func TestWorkerAvailableAndPublishedRefreshFromRemote(t *testing.T) {
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	src := &fakeRemoteCatalog{catalog: remoteWorkflowCatalog()}
	svc.WorkflowRemote = kanban.NewWorkflowRemotePuller(src, svc.MirrorWorkflows, nil, time.Minute)

	rec := doReq(t, h, http.MethodGet, "/api/workflows/available", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("available status=%d body=%s", rec.Code, rec.Body.String())
	}
	var available struct {
		Workflows []struct {
			ID string `json:"id"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &available); err != nil {
		t.Fatalf("decode available: %v", err)
	}
	found := false
	for _, wf := range available.Workflows {
		if wf.ID == "wf-pulled" {
			found = true
		}
	}
	if !found {
		t.Fatalf("available missing pulled workflow: %s", rec.Body.String())
	}
	if src.calls != 1 {
		t.Fatalf("remote calls after available = %d, want 1", src.calls)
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
	if len(published.Items) != 1 || published.Items[0].Version != "wf-pulled:v1" {
		t.Fatalf("published = %s, want wf-pulled:v1", rec.Body.String())
	}
	if src.calls != 1 {
		t.Fatalf("remote calls within TTL = %d, want 1", src.calls)
	}

	rec = doReq(t, h, http.MethodGet, "/api/workflows/versions/wf-pulled:v1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("version detail status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkerVersionDetailPullsOnMiss(t *testing.T) {
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	src := &fakeRemoteCatalog{catalog: remoteWorkflowCatalog()}
	svc.WorkflowRemote = kanban.NewWorkflowRemotePuller(src, svc.MirrorWorkflows, nil, time.Minute)

	rec := doReq(t, h, http.MethodGet, "/api/workflows/versions/wf-pulled:v1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("version detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	if src.calls != 1 {
		t.Fatalf("remote calls = %d, want 1", src.calls)
	}
}

func TestWorkerAvailableServesLocalWhenRemoteDown(t *testing.T) {
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	seedWorkflowDraft(t, svc.LocalWorkflows, "local-only")
	src := &fakeRemoteCatalog{err: context.DeadlineExceeded}
	svc.WorkflowRemote = kanban.NewWorkflowRemotePuller(src, svc.MirrorWorkflows, nil, time.Minute)

	rec := doReq(t, h, http.MethodGet, "/api/workflows/available", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("available status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !containsWorkflowID(rec.Body.String(), "local-only") {
		t.Fatalf("available lost local data when remote is down: %s", rec.Body.String())
	}
}

func containsWorkflowID(body, id string) bool {
	var payload struct {
		Workflows []struct {
			ID string `json:"id"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return false
	}
	for _, wf := range payload.Workflows {
		if wf.ID == id {
			return true
		}
	}
	return false
}
