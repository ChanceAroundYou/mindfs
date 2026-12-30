package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Exercise the durable owner tool, rather than constructing a disposition
// context directly: the exception must retain the authorization boundary.
func forceCloseFixture(t *testing.T, label string) *lcCloseoutFixture {
	t.Helper()
	f := newLCCloseout(t)
	if label != "task-a" {
		f.switchTaskToProject(t, label)
	}
	must(t, f.svc.SetProjectDialogActionPilot(nil), "owner")
	id := f.tasks[label]
	state, err := f.store.ProjectCutover().ResolveTask(t.Context(), f.rootID, id)
	must(t, err, "route")
	_, err = f.svc.BindProjectTask(t.Context(), f.rootID, id, state.Generation, f.svc.ApprovalUser())
	must(t, err, "owner binding")
	return f
}

func forceCloseInvoke(t *testing.T, f *lcCloseoutFixture, label string, modify func(map[string]any)) (lcActionToolReply, error) {
	t.Helper()
	id := f.tasks[label]
	task, err := f.store.GetTask(t.Context(), id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(t.Context(), f.store, id)
	must(t, err, "run")
	version, err := projectDispositionVersion(t.Context(), f.store, task, run)
	must(t, err, "disposition version")
	disposition := map[string]any{"kind": "force_close", "version": version, "basis": "负责人决定按现有成果结束", "evidence": "已核对原任务和现有记录", "risk": "未完成独立验收"}
	if modify != nil {
		modify(disposition)
	}
	var result lcActionToolReply
	var callErr error
	called := false
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_disposition" {
				called = true
				args := map[string]any{"task_id": id, "action_seq": 0, "disposition": disposition}
				if run != nil {
					args["run_id"] = run.ID
				}
				result, callErr = lcInvokeActionTool(ctx, tool, args)
				return nil
			}
		}
		return fmt.Errorf("missing project_disposition")
	}
	f.seq++
	f.postAndServe(t, fmt.Sprintf("force-close-%s-%d", label, f.seq), "负责人确认结束任务并归档")
	if !called {
		t.Fatal("owner tool not bound")
	}
	return result, callErr
}

func TestProjectForceCloseOwnerOriginalCard(t *testing.T) {
	for _, label := range []string{"task-a", "task-b"} {
		t.Run(label, func(t *testing.T) {
			f := forceCloseFixture(t, label)
			id := f.tasks[label]
			if label == "task-a" {
				_, err := f.store.ReplaceAcceptanceItems(t.Context(), id, f.runID, []AcceptanceItemInput{{Text: "已有验收项", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}})
				must(t, err, "existing acceptance")
			}
			reply, err := forceCloseInvoke(t, f, label, nil)
			if err != nil || !reply.Processed || reply.ActionID == "" {
				t.Fatalf("owner action: %+v %v", reply, err)
			}
			task, err := f.store.GetTask(t.Context(), id)
			must(t, err, "closed task")
			if task.Status != StatusSuccess || task.ArchivedAt == "" {
				t.Fatalf("force close must complete and archive original task: %+v", task)
			}
			run, err := projectBoundRun(t.Context(), f.store, id)
			must(t, err, "bound run")
			audit := map[string]any{}
			must(t, projectDispositionReadout(t.Context(), f.svc, f.store, task, run, audit), "read disposition")
			if audit["last_disposition"] == nil || audit["force_close"].(map[string]any)["state"] != "terminal" {
				t.Fatal("missing forced disposition after archive")
			}
			must(t, projectCloseoutDiagnosis(t.Context(), f.svc, f.store, task, run, audit), "diagnosis")
			if audit["disposition"].(map[string]any)["kind"] != "force_close" {
				t.Fatal("forced disposition hidden in diagnosis")
			}
			must(t, projectOperations(t.Context(), f.store, id, f.svc.ApprovalUser(), 0, audit), "audit")
			operations := audit["items"].([]map[string]any)
			if len(operations) != 1 || operations[0]["op"] != "force_close" || operations[0]["status"] != "executed" || operations[0]["decided_by"] != "controller" {
				t.Fatalf("force close audit: %v", operations)
			}
			events, err := f.store.ListEvents(t.Context(), id)
			must(t, err, "events")
			effects, dispositions := 0, 0
			for _, event := range events {
				switch event.Type {
				case "project_effect":
					if strings.Contains(event.Payload, reply.ActionID) && strings.Contains(event.Payload, `"disposition"`) {
						effects++
					}
				case "project_disposition":
					if strings.Contains(event.Payload, reply.ActionID) && strings.Contains(event.Payload, `"force_close"`) {
						dispositions++
					}
				}
			}
			if effects != 1 || dispositions != 1 {
				t.Fatalf("missing original action receipts: effects=%d dispositions=%d", effects, dispositions)
			}
			if label == "task-a" {
				items, err := f.store.ListAcceptanceItems(t.Context(), id, f.runID)
				must(t, err, "acceptance")
				if len(items) != 1 || items[0].Status != AcceptanceStatusOpen {
					b, _ := json.Marshal(items)
					t.Fatalf("force close must not assert acceptance met: %s", b)
				}
			}
		})
	}
}

