package api

import (
	"context"
	"fmt"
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

func TestDeferredExplicitSelectionUsesLegacyPath(t *testing.T) {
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
	if calls != 0 {
		t.Fatalf("workspace calls=%d", calls)
	}
}
