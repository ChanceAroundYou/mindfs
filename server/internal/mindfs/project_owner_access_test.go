package mindfs

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Changes to project plans do not change the authenticated owner. An actual
// replacement or revocation must invalidate even a previously bound tool.
type ownerTurnSource struct {
	legacyOwnerSource
	grant ProjectDialogReadGrant
}

func (s *ownerTurnSource) ResolveProjectDialogReadGrant(context.Context, ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error) {
	if !s.allowed {
		return nil, ErrRouterReadUnauthorized
	}
	g := s.grant
	return &g, nil
}

func (s *ownerTurnSource) ProjectOwnerAccess(context.Context, ProjectContext, string) bool {
	return s.allowed && s.grant.ExpiresAt.IsZero()
}

func TestProjectOwnerEffectiveAccess(t *testing.T) {
	for _, owner := range []bool{true, false} {
		name := "delegated"
		if owner {
			name = "owner"
		}
		t.Run(name, func(t *testing.T) {
			f := newLCDialogActionFixture(t, "authority", nil)
			ctx := t.Context()
			f.svc.SetApprovalUserProvider(func() string { return "owner" })
			state := f.switchTaskToProject(t, "task-a")
			task := f.tasks["task-a"]
			if _, err := f.svc.ProjectPilotRegister(ctx, f.rootID, task, state.Generation, "owner", time.Hour); err != nil {
				t.Fatal(err)
			}
			if owner {
				if _, err := f.store.db.ExecContext(ctx, "UPDATE project_pilot_registration SET expires_ns=? WHERE task_id=?", time.Now().Add(-time.Hour).UnixNano(), task); err != nil {
					t.Fatal(err)
				}
			}
			source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: owner, ActorID: "owner", RootPath: f.store.root.RootPath, RootInstance: f.ref.RootInstance, ProjectID: f.ref.ProjectID, Capability: lcVerifiedReadCap(), DecisionVersion: 1, MandateGeneration: 5}}
			if !owner {
				source.grant.ExpiresAt = time.Now().Add(time.Hour)
			}
			f.svc.SetProjectDialogReadGrantSource(source)
			f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
				return "created", nil
			}
			f.svc.SetProjectPeerStatusReader(func(context.Context, *ProjectContextTurn, string, string, func(context.Context) error) ([]byte, error) {
				return []byte(`{}`), nil
			})
			f.svc.SetProjectPeerWriter(func(context.Context, *ProjectContextTurn, string, string, ProjectPeerWrite, func(context.Context) error) ([]byte, error) {
				return []byte(`{"ok":true}`), nil
			})
			called := false
			f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				called = true
				tools := map[string]RouterToolSpec{}
				for _, tool := range req.Tools {
					tools[tool.Name] = tool
				}
				check := func(tool, input string, want bool) string {
					t.Helper()
					if tools[tool].Handler == nil {
						t.Fatalf("missing %s", tool)
					}
					got, e := tools[tool].Handler(ctx, []byte(input))
					if (e == nil) != want {
						t.Errorf("%s success=%t want=%t err=%v", tool, e == nil, want, e)
					}
					return got
				}
				raw := check("project_tasks", `{"task":"`+task+`"}`, true)
				if !strings.Contains(raw, `"eligible":true`) || strings.Contains(raw, `"expires_at"`) || strings.Contains(raw, `"pilot_task"`) {
					t.Errorf("wrong effective access: %s", raw)
				}
				if (tools["project_create_task"].Handler != nil) != owner {
					t.Errorf("unexpected owner intake availability")
				}
				if owner {
					cap := check("router_capabilities", `{"name":"project_complete_task"}`, true)
					if strings.Contains(cap, `"approval_required":true`) || !strings.Contains(cap, `"available":true`) {
						t.Errorf("wrong policy: %s", cap)
					}
				}
				source.grant.DecisionVersion++
				check("project_tasks", "{}", owner)
				turn, ok := ProjectContextTurnFromContext(ctx)
				if !ok {
					t.Fatal("missing turn")
				}
				own := NewProjectOwnership(f.store, f.ref.NodeID, nil)
				_, err := own.WriteProjectDecision(ctx, f.ref, ProjectDecisionWrite{ExpectedVersion: turn.AuthorizationVersion(), RequestID: "external", DecisionID: "external", Kind: "plan", PayloadJSON: "{}"})
				if err != nil {
					return RouterAgentResult{}, err
				}
				check("project_tasks", "{}", owner)
				if owner {
					for _, name := range []string{"project_create_task", "project_complete_task", "project_peer_create_task", "project_peer_select"} {
						status := check("router_capabilities", `{"name":"`+name+`"}`, true)
						if !strings.Contains(status, `"available":true`) {
							t.Errorf("current owner lost %s after unrelated decision: %s", name, status)
						}
					}
					check("project_create_task", `{"name":"new task"}`, true)
					check("project_peer_create_task", `{"node":"other","root":"dest","task_seq":1,"name":"test"}`, true)
					check("project_peer_select", `{"node":"other","root":"dest","agent":"codex","model":"test"}`, true)
					if turn.ValidateToolCall(ctx, "project_complete_task") != nil {
						t.Error("external decision blocked owner action")
					}
				}
				source.grant.MandateGeneration++
				check("project_tasks", "{}", false)
				source.grant.MandateGeneration--
				source.allowed = false
				check("project_tasks", "{}", false)
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
			}
			msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", Body: "check", ClientMessageID: name})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 10*time.Second); err != nil || !called {
				t.Fatalf("called=%v err=%v", called, err)
			}
		})
	}
}