func TestProjectForceCloseRejectsUnsafeState(t *testing.T) {
	for _, kind := range []string{"missing-risk", "stale-version", "active-node", "active-review"} {
		t.Run(kind, func(t *testing.T) {
			f := forceCloseFixture(t, "task-a")
			id := f.tasks["task-a"]
			switch kind {
			case "active-node":
				must(t, f.store.UpsertRunflowNode(t.Context(), RunflowNode{ID: "node-closeout", RunID: f.runID, NodeID: "build", Status: RunflowNodeRunning}), "active worker")
			case "active-review":
				tieredReviewRow(t, f, "active-force-review", id, f.runID, "running", 1, "[]", "")
			}
			reply, err := forceCloseInvoke(t, f, "task-a", func(d map[string]any) {
				switch kind {
				case "missing-risk":
					d["risk"] = ""
				case "stale-version":
					d["version"] = strings.Repeat("0", 64)
				}
			})
			if err == nil && reply.Processed {
				t.Fatalf("accepted %s: %+v", kind, reply)
			}
			task, err := f.store.GetTask(t.Context(), id)
			must(t, err, "task")
			if task.Status != StatusPending || task.ArchivedAt != "" {
				t.Fatalf("%s changed task: %+v", kind, task)
			}
			var n int
			must(t, f.store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM task_events WHERE task_id=? AND type IN ('project_disposition','project_effect')`, id).Scan(&n), "effects")
			if n != 0 {
				t.Fatalf("%s left %d effects", kind, n)
			}
		})
	}
}

func TestProjectForceCloseDispositionFailureRollsBack(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	ctx := t.Context()
	id := f.tasks["task-a"]
	must(t, ensureStopScopeSchema(ctx, f.store.db), "stop schema")
	_, err := f.store.db.ExecContext(ctx, `CREATE TRIGGER fail_force_disposition BEFORE INSERT ON task_events WHEN NEW.type='project_disposition' BEGIN SELECT RAISE(ABORT,'forced disposition failure'); END`)
	must(t, err, "inject failure")
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err == nil && reply.Processed {
		t.Fatalf("failed write reported success: %+v", reply)
	}
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	if task.Status != StatusPending || task.ArchivedAt != "" {
		t.Fatalf("partial completion: %+v", task)
	}
	var effects, sealed int
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM task_events WHERE task_id=? AND type IN ('project_disposition','project_effect')`, id).Scan(&effects), "effect count")
	must(t, f.store.db.QueryRowContext(ctx, `SELECT count(*) FROM stop_scopes WHERE task_id=? AND state IN ('sealed','confirmed')`, id).Scan(&sealed), "seal count")
	if effects != 0 || sealed != 0 {
		t.Fatalf("rollback left effects=%d sealed=%d", effects, sealed)
	}
	_, err = f.store.db.ExecContext(ctx, "DROP TRIGGER fail_force_disposition")
	must(t, err, "remove injected failure")
	reply, err = forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("retry after rollback blocked: %+v %v", reply, err)
	}
}

// The owner may explicitly record the risk and close even when the requested
// independent review is missing; a review that is currently running is blocked.
func TestProjectForceCloseRecordsRiskForMissingRequiredReview(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	tieredReviewDemand(t, f, "完成后必须由独立复核确认交付")
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("owner exception: %+v %v", reply, err)
	}
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task")
	if task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Fatalf("owner exception did not close task: %+v", task)
	}
	events, err := f.store.ListEvents(t.Context(), task.ID)
	must(t, err, "events")
	found := false
	for _, event := range events {
		if event.Type == "project_disposition" && strings.Contains(event.Payload, "未完成独立验收") {
			found = true
		}
	}
	if !found {
		t.Fatal("missing risk in disposition")
	}
}

