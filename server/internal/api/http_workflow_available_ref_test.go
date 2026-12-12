package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

// Task 2: /api/workflows/available must expose the one reference a new task can
// execute, resolved the same way a bare workflow id resolves in execution.

type availableRefItem struct {
	ID            string `json:"id"`
	LatestRef     string `json:"latest_ref"`
	LatestRefKind string `json:"latest_ref_kind"`
}

func decodeAvailableRefs(t *testing.T, rec *httptest.ResponseRecorder) map[string]availableRefItem {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Workflows []availableRefItem `json:"workflows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	out := make(map[string]availableRefItem, len(body.Workflows))
	for _, item := range body.Workflows {
		out[item.ID] = item
	}
	return out
}

func availableGraph(t *testing.T) kanban.WorkflowDefinition {
	t.Helper()
	var graph kanban.WorkflowDefinition
	if err := json.Unmarshal([]byte(wfGraphJSON), &graph); err != nil {
		t.Fatalf("decode wfGraphJSON: %v", err)
	}
	return graph
}

func seedAvailableGraphDraft(t *testing.T, store *kanban.WorkflowStore, id string) kanban.WorkflowDraft {
	t.Helper()
	draft, err := store.CreateDraft(context.Background(), id, "", "tester", availableGraph(t))
	if err != nil {
		t.Fatalf("CreateDraft(%s): %v", id, err)
	}
	return draft
}

func seedAvailableVersions(t *testing.T, store *kanban.WorkflowStore, workflowID, revision string, graph kanban.WorkflowDefinition, versions ...string) {
	t.Helper()
	for _, version := range versions {
		if err := store.ApplyVersionForSync(kanban.WorkflowVersion{
			Version:     version,
			WorkflowID:  workflowID,
			Revision:    revision,
			Graph:       graph,
			PublishedBy: "tester",
		}); err != nil {
			t.Fatalf("ApplyVersionForSync(%s): %v", version, err)
		}
	}
}

func TestWorkflowsAvailableReturnsLatestRunnableReference(t *testing.T) {
	t.Run("controller prefers numerically latest published over draft", func(t *testing.T) {
		h, svc, _ := workflowsHandler(t)
		draft := seedAvailableGraphDraft(t, svc.Workflows, "workflow-published")
		// Lexical comparison would pick v9 ("v9" > "v10"); the newest published
		// version is the numerically greatest sequence.
		seedAvailableVersions(t, svc.Workflows, "workflow-published", draft.Revision, draft.Graph,
			"workflow-published:v2", "workflow-published:v9", "workflow-published:v10")
		// Published-only: no draft at all, still gets the numeric max ref.
		seedAvailableVersions(t, svc.Workflows, "workflow-published-only", "r1", availableGraph(t),
			"workflow-published-only:v4", "workflow-published-only:v11")
		seedAvailableGraphDraft(t, svc.Workflows, "workflow-draft-only")

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["workflow-published"]; got.LatestRef != "workflow-published:v10" || got.LatestRefKind != "published" {
			t.Fatalf("published item = %+v, want latest_ref=workflow-published:v10 kind=published", got)
		}
		if got := items["workflow-published-only"]; got.LatestRef != "workflow-published-only:v11" || got.LatestRefKind != "published" {
			t.Fatalf("published-only item = %+v, want latest_ref=workflow-published-only:v11 kind=published", got)
		}
		if got := items["workflow-draft-only"]; got.LatestRef != "workflow-draft-only:draft-r1" || got.LatestRefKind != "draft" {
			t.Fatalf("draft-only item = %+v, want latest_ref=workflow-draft-only:draft-r1 kind=draft", got)
		}
	})

	t.Run("worker published ref wins over a local draft and comes from the published stores", func(t *testing.T) {
		h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
		// Local draft only: no published version anywhere, so the draft is runnable.
		seedWorkflowDraft(t, svc.LocalWorkflows, "worker-draft-only")
		// Production shape: the worker authored a local draft while the mirror
		// holds the published versions. A bare id resolves to the published one,
		// so the panel must advertise the same ref.
		local := seedAvailableGraphDraft(t, svc.LocalWorkflows, "worker-published")
		seedAvailableVersions(t, svc.MirrorWorkflows, "worker-published", local.Revision, local.Graph,
			"worker-published:v2", "worker-published:v10")
		if versions, err := svc.Workflows.ListVersions(context.Background()); err != nil || len(versions) != 0 {
			t.Fatalf("control store versions = %d err=%v, want empty", len(versions), err)
		}

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["worker-draft-only"]; got.LatestRef != "worker-draft-only:draft-r1" || got.LatestRefKind != "draft" {
			t.Fatalf("worker draft-only item = %+v, want latest_ref=worker-draft-only:draft-r1 kind=draft", got)
		}
		if got := items["worker-published"]; got.LatestRef != "worker-published:v10" || got.LatestRefKind != "published" {
			t.Fatalf("worker published item = %+v, want latest_ref=worker-published:v10 kind=published (local draft must not shadow)", got)
		}
	})

	t.Run("worker draft ref resolves through the control cache when local and mirror have none", func(t *testing.T) {
		h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
		// The control cache carries a workflow this worker never authored locally
		// and has no published version anywhere. Bare-id execution resolves the
		// draft from the control store, so the catalog must advertise that same
		// reference instead of falling back to a bare id.
		seedWorkflowDraft(t, svc.Workflows, "worker-control-draft")

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["worker-control-draft"]; got.LatestRef != "worker-control-draft:draft-r1" || got.LatestRefKind != "draft" {
			t.Fatalf("worker control-cache draft item = %+v, want latest_ref=worker-control-draft:draft-r1 kind=draft", got)
		}
	})

	t.Run("worker published ref wins over drafts in every store", func(t *testing.T) {
		h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
		// The same id has a draft in the local store, the control cache and the
		// mirror, plus a published version in the mirror. Published wins, and the
		// per-request index must keep the numerically greatest version.
		seedWorkflowDraft(t, svc.LocalWorkflows, "worker-mixed")
		seedWorkflowDraft(t, svc.Workflows, "worker-mixed")
		mirror := seedAvailableGraphDraft(t, svc.MirrorWorkflows, "worker-mixed")
		seedAvailableVersions(t, svc.MirrorWorkflows, "worker-mixed", mirror.Revision, mirror.Graph,
			"worker-mixed:v3", "worker-mixed:v11")

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["worker-mixed"]; got.LatestRef != "worker-mixed:v11" || got.LatestRefKind != "published" {
			t.Fatalf("worker mixed-store item = %+v, want latest_ref=worker-mixed:v11 kind=published", got)
		}
	})
}