func TestProjectOwnerBackgroundToolsWithoutIntake(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "independent_tools", nil)
	main := f.binds["main"]
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	f.svc.SetProjectDialogReadGrantSource(eventOwnerSource{&ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: "owner", ProjectID: main.ProjectID, RootPath: f.store.root.RootPath, RootInstance: main.RootInstance, Capability: lcVerifiedReadCap()}})
	create := func(name string) string {
		task, err := f.svc.CreateBoundProjectTask(ctx, CreateTaskInput{RootID: f.rootID, Name: name, Input: name}, main)
		if err != nil {
			t.Fatal(err)
		}
		return task.Task.ID
	}
	first, second := create("original"), create("independent")
	msg, _, err := f.svc.PostProjectTaskEvent(ctx, main, lcTaskEventBatch(f.rootID, "independent-event", TaskWakeEvent{TaskID: first, Reason: "progress", Summary: "untrusted worker text"}))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.svc.SetProjectPeerWriter(func(ctx context.Context, turn *ProjectContextTurn, node, root string, w ProjectPeerWrite, check func(context.Context) error) ([]byte, error) {
		if err := check(ctx); err != nil {
			return nil, err
		}
		if node != "worker" || root != "destination" || w.Action() == "" || !turn.background {
			t.Fatalf("invalid peer request: %+v", w)
		}
		if w.Name != "" && (w.Input != "verify results" || w.RequestID != msg.ID || w.Sequence != 3) {
			t.Fatalf("bad peer input: %+v", w)
		}
		calls++
		return []byte(`{"ok":true}`), nil
	})
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		if tools["project_create_task"].Handler != nil {
			t.Fatal("missing intake exposed")
		}
		for _, name := range []string{"project_tasks", "project_inspect", "project_find_files", "router_capabilities", "router_start_runflow", "project_peer_create_task", "project_peer_select"} {
			if tools[name].Handler == nil {
				t.Fatalf("missing %s", name)
			}
		}
		caps, err := tools["router_capabilities"].Handler(ctx, []byte(`{"task":"`+second+`","name":"router_start_runflow"}`))
		if err != nil || !strings.Contains(caps, `"available_for_task":true`) {
			t.Fatalf("independent task: %s %v", caps, err)
		}
		turn, _ := ProjectContextTurnFromContext(ctx)
		own := NewProjectOwnership(f.store, f.ref.NodeID, nil)
		_, err = own.WriteProjectDecision(ctx, f.ref, ProjectDecisionWrite{ExpectedVersion: turn.AuthorizationVersion(), RequestID: "new-foreground-decision", DecisionID: "new-foreground-decision", Kind: "plan", PayloadJSON: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		result, err := lcInvokeActionTool(ctx, tools["router_start_runflow"], lcNotifyActionArgs(0, second, "independent"))
		if err != nil || !result.Started || result.TaskID != second || result.RunID == "" {
			t.Fatalf("could not start unrelated task after foreground decision: %+v %v", result, err)
		}
		_, err = tools["project_peer_create_task"].Handler(ctx, []byte(`{"node":"worker","root":"destination","task_seq":3,"name":"verify","goal":"verify results"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = tools["project_peer_select"].Handler(ctx, []byte(`{"node":"worker","root":"destination","agent":"codex","model":"test"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "stop", Body: "停止"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tools["project_peer_select"].Handler(ctx, []byte(`{"node":"worker","root":"destination","agent":"codex","model":"test"}`)); err == nil {
			t.Fatal("ignored user intervention")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 10*time.Second); err != nil || calls != 2 {
		t.Fatalf("peer writes %d, %v", calls, err)
	}
}
