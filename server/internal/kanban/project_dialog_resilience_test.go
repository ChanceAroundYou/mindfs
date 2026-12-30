package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestProjectProviderFailureReceipt(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "provider_failure")
	in := lcDeltaUser("继续处理原任务", "original", "r1", "project-main")
	in.Source = "workspace"
	msg := f.post(t, in)
	c, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	calls := 0
	f.svc.SetRouterAgent(&dispatchTestAgent{f.agent, func(call context.Context) error {
		calls++
		turn, _ := ProjectContextTurnFromContext(call)
		turn.MarkProjectSendStarted()
		return fmt.Errorf("upstream private error: %w", types.ErrProjectProviderUnavailable)
	}})
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, types.ErrProjectProviderUnavailable) {
		t.Fatal(err)
	}
	store := f.rs.taskStore()
	if err := f.svc.recoverDialogReplies(ctx, store, c); err != nil {
		t.Fatal(err)
	}
	page, err := f.svc.WorkspaceChatPage(ctx, c, 0)
	if err != nil || len(page.Messages) != 1 || page.StopMessageID != msg.ID || page.ReplyPending {
		t.Fatalf("%+v %v", page, err)
	}
	m := page.Messages[0]
	if m.Phase != "unknown" || m.State != "consumed" || m.FailureCode != "provider_unavailable" || m.Answer != "" {
		t.Fatalf("lost cause or forged answer: %+v", m)
	}
	out := map[string]any{}
	if err := projectMessageReceipt(ctx, f.svc, store, c, msg.ID, out); err != nil || out["failure_code"] != m.FailureCode || out["reply_recorded"] != false {
		t.Fatalf("%v %v", out, err)
	}
	if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, ErrProjectDialogAlreadyConsumed) || calls != 1 {
		t.Fatalf("replay: %v calls=%d", err, calls)
	}
	if err := f.svc.StopProjectDialog(ctx, c, msg.ID); err != nil {
		t.Fatal(err)
	}
	page, err = f.svc.WorkspaceChatPage(ctx, c, 0)
	if err != nil || page.Messages[0].State != "stopped" || page.Messages[0].FailureCode != "" {
		t.Fatalf("%+v %v", page, err)
	}
}

