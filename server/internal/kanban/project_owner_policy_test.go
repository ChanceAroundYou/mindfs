package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestProjectOwnerPolicyStartsOriginalRun(t *testing.T) {
	var fx *lcDialogActionFixture
	var reply lcActionToolReply
	fx = newLCDialogActionFixture(t, "owner_policy", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		reply, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "local status"))
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, err
	})
	state := fx.switchTaskToProject(t, "task-a")
	user := func() string { return "operator-dialog-pilot" }
	fx.svc.SetApprovalUserProvider(user)
	fx.svc.SetApprovalCreator(NewPendingAskApprovalLifecycle(fx.svc, user))
	if _, err := fx.svc.BindProjectTask(context.Background(), fx.rootID, fx.tasks["task-a"], state.Generation, user()); err != nil {
		t.Fatal(err)
	}
	msg := fx.postMessage(t, "owner", "start")
	fx.serveProjectDialog(t, msg)
	if !reply.Started || reply.RunID == "" {
		t.Fatalf("expected actual start, got %+v", reply)
	}
	a := mustResumeAsk(t, fx, msg.ID)
	if a.Status != PendingAskStatusExecuted || a.DecidedBy != PendingAskActorController {
		t.Fatalf("decision %v/%v", a.Status, a.DecidedBy)
	}
}

func TestOwnerPolicyDoesNotConvertLegacyApprovals(t *testing.T) {
	if routineProjectAction(ProjectActionIntent{Scope: projectActionScopeStartWorkflow, PilotExpiresNS: 1}, projectActionSnapshot{}) {
		t.Fatal("timed permission upgraded")
	}
	if routineProjectGraph(WorkflowDefinition{Nodes: []WorkflowNode{{Kind: "unknown"}}}) {
		t.Fatal("unknown worker type")
	}
	for _, kind := range []string{"record_acceptance", "request_repair", "complete_task", "archive_task", "schedule_check", "review", "control_node", "publish", "delete", "change_permissions"} {
		raw, _ := json.Marshal(projectCloseoutProposal{Kind: kind, Args: projectCloseoutArgs{TaskID: "t"}})
		want := kind != "publish" && kind != "delete" && kind != "change_permissions"
		if routineProjectAction(ProjectActionIntent{Scope: kind, TaskID: "t", PilotExpiresNS: -5}, projectActionSnapshot{Payload: string(raw)}) != want {
			t.Errorf("policy mismatch for %s", kind)
		}
	}
}

func TestProjectOwnerPolicyCloseoutLifecycle(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	if err := f.svc.SetProjectDialogActionPilot(nil); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, f.tasks["task-a"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.BindProjectTask(ctx, f.rootID, f.tasks["task-a"], state.Generation, f.svc.ApprovalUser()); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		kind   string
		fields map[string]any
	}{
		{"record_acceptance", lcEvidence("result.txt")},
		{"complete_task", map[string]any{"summary": "verified result"}},
		{"archive_task", nil},
	} {
		t.Run(step.kind, func(t *testing.T) {
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				args := map[string]any{"task_id": f.tasks["task-a"], "run_id": "run-closeout", "action_seq": 0}
				for k, v := range step.fields {
					args[k] = v
				}
				raw, _ := json.Marshal(args)
				for _, tool := range req.Tools {
					if tool.Name == "project_"+step.kind {
						reply, err := tool.Handler(ctx, raw)
						if err != nil {
							return err
						}
						var got ProjectActionSubmitResult
						if err := json.Unmarshal([]byte(reply), &got); err != nil {
							return err
						}
						if !got.Processed || got.State != ProjectActionSubmitProcessed || got.RunID != "run-closeout" {
							t.Errorf("%s result: %s", step.kind, reply)
						}
						if step.kind != "archive_task" {
							replay, err := tool.Handler(ctx, raw)
							if err != nil {
								t.Errorf("replay %s: %v", step.kind, err)
								return nil
							}
							var again ProjectActionSubmitResult
							if err := json.Unmarshal([]byte(replay), &again); err != nil {
								return err
							}
							if !again.Processed || again.ActionID != got.ActionID || again.RunID != got.RunID {
								t.Errorf("replay: %s", replay)
							}
						}
						return nil
					}
				}
				t.Errorf("missing %s", step.kind)
				return nil
			}
			f.seq++
			f.postAndServe(t, fmt.Sprintf("owner-closeout-%d", f.seq), "处理当前工作")
		})
	}
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	if err != nil || task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Fatalf("task=%+v err=%v", task, err)
	}
}

