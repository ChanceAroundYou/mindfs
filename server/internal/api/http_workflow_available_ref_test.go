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
// execute, resolved from the store that supplied the meta.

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

func seedAvailableGraphDraft(t *testing.T, store *kanban.WorkflowStore, id string) kanban.WorkflowDraft {
	t.Helper()
	var graph kanban.WorkflowDefinition
	if err := json.Unmarshal([]byte(wfGraphJSON), &graph); err != nil {
		t.Fatalf("decode wfGraphJSON: %v", err)
	}
	draft, err := store.CreateDraft(context.Background(), id, "", "tester", graph)
	if err != nil {
		t.Fatalf("CreateDraft(%s): %v", id, err)
	}
	return draft
}

func TestWorkflowsAvailableReturnsLatestRunnableReference(t *testing.T) {
	t.Run("controller prefers numerically latest published over draft", func(t *testing.T) {
		h, svc, _ := workflowsHandler(t)
		draft := seedAvailableGraphDraft(t, svc.Workflows, "workflow-published")
		// Lexical comparison would pick v9 ("v9" > "v10"); the newest published
		// version is the numerically greatest sequence.
		for _, version := range []string{"workflow-published:v2", "workflow-published:v9", "workflow-published:v10"} {
			if err := svc.Workflows.ApplyVersionForSync(kanban.WorkflowVersion{
				Version:     version,
				WorkflowID:  "workflow-published",
				Revision:    draft.Revision,
				Graph:       draft.Graph,
				PublishedBy: "tester",
			}); err != nil {
				t.Fatalf("ApplyVersionForSync(%s): %v", version, err)
			}
		}
		seedAvailableGraphDraft(t, svc.Workflows, "workflow-draft-only")

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["workflow-published"]; got.LatestRef != "workflow-published:v10" || got.LatestRefKind != "published" {
			t.Fatalf("published item = %+v, want latest_ref=workflow-published:v10 kind=published", got)
		}
		if got := items["workflow-draft-only"]; got.LatestRef != "workflow-draft-only:draft-r1" || got.LatestRefKind != "draft" {
			t.Fatalf("draft-only item = %+v, want latest_ref=workflow-draft-only:draft-r1 kind=draft", got)
		}
	})

	t.Run("worker resolves the ref from the store that supplied the meta", func(t *testing.T) {
		h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
		seedWorkflowDraft(t, svc.LocalWorkflows, "worker-draft-only")
		local := seedAvailableGraphDraft(t, svc.LocalWorkflows, "worker-published")
		for _, version := range []string{"worker-published:v2", "worker-published:v10"} {
			if err := svc.LocalWorkflows.ApplyVersionForSync(kanban.WorkflowVersion{
				Version:     version,
				WorkflowID:  "worker-published",
				Revision:    local.Revision,
				Graph:       local.Graph,
				PublishedBy: "tester",
			}); err != nil {
				t.Fatalf("ApplyVersionForSync(%s): %v", version, err)
			}
		}
		// The control store has no version for either id: the ref must come from
		// the local store, which is where the metas came from.
		if versions, err := svc.Workflows.ListVersions(context.Background()); err != nil || len(versions) != 0 {
			t.Fatalf("control store versions = %d err=%v, want empty", len(versions), err)
		}

		items := decodeAvailableRefs(t, doReq(t, h, http.MethodGet, "/api/workflows/available", ""))
		if got := items["worker-draft-only"]; got.LatestRef != "worker-draft-only:draft-r1" || got.LatestRefKind != "draft" {
			t.Fatalf("worker draft item = %+v, want latest_ref=worker-draft-only:draft-r1 kind=draft", got)
		}
		if got := items["worker-published"]; got.LatestRef != "worker-published:v10" || got.LatestRefKind != "published" {
			t.Fatalf("worker published item = %+v, want latest_ref=worker-published:v10 kind=published", got)
		}
	})
}
