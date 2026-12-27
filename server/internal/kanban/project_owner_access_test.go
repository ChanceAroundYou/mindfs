package kanban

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
				t.Error("stale peer write dispatched")
				return nil, nil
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
				pre := check("project_inspect", `{"view":"preflight","task":"`+task+`"}`, true)
				if !strings.Contains(raw, `"eligible":true`) || strings.Contains(raw, `"expires_at"`) == owner || strings.Contains(pre, `"pilot_expires_at"`) == owner {
					t.Errorf("wrong effective access: %s %s", raw, pre)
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
						if !strings.Contains(status, `"reason":"decision_version_changed"`) {
							t.Errorf("stale %s reported as writable: %s", name, status)
						}
					}
					check("project_create_task", `{"name":"must fail"}`, false)
					check("project_peer_create_task", `{"node":"other","root":"dest","task_seq":1,"name":"test"}`, false)
					check("project_peer_select", `{"node":"other","root":"dest","agent":"codex","model":"test"}`, false)
					if turn.ValidateToolCall(ctx, "project_complete_task") == nil {
						t.Error("external decision must invalidate writes")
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