func TestProjectActionGrantCurrent(t *testing.T) {
	for _, tc := range []struct {
		rev  int64
		want bool
	}{
		{0, false}, {-1, true}, {time.Now().Add(-time.Minute).UnixNano(), false}, {time.Now().Add(time.Minute).UnixNano(), true},
	} {
		if got := projectActionGrantCurrent(tc.rev); got != tc.want {
			t.Errorf("revision %d: got %v", tc.rev, got)
		}
	}
}

type legacyOwnerSource struct{ allowed bool }

func (s *legacyOwnerSource) ResolveProjectDialogReadGrant(context.Context, ProjectDialogReadGrantRequest) (*ProjectDialogReadGrant, error) {
	return nil, nil
}
func (s *legacyOwnerSource) ProjectOwnerAccess(context.Context, ProjectContext, string) bool {
	return s.allowed
}

func TestProjectOwnerLegacyRevisionPreservesOldApprovals(t *testing.T) {
	ctx := context.Background()
	svc := &Service{}
	svc.SetApprovalUserProvider(func() string { return "owner" })
	source := &legacyOwnerSource{allowed: true}
	svc.SetProjectDialogReadGrantSource(source)
	main := ProjectContext{}
	expiry := time.Now().Add(-time.Minute)
	pilot := &ProjectDialogActionPilot{ActorID: "owner", ExpiresAt: expiry}
	old := pilot.revision()
	derived := svc.projectOwnerRevision(ctx, main, pilot)
	if derived != -old || !svc.projectIntentRevisionMatches(ctx, main, pilot, derived) {
		t.Fatal("owner identity was not derived")
	}
	if svc.projectIntentRevisionMatches(ctx, main, pilot, old) {
		t.Fatal("expired legacy approval revived")
	}
	source.allowed = false
	if svc.projectIntentRevisionMatches(ctx, main, pilot, derived) {
		t.Fatal("revoked owner accepted")
	}
	source.allowed = true
	pilot.ActorID = "other"
	if svc.projectIntentRevisionMatches(ctx, main, pilot, derived) {
		t.Fatal("other actor accepted")
	}
}

func TestProjectOwnerRejectsUndatedLegacyPilot(t *testing.T) {
	ctx := context.Background()
	svc := &Service{}
	svc.SetApprovalUserProvider(func() string { return "owner" })
	svc.SetProjectDialogReadGrantSource(&legacyOwnerSource{allowed: true})
	p := &ProjectDialogActionPilot{ActorID: "owner"}
	if p.revision() != 0 || svc.projectOwnerRevision(ctx, ProjectContext{}, p) != 0 {
		t.Fatal("undated legacy pilot acquired owner identity")
	}
	if svc.projectIntentRevisionMatches(ctx, ProjectContext{}, p, time.Time{}.UnixNano()) {
		t.Fatal("undated legacy pilot matched as owner")
	}
	if svc.projectIntentRevisionMatches(ctx, ProjectContext{}, p, 0) {
		t.Fatal("undated legacy pilot matched as valid")
	}
	p.ownerRevision = 5
	p.injected = true
	if svc.projectIntentRevisionMatches(ctx, ProjectContext{}, p, -5) {
		t.Fatal("injected owner identity accepted")
	}
}