// Use a second connection so the real read-to-write transaction encounters SQLITE_BUSY.
func TestProjectDialogBusyReply(t *testing.T) {
	ctx := t.Context()
	f := newLCDeltaFixture(t, "busy_reply")
	msg := f.post(t, lcDeltaUser("方向", "a", "user:a", "main"))
	c, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatal(err)
	}
	store := f.rs.taskStore()
	base, err := store.ProjectPlan(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	id := "dialog:" + msg.ID
	if err := f.svc.consumeProjectDialogReceipt(ctx, c, msg, id, id); err != nil {
		t.Fatal(err)
	}
	var index int
	var name, path string
	if err := store.db.QueryRow("PRAGMA database_list").Scan(&index, &name, &path); err != nil || path == "" {
		t.Fatalf("path %q: %v", path, err)
	}
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = store.db.Exec("PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	if _, err = other.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(35*time.Millisecond, func() { _, err := other.Exec("ROLLBACK"); released <- err })
	raw := "好的。\n<project-workspace-plan>\n{\"goal\":\"建设项目\"}\n</project-workspace-plan>"
	var visible string
	err = commitProjectDialogAnswerWithPlan(ctx, store, msg, raw, c, &base, &visible)
	if e := <-released; e != nil {
		t.Fatal(e)
	}
	if err != nil || visible != "好的。" {
		t.Fatalf("lost reply: %q %v", visible, err)
	}
	p, err := store.ProjectPlan(ctx, c)
	if err != nil || p.Version != 1 || p.Goal != "建设项目" {
		t.Fatalf("lost plan: %+v %v", p, err)
	}
}

func TestProjectInterruptedRepairRecovery(t *testing.T) {
	for _, mode := range []string{"applied", "missing_effect", "unknown", "stopped", "changed_run", "changed_claim", "wrong_digest"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			task := f.tasks["task-a"]
			b := f.mainBinding(t)
			must(t, f.svc.SetProjectDialogActionPilot(nil), "retire pilot")
			state, err := f.store.ProjectCutover().ResolveTask(ctx, f.rootID, task)
			must(t, err, "owner")
			_, err = f.svc.BindProjectTask(ctx, f.rootID, task, state.Generation, f.svc.ApprovalUser())
			must(t, err, "bind")
			f.svc.SetApprovalCreator(nil)
			f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, task): {done: make(chan struct{})}}
			defer func() { f.svc.workflowDrives = nil }()
			var action string
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				turn, _ := ProjectContextTurnFromContext(ctx)
				turn.MarkProjectSendStarted()
				for _, tool := range req.Tools {
					if tool.Name != "project_request_repair" {
						continue
					}
					got, err := lcInvokeActionTool(ctx, tool, map[string]any{"task_id": task, "run_id": f.runID, "node_run_id": "node-closeout", "instruction": "核对产物后修正", "action_seq": 0})
					if err != nil || !got.Processed {
						return fmt.Errorf("repair %+v %v", got, err)
					}
					action = got.ActionID
					return types.ErrProjectProviderUnavailable
				}
				return errors.New("no repair tool")
			}
			msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", Body: "继续处理原卡", ClientMessageID: "resume"})
			must(t, err, "post")
			before, err := f.store.RunflowNodeByID(ctx, "node-closeout")
			must(t, err, "before")
			if _, err = f.svc.RunProjectDialogTurn(ctx, msg, 0); !errors.Is(err, types.ErrProjectProviderUnavailable) || action == "" {
				t.Fatalf("send: %v", err)
			}
			err = nil
			switch mode {
			case "missing_effect":
				_, err = f.store.db.Exec("DELETE FROM task_events WHERE id=?", "project-effect:"+action)
			case "unknown":
				_, err = f.store.db.Exec("UPDATE pending_asks SET status='execution_unknown' WHERE decision_id=?", ProjectActionIntentRequestID(action))
			case "stopped":
				err = f.svc.StopProjectDialog(ctx, b, msg.ID)
			case "changed_run":
				_, err = f.store.db.Exec("UPDATE task_execution_engines SET runflow_id='other' WHERE task_id=?", task)
			case "wrong_digest":
				_, err = f.store.db.Exec("UPDATE task_events SET payload_json='{}' WHERE id=?", "project-effect:"+action)
			case "changed_claim":
				_, err = f.store.db.Exec("UPDATE project_task_cutover_claims SET run_id='other' WHERE effect_id=?", action)
			}
			must(t, err, "change")
			if mode == "applied" {
				// The next serve must restore the answer before letting a real
				// worker event act. A new user instruction is not needed.
				batch := lcTaskEventBatch(f.rootID, "after-repair", TaskWakeEvent{TaskID: task, Reason: "success", RunID: f.runID})
				_, _, err = f.svc.PostProjectTaskEvent(ctx, b, batch)
				must(t, err, "post Worker completion")
				checked := make(chan error, 1)
				f.next = func(ctx context.Context, req RouterAgentRequest) error {
					turn, _ := ProjectContextTurnFromContext(ctx)
					if !turn.background {
						return errors.New("replayed foreground")
					}
					checked <- turn.checkEventInput(ctx, f.store, task)
					return nil
				}
				cancel, done := lcStartServe(t, f.svc, f.rs, b)
				waitForCondition(t, func() bool {
					r, e := f.store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
					return e == nil && r.State == ProjectInboxProcessed
				})
				lcStopServe(t, cancel, done)
				select {
				case err := <-checked:
					must(t, err, "background blocked after verified repair")
				default:
					t.Fatal("no worker continuation")
				}
			}
			for range 2 {
				must(t, f.svc.recoverDialogReplies(ctx, f.store, b), "recover")
			}
			page, err := f.svc.WorkspaceChatPage(ctx, b, 0)
			if err != nil || len(page.Messages) != 1 {
				t.Fatalf("page %+v %v", page, err)
			}
			m := page.Messages[0]
			if mode == "applied" {
				if m.State != "processed" || !strings.Contains(m.Answer, action) || !strings.Contains(m.Answer, "返修") {
					t.Fatalf("lost effect %+v", m)
				}
			} else if m.Answer != "" || m.State == "processed" {
				t.Fatalf("false recovery %+v", m)
			}
			after, err := f.store.RunflowNodeByID(ctx, "node-closeout")
			if err != nil || after.ExecutionGen != before.ExecutionGen+1 {
				t.Fatalf("replayed: %+v %v", after, err)
			}
		})
	}
}