func TestProjectForceCloseRejectsDelegatedAuthority(t *testing.T) {
	f := newLCCloseout(t) // injected pilot is delegated, not durable owner authority
	f.next = func(_ context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name == "project_disposition" {
				return fmt.Errorf("non-owner received disposition tool")
			}
		}
		return nil
	}
	f.postAndServe(t, "not-owner", "检查工具")
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task")
	if task.Status != StatusPending || task.ArchivedAt != "" {
		t.Fatalf("delegated action changed task: %+v", task)
	}
}

func TestProjectForceCloseHistoricalCards(t *testing.T) {
	for _, tc := range []struct {
		effect       string
		legacy, busy bool
	}{
		{effect: newID("taskwake")},
		{effect: "task-instruction:msg-a"},
		{effect: "router-event:event-a"},
		{effect: "pact-010203", busy: true},
		{effect: "taskwakeX123", busy: true},
		{effect: "router-event:", busy: true},
		{effect: newID("taskwake"), legacy: true, busy: true},
	} {
		t.Run(tc.effect, func(t *testing.T) {
			f := forceCloseFixture(t, "task-a")
			ctx, id := t.Context(), f.tasks["task-a"]
			state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, id)
			must(t, err, "current binding")
			_, err = f.store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{
				RootID: f.rootID, TaskID: id, Binding: state.Binding,
				ExpectedGeneration: state.Generation, Side: ProjectCutoverSideProject, EffectID: tc.effect,
			})
			must(t, err, "claim")
			if tc.legacy {
				_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_cutover_claims SET side='legacy' WHERE task_id=? AND effect_id=?", id, tc.effect)
				must(t, err, "prior legacy writer")
			}
			task, err := f.store.GetTask(ctx, id)
			must(t, err, "task")
			run, err := projectBoundRun(ctx, f.store, id)
			must(t, err, "run")
			out := map[string]any{}
			must(t, projectDispositionReadout(ctx, f.svc, f.store, task, run, out), "preflight")
			info := out["force_close"].(map[string]any)
			if tc.busy {
				if info["state"] != "busy" || !strings.Contains(fmt.Sprint(info["reason"]), "active execution claim") {
					t.Fatalf("unexplained active writer: %v", info)
				}
			} else if info["state"] != "idle" {
				t.Fatalf("delivery blocked preflight: %v", info)
			}
			reply, err := forceCloseInvoke(t, f, "task-a", nil)
			if !tc.busy && (err != nil || !reply.Processed) {
				t.Fatalf("idle card blocked: %+v %v", reply, err)
			}
			if tc.busy && err == nil && reply.Processed {
				t.Fatal("active writer not protected")
			}
			task, err = f.store.GetTask(ctx, id)
			must(t, err, "task")
			if (task.ArchivedAt != "") == tc.busy {
				t.Fatalf("archive=%q busy=%t", task.ArchivedAt, tc.busy)
			}
			var got string
			must(t, f.store.db.QueryRowContext(ctx, "SELECT state FROM project_task_cutover_claims WHERE task_id=? AND effect_id=?", id, tc.effect).Scan(&got), "claim retained")
			if got != "claimed" {
				t.Fatalf("unrelated receipt changed: %s", got)
			}
		})
	}
}

func TestProjectForceCloseReopenedWithDisposition(t *testing.T) {
	f := forceCloseFixture(t, "task-a")
	ctx, id := t.Context(), f.tasks["task-a"]
	_, err := f.store.db.ExecContext(ctx, "UPDATE tasks SET status='success',worktree_path=? WHERE id=?", t.TempDir(), id)
	must(t, err, "prior terminal status")
	must(t, f.store.ReopenTask(ctx, id), "reopen")
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at)
 SELECT 'previous',id,'project_disposition','{"decision":{"kind":"external_verified"}}',created_at FROM tasks WHERE id=?`, id)
	must(t, err, "prior disposition")
	reply, err := forceCloseInvoke(t, f, "task-a", nil)
	if err != nil || !reply.Processed {
		t.Fatalf("reopened card blocked: %+v %v", reply, err)
	}
	var n int
	must(t, f.store.db.QueryRowContext(ctx, "SELECT count(*) FROM task_events WHERE task_id=? AND type='project_disposition'", id).Scan(&n), "dispositions")
	if n != 2 {
		t.Fatalf("dispositions=%d", n)
	}
}
