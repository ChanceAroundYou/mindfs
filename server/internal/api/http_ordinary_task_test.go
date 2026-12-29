package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

type ordinaryWorker chan kanban.WorkflowNodeExecution

func (ordinaryWorker) EnsureWorkflowNodeSession(context.Context, kanban.WorkflowNodeExecution) (string, error) {
	return "test-worker", nil
}
func (c ordinaryWorker) RunWorkflowNode(_ context.Context, e kanban.WorkflowNodeExecution) (kanban.WorkflowNodeResult, error) {
	c <- e
	return kanban.WorkflowNodeResult{Outcome: kanban.WorkflowNodeDone, SessionKey: "test-worker", Output: map[string]any{"summary": "done"}}, nil
}

// Exercise the same gateway that ICE uses, with no Project Router agent or
// adapter, and no workspace visits. A created task alone is not success.
func TestOrdinaryGatewayWithoutRouter(t *testing.T) {
	for _, choice := range []string{"", "disabled", "specified"} {
		t.Run("choice="+choice, func(t *testing.T) {
			f := newGovernanceFixture(t)
			ctx := t.Context()
			var err error
			runs := make(ordinaryWorker, 2)
			f.svc.SetWorkflowNodeRunner(runs)
			f.svc.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeOff})
			var main kanban.ProjectContext
			ref := controlsync.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "instance-1", ProjectID: "project-ice", Revision: 1}
			f.handler.AppContext.ProjectPilotControl = &PilotControl{
				Workspace: func(ctx context.Context, root string) (ProjectWorkspace, error) {
					v := ProjectWorkspace{RootID: root, Enabled: main.ProjectID != "", Main: main, Active: main.ProjectID != ""}
					v.Access.Initialize = func(ctx context.Context) error {
						var initErr error
						main, initErr = f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root, Ref: ref, ContextKey: kanban.ProjectMainContextKey})
						return initErr
					}
					return v, nil
				},
				Snapshot: func(context.Context, kanban.ProjectTaskRoute) (PilotSnapshot, error) {
					t.Fatal("ordinary dispatch unexpectedly entered project planning")
					return PilotSnapshot{}, nil
				},
			}
			selection := `,"agent":"codex","model":"gpt-6.1-terra","effort":"high"`
			if choice == "specified" {
				graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "research", Name: "research", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "research"}}}}
				if _, err = f.svc.Workflows.CreateDraft(ctx, "ice", "", "tester", graph); err != nil {
					t.Fatal(err)
				}
				selection = `,"workflow_version_id":"ice:draft-r1"`
			}
			body := fmt.Sprintf(`{"root_id":"root","input":"inspect {param.x} {previous_input} {task_number}","workflow_choice":%q%s}`, choice, selection)
			rec := f.do(t, http.MethodPost, "/local/api/agent/tasks?root=root", f.chatTok, body)
			var result kanban.TaskDetail
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Task.ID == "" || result.DispatchError != "" || result.ProjectHandoffPending || result.Task.RunflowID == "" {
				t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
			}
			bound, ok, err := f.svc.ProjectContextForTask(ctx, f.root.ID, result.Task.ID)
			if err != nil || !ok || bound.Ref != ref {
				t.Fatalf("binding: %+v %v", bound, err)
			}
			select {
			case execution := <-runs:
				run := execution.Run
				if execution.UserInput != "inspect {param.x} {previous_input} {task_number}" || choice != "specified" && !strings.Contains(execution.Prompt, execution.UserInput) {
					t.Fatalf("lost user input: %q", execution.UserInput)
				}
				if run.TaskID != result.Task.ID || run.ID != result.Task.RunflowID {
					t.Fatalf("unexpected dispatch: %+v", run)
				}
				if choice == "specified" {
					if run.Version != "ice:draft-r1" || run.Graph.Nodes[0].ID != "research" {
						t.Fatalf("wrong graph: %+v", run)
					}
				} else {
					profile := run.Graph.AgentProfileFor(run.Graph.Nodes[0])
					if profile.Agent != "codex" || profile.Model != "gpt-6.1-terra" || profile.Effort != "high" {
						t.Fatalf("selection lost: %+v", profile)
					}
				}
			case <-time.After(3 * time.Second):
				t.Fatal("run persisted but not submitted")
			}
		})
	}
}

func TestOrdinaryTaskRetainsLaunchFailure(t *testing.T) {
	f := newGovernanceFixture(t)
	rec := httptest.NewRecorder()
	f.handler.handleKanbanTaskCreate(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(`{"root_id":"root","input":"hello","create_worktree":true}`)))
	var got kanban.TaskDetail
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Task.ID == "" || got.DispatchError == "" || got.Task.RunflowID != "" {
		t.Fatalf("expected retained card and failure: %d %s", rec.Code, rec.Body.String())
	}
}
