package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

func TestProjectOwnerPolicyStartsOriginalRun(t *testing.T) {
	for _, channel := range []bool{true, false} {
		t.Run(fmt.Sprintf("approval_channel_%t", channel), func(t *testing.T) {
			testOwnerDirectStart(t, channel)
		})
	}
}

func testOwnerDirectStart(t *testing.T, channel bool) {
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
	if channel {
		fx.svc.SetApprovalCreator(NewPendingAskApprovalLifecycle(fx.svc, user))
	}
	// No observer or crash may see a routine operation as an open user request.
	if _, err := fx.store.db.ExecContext(t.Context(), `CREATE TRIGGER check_owner_insert BEFORE INSERT ON pending_asks
	WHEN NEW.action_kind='project.start_workflow' AND (NEW.status<>'executing' OR NEW.execution_claim_token='' OR NEW.expires_at<>'')
	BEGIN SELECT RAISE(ABORT,'routine action entered approval queue'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.BindProjectTask(context.Background(), fx.rootID, fx.tasks["task-a"], state.Generation, user()); err != nil {
		t.Fatal(err)
	}
	msg := fx.postMessage(t, "owner", "start")
	fx.serveProjectDialog(t, msg)
	if !reply.Started || reply.RunID == "" {
		t.Fatalf("expected actual start, got %+v", reply)
	}
	a := mustResumeAsk(t, fx, msg.ID)
	if a.Status != PendingAskStatusExecuted || a.DecidedBy != PendingAskActorController || a.ExecutionClaimedBy != projectOwnerDecision || a.ExpiresAt != nil {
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
	f.svc.SetApprovalCreator(nil)
	steps := []struct {
		kind   string
		fields map[string]any
	}{
		{"record_acceptance", lcEvidence("result.txt")},
		{"complete_task", map[string]any{"summary": "verified result"}},
		{"archive_task", nil},
	}
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := make(map[string]RouterToolSpec)
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		for seq, step := range steps {
			tool := tools["project_"+step.kind]
			if tool.Handler == nil {
				return fmt.Errorf("missing tool %s", step.kind)
			}
			args := map[string]any{"task_id": f.tasks["task-a"], "run_id": "run-closeout", "action_seq": seq}
			for k, v := range step.fields {
				args[k] = v
			}
			got, err := lcInvokeActionTool(ctx, tool, args)
			if err != nil || !got.Processed || got.State != string(ProjectActionSubmitProcessed) || got.RunID != "run-closeout" || got.ActionID == "" {
				return fmt.Errorf("%s: %+v err=%v", step.kind, got, err)
			}
			if step.kind != "archive_task" {
				again, err := lcInvokeActionTool(ctx, tool, args)
				if err != nil || !again.Processed || again.ActionID != got.ActionID || again.RunID != got.RunID {
					return fmt.Errorf("replay %s: %+v err=%v", step.kind, again, err)
				}
			}
		}
		return nil
	}
	f.postAndServe(t, "owner-closeout", "处理当前工作")
	task, err := f.store.GetTask(ctx, f.tasks["task-a"])
	if err != nil || task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Fatalf("task=%+v err=%v", task, err)
	}
}

func TestProjectOwnerReissuesUnknownReviewWithoutApproval(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	dir, id := f.store.root.RootPath, f.tasks["task-a"]
	for _, args := range [][]string{{"init"}, {"add", "result.txt"}, {"-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "review baseline"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	args := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &sel, DeliveryFiles: []string{"result.txt"}}
	_, _, stamp, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "review", args)
	must(t, err, "review snapshot")
	var snapshot projectReviewSnapshot
	must(t, json.Unmarshal([]byte(stamp), &snapshot), "decode review snapshot")
	selection, _ := json.Marshal(sel)
	baseline, _ := json.Marshal(snapshot.Baseline)
	must(t, projectReviewSchema(ctx, f.store), "review schema")
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at,error)
VALUES('review-original',?,?, 'unknown',?,?,?,?,?,?)`, id, f.runID, string(selection), string(baseline), snapshot.Revision, snapshot.Graph, "before-restart", "review outcome unknown after restart; inspect its session and request a new approved review")
	must(t, err, "old unknown receipt")

	if err := f.svc.SetProjectDialogActionPilot(nil); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
	must(t, err, "resolve owner binding")
	user := func() string { return "operator" }
	f.svc.SetApprovalUserProvider(user)
	f.svc.SetApprovalCreator(nil)
	if _, err := f.svc.BindProjectTask(ctx, f.rootID, id, state.Generation, user()); err != nil {
		t.Fatal(err)
	}
	var read atomic.Bool
	reviewer := &codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		for _, tool := range req.Tools {
			if tool.Name != "router_read_file" {
				continue
			}
			raw, _ := json.Marshal(map[string]any{"path": "result.txt"})
			if _, err := tool.Handler(ctx, raw); err != nil {
				t.Errorf("read delivery: %v", err)
			}
			read.Store(true)
		}
		return `{"verdict":"pass","findings":["result.txt verified"],"missing":[]}`
	}}

	var got lcActionToolReply
	var invoked bool
	f.next = func(call context.Context, req RouterAgentRequest) error {
		var tool RouterToolSpec
		for _, candidate := range req.Tools {
			if candidate.Name == "project_review" {
				tool = candidate
				break
			}
		}
		if tool.Handler == nil {
			return errors.New("project_review not offered")
		}
		invoked = true
		// Keep the dialog's original adapter for this call; the review job reads
		// the newly configured isolated reviewer after the action is submitted.
		f.svc.SetRouterAgent(reviewer)
		input := map[string]any{"task_id": id, "run_id": f.runID, "action_seq": 1, "reviewer": sel, "delivery_files": []string{"result.txt"}}
		var err error
		got, err = lcInvokeActionTool(call, tool, input)
		if err != nil {
			return err
		}
		replay, err := lcInvokeActionTool(call, tool, input)
		if err != nil || replay.ActionID != got.ActionID || replay.Processed != got.Processed {
			return fmt.Errorf("review replay changed: %+v %v", replay, err)
		}
		return nil
	}
	f.postAndServe(t, "owner-review-reissue", "重新核对当前交付")
	if !invoked || !got.Processed || got.Started || got.RunID != f.runID || got.ActionID == "" || got.ActionID == "review-original" {
		t.Fatalf("owner review was not directly processed: %+v", got)
	}
	var asks, old int
	must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM pending_asks WHERE action_kind='project.review' AND status='pending'").Scan(&asks), "pending approvals")
	must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM project_delivery_reviews WHERE action_id='review-original' AND status='unknown'").Scan(&old), "old review receipt")
	if asks != 0 || old != 1 {
		t.Fatalf("unexpected approval or changed prior receipt: pending=%d old=%d", asks, old)
	}
	deadline := time.Now().Add(10 * time.Second)
	var latest ProjectDeliveryReview
	for time.Now().Before(deadline) {
		latest, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
		must(t, err, "new review status")
		if latest.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !read.Load() || latest.ActionID != got.ActionID || latest.Status != "passed" || latest.Selection != sel || latest.Baseline != snapshot.Baseline {
		t.Fatalf("new review receipt: read=%t got=%+v latest=%+v", read.Load(), got, latest)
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

func TestProjectOwnerClaimPreservesUserCard(t *testing.T) {
	ctx := t.Context()
	store := newPendingAskTestStore(t)
	in := pendingApprovalDecisionInput()
	in.Source, in.ActionKind = PendingAskSourceActionGate, PendingAskActionProjectStartWorkflow
	original, err := store.CreatePendingAsk(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []PendingAskStatus{PendingAskStatusPending, PendingAskStatusRejected} {
		if status == PendingAskStatusRejected {
			if _, err = store.DecideApproval(ctx, original.ID, PendingAskDecisionInput{Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser, ActorUserID: in.UserID}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := store.createPendingAsk(ctx, in, true)
		if err != nil || got.ID != original.ID || got.Status != status || got.ExecutionClaimToken != "" || got.DecidedBy == PendingAskActorController {
			t.Fatalf("old card changed: %+v %v", got, err)
		}
	}
}

func TestProjectOwnerClaimConcurrentReplay(t *testing.T) {
	store := newPendingAskTestStore(t)
	store.db.SetMaxOpenConns(1)
	in := pendingApprovalDecisionInput()
	in.Source, in.ActionKind, in.ExpiresAt = PendingAskSourceActionGate, PendingAskActionProjectStartWorkflow, nil
	const n = 8
	results := make(chan PendingAsk, n)
	for k := range n {
		go func(input PendingAskCreate) {
			input.ID = fmt.Sprintf("claim-%d", k)
			got, err := NewPendingAskStore(store.db).createPendingAsk(t.Context(), input, true)
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			results <- got
		}(in)
	}
	var first PendingAsk
	for k := range n {
		got := <-results
		if k == 0 {
			first = got
		}
		if got.Status != PendingAskStatusExecuting || got.ID != first.ID || got.ExecutionClaimToken == "" || got.ExecutionClaimToken != first.ExecutionClaimToken || got.DecidedBy != PendingAskActorController {
			t.Errorf("inconsistent claim: %+v", got)
		}
	}
}

func TestProjectOwnerMultiStartSameTurn(t *testing.T) {
	f := newLCDialogActionFixture(t, "multi-start", nil)
	f.svc.SetApprovalUserProvider(func() string { return "operator" })
	for _, label := range []string{"task-a", "task-b"} {
		state := f.switchTaskToProject(t, label)
		if _, err := f.svc.BindProjectTask(t.Context(), f.rootID, f.tasks[label], state.Generation, "operator"); err != nil {
			t.Fatal(err)
		}
	}
	runs := map[string]string{}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tool, err := lcFindActionTool(req)
		if err != nil {
			return RouterAgentResult{}, err
		}
		for seq, label := range []string{"task-a", "task-b"} {
			id := f.tasks[label]
			args := lcNotifyActionArgs(seq, id, label)
			got, err := lcInvokeActionTool(ctx, tool, args)
			if err != nil || !got.Started || got.TaskID != id || got.RunID == "" {
				return RouterAgentResult{}, fmt.Errorf("start %s: %+v %v", id, got, err)
			}
			runs[label] = got.RunID
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
	msg := f.postMessage(t, "multi-start", "处理两个任务")
	if _, err := f.svc.RunProjectDialogTurn(t.Context(), msg, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs["task-a"] == runs["task-b"] {
		t.Fatalf("runs=%v", runs)
	}
}

func TestProjectOwnerNonroutineWithoutApprovalChannel(t *testing.T) {
	f := newLCDialogActionFixture(t, "no-channel", nil)
	f.svc.SetApprovalUserProvider(func() string { return "operator" })
	i := ProjectActionIntent{RequestID: "no-channel", Scope: projectActionScopeStartWorkflow, ActorID: "operator", TaskID: f.tasks["task-a"], PilotExpiresNS: -1}
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{Kind: NodeKindLoop, Params: map[string]any{"graph": WorkflowDefinition{Nodes: []WorkflowNode{{Kind: "unknown"}}}}}}}
	if routineProjectGraph(graph) {
		t.Fatal("nested unknown step classified as routine")
	}
	payload, _ := json.Marshal(projectActionDecisionPayload{Version: projectActionPayloadVersion, TaskID: i.TaskID, WorkflowVersion: WorkflowVersion{Graph: graph}})
	snap := projectActionSnapshot{"no-channel", 0, string(payload)}
	if err := f.svc.requestProjectActionApproval(t.Context(), f.store, i, snap); !errors.Is(err, ErrProjectActionNotAuthorized) {
		t.Fatalf("nonroutine requires approval: %v", err)
	}
	var count int
	if err := f.store.db.QueryRow("SELECT count(*) FROM pending_asks").Scan(&count); err != nil || count != 0 {
		t.Fatalf("claims=%d err=%v", count, err)
	}
}

func TestProjectOwnerReplyReviewNeedsUser(t *testing.T) {
	f := newLCDialogActionFixture(t, "reply-review", nil)
	user := func() string { return "operator" }
	f.svc.SetApprovalUserProvider(user)
	f.svc.SetApprovalCreator(NewPendingAskApprovalLifecycle(f.svc, user))
	i := ProjectActionIntent{RootID: f.rootID, NodeID: f.ref.NodeID, RequestID: "reply-review", ActionID: "review-message", Scope: "review", ActorID: user(), TaskID: f.tasks["task-a"], PilotExpiresNS: -5}
	payload, _ := json.Marshal(projectCloseoutProposal{Kind: i.Scope, Args: projectCloseoutArgs{TaskID: i.TaskID, DirectReply: true, Reviewer: &RouterSelection{Agent: "codex", Model: "test"}}})
	snap := projectActionSnapshot{"review-message", 0, string(payload)}
	var requested *projectApprovalRequested
	if err := f.svc.requestProjectActionApproval(t.Context(), f.store, i, snap); !errors.As(err, &requested) {
		t.Fatalf("expected original approval card: %v", err)
	}
	card, err := NewPendingAskStore(f.store.db).GetPendingAsk(t.Context(), requested.ApprovalID)
	if err != nil || card.Status != PendingAskStatusPending || card.DecidedBy != "" || card.ExecutionClaimToken != "" {
		t.Fatalf("card=%+v err=%v", card, err)
	}
}
