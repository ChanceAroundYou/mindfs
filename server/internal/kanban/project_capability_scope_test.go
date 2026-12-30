package kanban

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestProjectCapabilitiesVisibleUnboundTask(t *testing.T) {
	for _, withTarget := range []bool{false, true} {
		t.Run(map[bool]string{false: "no_target", true: "other_target"}[withTarget], func(t *testing.T) {
			var f *lcDialogActionFixture
			f = newLCDialogActionFixture(t, "cap_scope", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				tools := map[string]RouterToolSpec{}
				for _, tool := range req.Tools {
					tools[tool.Name] = tool
				}
				raw, err := tools["router_capabilities"].Handler(ctx, []byte(`{"task":"#295"}`))
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					TaskID    string              `json:"task_id"`
					Available bool                `json:"available_for_task"`
					Tools     []projectCapability `json:"tools"`
					Targets   []struct {
						TaskID string `json:"task_id"`
					} `json:"targets"`
				}
				if err := json.Unmarshal([]byte(raw), &result); err != nil {
					t.Fatal(err)
				}
				if result.TaskID != f.tasks["task-b"] || result.Available || len(result.Targets) != 0 {
					t.Fatalf("wrong target: %s", raw)
				}
				rows := map[string]projectCapability{}
				for _, row := range result.Tools {
					rows[row.Name] = row
				}
				for _, name := range []string{projectActionToolName, "project_manage", "project_disposition", "project_record_acceptance", "project_request_repair", "project_control_node", "project_review", "project_schedule_check", "project_control_run", "project_complete_task", "project_archive_task", "router_read_node_session"} {
					if row := rows[name]; row.Available || row.Reason != "not_bound_this_turn" {
						t.Fatalf("%s: %+v", name, row)
					}
				}
				if !rows["project_tasks"].Available {
					t.Fatalf("project_tasks unavailable: %s", raw)
				}
				if _, err := tools["router_capabilities"].Handler(ctx, []byte(`{"task":"foreign-card"}`)); err == nil {
					t.Fatal("foreign task accepted")
				}
				if tool := tools[projectActionToolName]; tool.Handler != nil {
					if _, err := lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, f.tasks["task-b"], "test")); err == nil {
						t.Fatal("unbound write accepted")
					}
				}
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
			})
			ctx := context.Background()
			if _, err := f.store.db.ExecContext(ctx, `UPDATE tasks SET task_number=295 WHERE id=?`, f.tasks["task-b"]); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.CreateTask(ctx, Task{ID: "foreign-card", RootID: "other", Status: StatusPending}, TaskEvent{ID: "foreign-event", TaskID: "foreign-card", Type: "created", CreatedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			root, err := f.svc.Roots.GetRoot(f.rootID)
			if err != nil {
				t.Fatal(err)
			}
			f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "operator", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
			f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
				panic("unexpected intake")
			}
			user := func() string { return "operator" }
			f.svc.SetApprovalCreator(NewPendingAskApprovalLifecycle(f.svc, user))
			f.svc.SetApprovalUserProvider(user)
			if withTarget {
				f.switchTaskToProject(t, "task-a")
				if _, err := f.svc.ProjectPilotRegister(ctx, f.rootID, f.tasks["task-a"], 2, user(), time.Hour); err != nil {
					t.Fatal(err)
				}
			}
			f.serveProjectDialog(t, f.postMessage(t, "scope", "scope"))
		})
	}
}
