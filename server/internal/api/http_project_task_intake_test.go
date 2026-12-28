package api

import (
	"context"
	"encoding/json"
	"fmt"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/kanban"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProjectDefaultCompatibilityWithoutWorkspace(t *testing.T) {
	f := newGovernanceFixture(t)
	for _, body := range []string{
		fmt.Sprintf(`{"root_id":%q,"name":"example","input":"work"}`, f.root.ID),
		fmt.Sprintf(`{"root_id":%q,"name":"example","input":"work","project_default":true}`, f.root.ID),
	} {
		w := httptest.NewRecorder()
		f.handler.handleKanbanTaskCreate(w, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}

func TestDeferredExplicitSelectionChecksProjectWorkspace(t *testing.T) {
	f := newGovernanceFixture(t)
	calls := 0
	f.handler.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(context.Context, string) (ProjectWorkspace, error) { calls++; return ProjectWorkspace{}, nil }}
	start := false
	for _, in := range []kanban.CreateTaskInput{
		{RootID: f.root.ID, Input: "work", StartImmediately: &start, Agent: "codex"},
		{RootID: f.root.ID, Input: "work", StartImmediately: &start, Model: "model"},
		{RootID: f.root.ID, Input: "work", StartImmediately: &start, WorkflowChoice: kanban.CommentWorkflowChoiceDisabled},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
		if f.handler.createBoundWorkspaceTask(w, r, in, false) {
			t.Fatal("explicit selection entered project path")
		}
	}
	if calls != 3 {
		t.Fatalf("workspace calls=%d", calls)
	}
}

func TestProjectCreateSpecifiedWorkflowPinsVersionAtRealHTTPEntry(t *testing.T) {
	f := newGovernanceFixture(t)
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "n", Name: "n", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "do work"}}}}
	if _, err := f.svc.Workflows.CreateDraft(context.Background(), "chosen", "", "tester", graph); err != nil {
		t.Fatal(err)
	}
	ref := projectref.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "fixture-instance", ProjectID: "fixture-project", Revision: 1}
	main, err := f.svc.EnsureProjectContext(context.Background(), kanban.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	f.handler.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{Enabled: true, Ready: false, RootID: f.root.ID, Main: main}, nil
	}}
	body := fmt.Sprintf(`{"root_id":%q,"name":"selected","input":"  original  ","start_immediately":false,"workflow_choice":"specified","workflow_version_id":"chosen:draft-r1"}`, f.root.ID)
	w := httptest.NewRecorder()
	f.handler.handleKanbanTaskCreate(w, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var result struct {
		kanban.TaskDetail
		Pending bool `json:"project_handoff_pending"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Pending || result.Task.ID == "" || result.Task.RunflowID != "" {
		t.Fatalf("result=%+v", result)
	}
	binding, found, err := f.svc.ProjectContextForTask(context.Background(), f.root.ID, result.Task.ID)
	if err != nil || !found || binding.Ref != main.Ref {
		t.Fatalf("binding=%+v found=%v err=%v", binding, found, err)
	}

	var creation struct {
		Input   string `json:"input"`
		Project bool   `json:"project_intake"`
		Intent  struct {
			Choice   string                  `json:"workflow_choice"`
			Version  string                  `json:"workflow_version_id"`
			Snapshot *kanban.WorkflowVersion `json:"workflow_snapshot"`
			Agent    string                  `json:"agent"`
		} `json:"dispatch_intent"`
	}
	for _, event := range result.Events {
		if event.Type == "task_created" {
			if err := json.Unmarshal([]byte(event.Payload), &creation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !creation.Project || creation.Input != "  original  " || creation.Intent.Choice != kanban.CommentWorkflowChoiceSpecified || creation.Intent.Version != "chosen:draft-r1" || creation.Intent.Snapshot == nil || creation.Intent.Agent != "" {
		t.Fatalf("creation=%+v", creation)
	}
}
