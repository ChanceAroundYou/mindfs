package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectCapabilitiesMixedOwnerAndDelegation(t *testing.T) {
	var f *lcDialogActionFixture
	f = newLCDialogActionFixture(t, "mixed_policy", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		var capability RouterToolSpec
		for _, tool := range req.Tools {
			if tool.Name == "router_capabilities" {
				capability = tool
			}
		}
		if capability.Handler == nil {
			t.Fatal("missing capabilities")
		}
		for _, tool := range req.Tools {
			if tool.Name == "task_router_only" || tool.Name == "router_resume_node" {
				t.Fatalf("retired project runtime tool was bound: %s", tool.Name)
			}
		}
		list, err := capability.Handler(ctx, json.RawMessage(`{}`))
		if err != nil || strings.Contains(list, "task_router_only") || strings.Contains(list, "router_resume_node") {
			t.Fatalf("project capabilities advertised retired task tools: %v", err)
		}
		manage, err := capability.Handler(ctx, json.RawMessage(`{"name":"project_manage"}`))
		if err != nil || !strings.Contains(manage, "batch_write_per_item") || !strings.Contains(manage, "resource_decisions_by_owner") {
			t.Fatalf("management policies missing: %s (%v)", manage, err)
		}
		for _, tc := range []struct {
			task     string
			approval bool
			targets  int
		}{{f.tasks["task-a"], false, 1}, {f.tasks["task-b"], true, 1}, {"", true, 2}} {
			args, _ := json.Marshal(map[string]string{"name": "project_complete_task", "task": tc.task})
			raw, err := capability.Handler(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				TaskID           string              `json:"task_id"`
				Generation       int64               `json:"generation"`
				AvailableForTask bool                `json:"available_for_task"`
				Tools            []projectCapability `json:"tools"`
				Targets          []struct {
					TaskID string `json:"task_id"`
					Policy string `json:"approval_policy"`
				} `json:"targets"`
			}
			if err := json.Unmarshal([]byte(raw), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Tools) != 1 || result.Tools[0].Approval != tc.approval || !result.Tools[0].Available || !result.AvailableForTask || len(result.Targets) != tc.targets {
				t.Fatalf("task %s: %s", tc.task, raw)
			}
			policies := map[string]string{}
			for _, target := range result.Targets {
				policies[target.TaskID] = target.Policy
			}
			if tc.task == "" {
				if result.TaskID != "" || result.Generation != 0 {
					t.Fatalf("aggregate query returned a specific task: %s", raw)
				}
				if policies[f.tasks["task-a"]] != "owner_policy" || policies[f.tasks["task-b"]] != "requires_user_approval" {
					t.Fatalf("policies: %s", raw)
				}
			} else {
				if result.TaskID != tc.task {
					t.Fatalf("target query returned wrong task id: %s", raw)
				}
				if _, ok := policies[tc.task]; !ok {
					t.Fatalf("target query enumerated the wrong task: %s", raw)
				}
			}
		}
		for _, retired := range []string{"task_router_only", "router_resume_node", "not_registered_tool"} {
			args, _ := json.Marshal(map[string]string{"name": retired})
			raw, err := capability.Handler(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Tools []projectCapability `json:"tools"`
			}
			if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Tools) != 0 {
				t.Fatalf("retired or unknown tool %q leaked: %s (%v)", retired, raw, err)
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	})
	ctx := context.Background()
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
	for _, label := range []string{"task-a", "task-b"} {
		f.switchTaskToProject(t, label)
		if _, err := f.svc.ProjectPilotRegister(ctx, f.rootID, f.tasks[label], 2, user(), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE project_pilot_registration SET expires_ns=0, owner_revision=? WHERE task_id=?`, time.Now().UnixNano(), f.tasks["task-a"]); err != nil {
		t.Fatal(err)
	}
	f.serveProjectDialog(t, f.postMessage(t, "multi", "second"))
}
