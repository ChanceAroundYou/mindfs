package mindfs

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
	f.svc.SetApprovalCreator(&recordingMindfsApprovalCreator{})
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
					if _, err := create.Handler(ctx, []byte(`{"name":"blocked","task_seq":3,"launch":"ordinary"}`)); err == nil {
						t.Fatal("non-owner direct launch allowed")
					}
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
	seedProjectProgressBatch(t, f)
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
		for _, key := range []string{`"summary":`, `"current_run":`, `"run_id":"run_batch_00"`, `"next_action":"inspect_action"`, `"blocked_reason":"wake_unverified"`, `"execution":`} {
			if !strings.Contains(detail, key) {
				t.Fatalf("missing %s in %s", key, detail)
			}
		}
		batch := call("project_tasks", `{"progress":true}`)
		if strings.Contains(batch, `"next_action":"wait"`) {
			t.Fatal("batch recommended waiting without verifying any wake source")
		}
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

func TestProjectIntakeSplitIsScopedToMessage(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "proj_split", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.SetApprovalCreator(&recordingMindfsApprovalCreator{})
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

type pageOwnerProbe struct {
	ownerTurnSource
	checks int
}

func (p *pageOwnerProbe) ProjectOwnerAccess(_ context.Context, _ ProjectContext, actor string) bool {
	p.checks++
	return p.allowed && actor == "owner"
}

func TestProjectTasksPageUsesOneOwnerCheck(t *testing.T) {
	ctx := t.Context()
	f := newLCConsumeFixture(t, "page-owner", false)
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	f.post(t, ProjectDialogMessageInput{Body: "read tasks", ClientMessageID: "page-1", ReplyID: "page-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	if store.scopeSource != nil {
		t.Fatal("test requires native project routes")
	}
	for _, id := range []string{"page-a", "page-b", "page-stop", "page-bad", "page-free"} {
		_, err := store.CreateTask(ctx, Task{ID: id, RootID: f.root, Status: StatusPending, Name: id}, TaskEvent{ID: "ev-" + id, TaskID: id, Type: "created"})
		must(t, err, "create task")
		if id != "page-free" {
			_, err = f.rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: f.ref, ContextKey: ProjectTaskContextKey(id), TaskID: id})
			must(t, err, "bind")
		}
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_route_history SELECT root_id,task_id,project_id,root_instance,revision,2,revision,'',0,1 FROM project_contexts WHERE task_id='page-stop';
	UPDATE project_contexts SET session_key='mismatch' WHERE task_id='page-bad'`)
	must(t, err, "seed stopped and malformed routes")
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	probe := &pageOwnerProbe{}
	f.svc.SetProjectDialogReadGrantSource(probe)
	tool := (&routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return &routerReadTarget{}, nil }}).projectTasks(turn)
	for _, allowed := range []bool{true, false} {
		probe.allowed, probe.checks = allowed, 0
		reply, err := tool.Handler(ctx, []byte(`{"progress":true}`))
		must(t, err, "page")
		var page struct{ Items []map[string]any }
		must(t, json.Unmarshal([]byte(reply), &page), "decode")
		if len(page.Items) != 5 || probe.checks != 1 {
			t.Fatalf("tasks=%d owner checks=%d", len(page.Items), probe.checks)
		}
		for _, item := range page.Items {
			id := item["task_id"].(string)
			want := allowed && (id == "page-a" || id == "page-b")
			if (item["eligible"] == true) != want || want && item["generation"] != float64(1) {
				t.Fatalf("allowed=%v task=%s eligibility=%v generation=%v", allowed, id, item["eligible"], item["generation"])
			}
		}
	}
}

func TestProjectTasksPageBindingAndReviewState(t *testing.T) {
	ctx := t.Context()
	f := newLCConsumeFixture(t, "task-page-review", false)
	f.post(t, ProjectDialogMessageInput{Body: "read tasks", ClientMessageID: "page-1", ReplyID: "page-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	for _, id := range []string{"one", "two", "three"} {
		_, err := store.CreateTask(ctx, Task{ID: id, RootID: f.root, Status: StatusPending, Name: id}, TaskEvent{ID: "ev-" + id, TaskID: id, Type: "created"})
		must(t, err, "create")
	}
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	must(t, setTaskEngine(ctx, store.db, "two", EngineWorkflow, "run-two"), "workflow")
	must(t, setTaskEngine(ctx, store.db, "three", "legacy", ""), "legacy")
	page, err := store.ListTasks(ctx, ListTasksOptions{projectMain: &b})
	must(t, err, "page")
	if len(page) != 3 {
		t.Fatal(len(page))
	}
	for _, task := range page {
		engine, err := store.TaskEngine(ctx, task.ID)
		if err != nil || engine.Engine != task.ExecutionEngine || engine.RunflowID != task.RunflowID {
			t.Fatalf("binding differs for %s: %+v %v", task.ID, engine, err)
		}
	}
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	tool := (&routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return &routerReadTarget{}, nil }}).projectTasks(turn)
	for _, state := range []string{"unknown", "no_record", "unavailable"} {
		switch state {
		case "no_record":
			must(t, projectReviewSchema(ctx, store), "initialize reviews")
		case "unavailable":
			_, err := store.db.ExecContext(ctx, "ALTER TABLE project_delivery_reviews RENAME TO hidden_reviews")
			must(t, err, "hide reviews")
		}
		reply, err := tool.Handler(ctx, []byte(`{"task":"one"}`))
		must(t, err, "exact")
		type view struct {
			State  string
			Review struct{ State string }
		}
		var result struct {
			Items []struct{ Progress, Summary view }
		}
		must(t, json.Unmarshal([]byte(reply), &result), "decode")
		if len(result.Items) != 1 {
			t.Fatal(reply)
		}
		item := result.Items[0]
		if state == "unavailable" {
			if item.Summary.State != "unavailable" || item.Progress.Review.State != "unknown" {
				t.Fatal(reply)
			}
		} else if item.Progress.Review.State != state || item.Summary.Review.State != state {
			t.Fatal(reply)
		}
	}
}
