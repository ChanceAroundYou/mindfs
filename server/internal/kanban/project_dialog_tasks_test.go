package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectIntakeBoundaries(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "proj_intake", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	grant := &ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()}
	f.svc.SetProjectDialogReadGrant(grant)
	f.svc.SetApprovalCreator(&recordingKanbanApprovalCreator{})
	f.svc.SetApprovalUserProvider(func() string { return "acct" })
	calls := 0
	f.svc.ProjectTaskIntake = func(ctx context.Context, main ProjectContext, name, body string, check func() error) (string, error) {
		calls++
		if calls == 2 {
			split, ok := ProjectTaskSplitFromContext(ctx)
			if name != "second" || body != "  original  " || !ok || split.Goal != "verify only" || split.Sequence != 1 || split.MessageID == "" {
				t.Fatalf("subtask lost original or split: %q %q %+v", name, body, split)
			}
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		return "task_saved", errors.New("interrupted")
	}
	var late RouterToolSpec
	for _, source := range []string{"pilot", "revoked", "pending"} {
		f.svc.SetProjectDialogReadGrant(grant)
		origin := "workspace"
		if source == "pilot" {
			origin = source
		}
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: origin, Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: source, Body: "  original  "})
		if err != nil {
			t.Fatal(err)
		}
		f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			var create RouterToolSpec
			for _, tool := range req.Tools {
				if tool.Name == "project_create_task" {
					create = tool
				}
			}
			if source == "pilot" {
				if create.Handler != nil {
					t.Fatal("proposal message could create another task")
				}
			} else {
				if create.Handler == nil {
					t.Fatal("missing intake")
				}
				if source == "revoked" {
					f.svc.SetProjectDialogReadGrant(nil)
				}
				out, err := create.Handler(ctx, []byte(`{"name":"target"}`))
				if source == "revoked" {
					if err == nil || calls != 0 {
						t.Fatal("revoked intake allowed")
					}
				} else if err != nil || !strings.Contains(out, "project_handoff_pending") || !strings.Contains(out, "task_saved") || !strings.Contains(out, "handoff is unconfirmed") || !strings.Contains(out, `"started":false`) {
					t.Fatalf("lost or misrepresented partial result: %s %v", out, err)
				}
				if source == "pending" {
					for _, raw := range []string{`{"name":"second","task_seq":1,"goal":"verify only"}`, `{"name":"second","goal":"verify only","task_seq":1}`} {
						if _, err := create.Handler(ctx, []byte(raw)); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := create.Handler(ctx, []byte(`{"name":"different","task_seq":1}`)); err == nil {
						t.Fatal("changed task reused original key")
					}
				}
				late = create
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
		}
		res, err := f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if late.Handler != nil {
			if _, err := late.Handler(WithProjectContextTurn(ctx, res.Turn), []byte(`{"name":"target"}`)); !errors.Is(err, ErrProjectContextTurnInactive) {
				t.Fatalf("late call: %v", err)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("calls: %d", calls)
	}
}

func TestProjectObservation(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_observe", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	ctx := t.Context()
	const id = "task_d83d19ce2859f201"
	for _, rid := range []string{f.rootID, "other"} {
		key := id
		if rid == "other" {
			key = "foreign-card"
		}
		if _, err := f.store.CreateTask(ctx, Task{ID: key, TaskNumber: 295, RootID: rid, Status: StatusSuccess, Name: "done"}, TaskEvent{ID: "event-" + key, TaskID: key, Type: "done", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.SetTaskArchived(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := projectReviewSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		cardID := fmt.Sprintf("task_batch_%02d", i)
		if _, err := f.store.CreateTask(ctx, Task{ID: cardID, TaskNumber: 300 + i, RootID: f.rootID, Status: StatusPending, Name: "batch"}, TaskEvent{ID: "event-" + cardID, TaskID: cardID, Type: "created", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if i < 4 {
			run := &Runflow{ID: fmt.Sprintf("run_batch_%02d", i), TaskID: cardID, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
			if err := f.store.CreateRunflowAndSetEngine(ctx, run); err != nil {
				t.Fatal(err)
			}
			statuses := []RunflowNode{{ID: fmt.Sprintf("node_batch_%02d", i), RunID: run.ID, NodeID: "build", Status: RunflowNodeRunning}}
			if i == 1 {
				statuses[0].Status, statuses[0].PendingReason = RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer
			}
			if i == 2 {
				statuses[0].Status = RunflowNodeSuccess
			}
			if i == 3 {
				statuses[0].Status = RunflowNodeFail
				statuses = append(statuses, RunflowNode{ID: "node_batch_03_pending", RunID: run.ID, NodeID: "next", Status: RunflowNodePending})
			}
			for _, node := range statuses {
				if err := f.store.UpsertRunflowNode(ctx, node); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if _, err := f.svc.PendingAskStoreForRoot(f.rootID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.svc.PostProjectTaskEvent(ctx, f.mainBinding(t), lcTaskEventBatch(f.rootID, "wake-295", TaskWakeEvent{TaskID: id, Reason: "success", Number: 295})); err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tools := map[string]RouterToolSpec{}
		for _, x := range req.Tools {
			tools[x.Name] = x
		}
		call := func(name, input string) string {
			t.Helper()
			if tools[name].Handler == nil {
				t.Fatalf("not bound: %s", name)
			}
			raw, err := tools[name].Handler(ctx, []byte(input))
			if err != nil || strings.Contains(raw, "foreign-card") {
				t.Fatalf("%s %s: %s, %v", name, input, raw, err)
			}
			return raw
		}
		for _, input := range []string{`{"task":"task_d83d19ce2859f201"}`, `{"task":"#295"}`, `{"task_id":"task_d83d19ce2859f201","task_number":0,"archived":false}`, `{"task_id":"","task_number":295}`} {
			if got := call("project_tasks", input); !strings.Contains(got, id) || !strings.Contains(got, "archived_at") {
				t.Fatalf("%s: %s", input, got)
			}
		}
		if _, err := tools["project_tasks"].Handler(ctx, []byte(`{"task_id":"task_d83d19ce2859f201","task_number":294}`)); err == nil {
			t.Fatal("conflicting filters accepted")
		}
		if got := call("project_tasks", `{"task":"foreign-card"}`); !strings.Contains(got, "not_found") {
			t.Fatal(got)
		}
		detail := call("project_tasks", `{"task":"#300"}`)
		for _, key := range []string{`"summary":`, `"current_run":`, `"run_id":"run_batch_00"`, `"next_action":"wait"`, `"execution":`} {
			if !strings.Contains(detail, key) {
				t.Fatalf("missing %s in %s", key, detail)
			}
		}
		batch := call("project_tasks", `{"progress":true}`)
		var page struct {
			Items []struct {
				ID       string `json:"task_id"`
				Progress struct {
					Run    string `json:"run_state"`
					State  string `json:"execution_state"`
					Review struct{ State string }
				}
			}
		}
		if err := json.Unmarshal([]byte(batch), &page); err != nil || len(page.Items) != 8+len(f.tasks) {
			t.Fatalf("batch: %v %s", err, batch)
		}
		gotStates := map[string]string{}
		for _, item := range page.Items {
			state := item.Progress.State
			if state == "" {
				state = item.Progress.Run
			}
			if item.Progress.Review.State != "no_record" {
				t.Fatalf("review %s: %s", item.ID, batch)
			}
			gotStates[item.ID] = state
		}
		for i, want := range []string{"running", "waiting", "success_pending_acceptance", "blocked", "no_current_run", "no_current_run", "no_current_run", "no_current_run"} {
			if gotStates[fmt.Sprintf("task_batch_%02d", i)] != want {
				t.Fatalf("card %d want %s: %s", i, want, batch)
			}
		}
		if archive := call("project_tasks", `{"archived":true,"progress":true}`); !strings.Contains(archive, `"task_finished"`) {
			t.Fatal(archive)
		}
		if got := call("router_validate_runflow", `{"graph":{"nodes":[{"id":"notice","kind":"notify","params":{"message":"ok"}}]}}`); !strings.Contains(got, `"valid":true`) || !strings.Contains(got, `"started":false`) {
			t.Fatal(got)
		}
		if got := call("router_capabilities", `{}`); !strings.Contains(got, "task_required") || !strings.Contains(got, "router_search_code") || !strings.Contains(got, "router_start_runflow") {
			t.Fatal(got)
		}
		if got := call("project_inspect", `{"view":"events","task":"#295"}`); !strings.Contains(got, "event-"+id) {
			t.Fatal(got)
		}
		for _, key := range []string{"runs", "nodes", "receipts", "approvals", "worktrees", "acceptance", "routing", "plan", "schedules", "config", "usage"} {
			call("project_inspect", `{"view":"`+key+`"}`)
		}
		for _, view := range []string{"check_report", "check_status"} {
			if _, err := tools["project_inspect"].Handler(ctx, []byte(`{"view":"`+view+`","task":"#295","run_id":"run-a","node_id":"test"}`)); !errors.Is(err, ErrProjectDialogActionNotPiloted) {
				t.Fatalf("report on unbound task: %v", err)
			}
		}
		if got := call("project_inspect", `{"view":"wake","task":"295"}`); !strings.Contains(got, "wake-295") || strings.Contains(got, "processed_at") {
			t.Fatal(got)
		}
		if got := call("project_inspect", `{"view":"pending"}`); !strings.Contains(got, "items") {
			t.Fatal(got)
		}
		if _, err := tools["router_read_file"].Handler(ctx, []byte(`{"task_id":"foreign-card","path":"file.go"}`)); err == nil {
			t.Fatal("foreign task accepted")
		}
		f.svc.SetProjectDialogReadGrant(nil)
		if _, err := tools["router_capabilities"].Handler(ctx, []byte("{}")); err == nil {
			t.Fatal("revoked grant accepted")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	msg := f.postMessage(t, "check", "check")
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
}

// Task-312：wake 收据视图必须暴露唤醒携带的 ask_id，负责人才能把唤醒收据与
// 原问题精确关联（#310 形状的诊断此前只能靠翻原始 payload）。
func TestProjectObservationWakeViewExposesAskID(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_wake_ask", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	ctx := t.Context()
	const id = "task_wake_ask_312"
	if _, err := f.store.CreateTask(ctx, Task{ID: id, TaskNumber: 312, RootID: f.rootID, Status: StatusPending}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PendingAskStoreForRoot(f.rootID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.PostProjectTaskEvent(ctx, f.mainBinding(t), lcTaskEventBatch(f.rootID, "wake-312",
		TaskWakeEvent{TaskID: id, Reason: "awaiting_user", AskID: "ask_312_first", Number: 312})); err != nil {
		t.Fatal(err)
	}
	var got string
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			raw, err := tool.Handler(ctx, []byte(`{"view":"wake","task":"312"}`))
			if err != nil {
				t.Fatalf("wake inspect: %v", err)
			}
			got = raw
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
		}
		t.Fatal("project_inspect not bound")
		return RouterAgentResult{}, nil
	}
	msg := f.postMessage(t, "wake312", "check")
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "wake-312") || !strings.Contains(got, "ask_312_first") {
		t.Fatalf("wake view missing ask binding: %s", got)
	}
}

func TestProjectIntakeSplitIsScopedToMessage(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "proj_split", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.SetApprovalCreator(&recordingKanbanApprovalCreator{})
	f.svc.SetApprovalUserProvider(func() string { return "acct" })
	var splits []ProjectTaskSplit
	var bodies []string
	f.svc.ProjectTaskIntake = func(ctx context.Context, _ ProjectContext, _, body string, check func() error) (string, error) {
		if err := check(); err != nil {
			return "", err
		}
		split, ok := ProjectTaskSplitFromContext(ctx)
		if !ok {
			t.Fatal("missing split")
		}
		splits = append(splits, split)
		bodies = append(bodies, body)
		return "task_saved", nil
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_create_task" {
				_, err := tool.Handler(ctx, []byte(`{"name":"target","task_seq":0,"goal":"part"}`))
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, err
			}
		}
		t.Fatal("missing tool")
		return RouterAgentResult{}, nil
	}
	for i, body := range []string{"  first\n", " second  "} {
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: []string{"first", "second"}[i], Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if len(splits) != 2 || splits[0].MessageID == splits[1].MessageID || splits[0].Sequence != 0 || splits[1].Sequence != 0 || bodies[0] != "  first\n" || bodies[1] != " second  " {
		t.Fatalf("splits=%+v bodies=%q", splits, bodies)
	}
}
