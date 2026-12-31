package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectDialogRecoveryAfterLaunch(t *testing.T) {
	for _, mode := range []string{"failed", "empty", "transient", "stopped", "wrong_run", "unresolved", "busy", "revoked", "moved", "wrong_graph", "frozen", "missing_owner"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var fx *lcDialogActionFixture
			var launch lcActionToolReply
			ready := make(chan struct{})
			unblock := make(chan struct{})
			fx = newLCDialogActionFixture(t, "recover_"+mode, func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				tool, err := lcFindActionTool(req)
				if err != nil {
					return RouterAgentResult{}, err
				}
				launch, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "recover-graph"))
				if err != nil {
					return RouterAgentResult{}, err
				}
				close(ready)
				<-unblock
				if mode == "empty" {
					return RouterAgentResult{FinalText: " \n "}, nil
				}
				return RouterAgentResult{}, errors.New("lost model reply")
			})
			fx.switchTaskToProject(t, "task-a")
			fx.registerPilot(t, "task-a", 2)
			msg := fx.postMessage(t, "recover-user", "启动工作并报告")
			fx.mustAuthorizeDialogAction(t, msg.ID, 0)
			c := fx.mainBinding(t)
			done := make(chan error, 1)
			go func() { _, err := fx.svc.RunProjectDialogTurn(ctx, msg, 0); done <- err }()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("launch: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("no launch")
			}
			if mode == "busy" {
				defer func() { close(unblock); <-done }()
				// Simulate a second reader of the same DB while the first model still works.
				svc := NewService(fx.svc.Roots)
				other, err := svc.taskStore(fx.rootID)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				if err := svc.recoverDialogReplies(ctx, other, c); err != nil {
					t.Fatal(err)
				}
				r, err := svc.ProjectDialogResult(ctx, c, msg.ID)
				if err != nil || r.State != ProjectInboxConsumed || r.Body != "" {
					t.Fatalf("live turn changed: %+v %v", r, err)
				}
				return
			}
			close(unblock)
			if err := <-done; (mode == "empty") != (err == nil) {
				t.Fatalf("unexpected result: %v", err)
			}
			if launch.RunID == "" {
				t.Fatal("no run")
			}
			exec := func(q string, args ...any) {
				t.Helper()
				res, err := fx.store.db.ExecContext(ctx, q, args...)
				if err != nil {
					t.Fatal(err)
				}
				if n, _ := res.RowsAffected(); n != 1 {
					t.Fatalf("fixture changed %d rows", n)
				}
			}
			switch mode {
			case "stopped":
				if err := fx.svc.StopProjectDialog(ctx, c, msg.ID); err != nil {
					t.Fatal(err)
				}
			case "wrong_graph":
				exec("UPDATE runflows SET graph_hash='wrong' WHERE id=?", launch.RunID)
			case "moved", "missing_owner":
				exec("DELETE FROM project_turn_usage WHERE json_extract(usage_json,'$.turn_id')=?", projectDialogInboxRequestID(msg.ID))
				if mode == "moved" {
					exec("UPDATE project_dialog_process SET host='elsewhere',pid=2147483647 WHERE request_id=?", projectDialogInboxRequestID(msg.ID))
				} else {
					exec("DELETE FROM project_dialog_process WHERE request_id=?", projectDialogInboxRequestID(msg.ID))
				}
			case "frozen":
				_, err := fx.store.ProjectCutover().Freeze(ctx, ProjectCutoverRequest{RootID: fx.rootID, TaskID: fx.tasks["task-a"], Binding: fx.binds["task-a"], ExpectedGeneration: 2})
				if err != nil {
					t.Fatal(err)
				}
			case "wrong_run":
				exec("UPDATE router_launch_effects SET run_id='unrelated' WHERE decision_id=?", launch.ActionID)
			case "unresolved":
				exec("UPDATE project_task_cutover_claims SET state='unknown' WHERE run_id=?", launch.RunID)
			case "revoked":
				exec("INSERT INTO project_stops(request_id,project_id,node_id,root_id,root_instance,revision,action_id,target_node_id,target_root_id,state,created_at) VALUES('stop',?,?,?,?,?,?,?,?,'confirmed','now')", c.ProjectID, c.NodeID, c.RootID, c.RootInstance, c.Revision, launch.ActionID, c.NodeID, c.RootID)
			}
			fx.rs.Close()
			if err := fx.store.Close(); err != nil {
				t.Fatal(err)
			}
			svc := NewService(fx.svc.Roots)
			svc.SetRouterConfig(fx.svc.RouterConfig())
			svc.SetRouterAgent(fx.agent)
			rs := svc.RouterServiceForRoot(fx.rootID)
			t.Cleanup(rs.Close)
			store := rs.taskStore()
			t.Cleanup(func() { _ = store.Close() })
			life, cancel := context.WithCancel(ctx)
			defer cancel()
			fx.agent.mu.Lock()
			fx.agent.run = func(_ context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "next"}, nil
			}
			fx.agent.mu.Unlock()
			next := lcDeltaUser("新要求", "next", "next-reply", "main")
			next.RootID, next.Ref = fx.rootID, fx.ref
			m, _, err := svc.PostProjectDialogMessage(ctx, next)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "transient" {
				if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER block_recovery BEFORE INSERT ON router_reply_ledger
WHEN NEW.message_id IN (SELECT id FROM project_dialog_messages WHERE client_message_id='recover-user')
BEGIN SELECT RAISE(ABORT,'database is locked'); END`); err != nil {
					t.Fatal(err)
				}
			}
			go func() { done <- rs.ServeProjectDialog(life, c) }()
			waitForCondition(t, func() bool {
				r, e := svc.ProjectDialogResult(ctx, c, m.ID)
				return e == nil && r.Body == "next"
			})
			if mode == "transient" {
				r, err := svc.ProjectDialogResult(ctx, c, msg.ID)
				if err != nil || r.State != ProjectInboxConsumed {
					t.Fatalf("lock did not block recovery: %+v %v", r, err)
				}
				if _, err = store.db.ExecContext(ctx, "DROP TRIGGER block_recovery"); err != nil {
					t.Fatal(err)
				}
				waitForCondition(t, func() bool {
					got, e := svc.ProjectDialogResult(ctx, c, msg.ID)
					return e == nil && got.State == ProjectInboxProcessed
				})
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			for range 2 {
				r, err := svc.ProjectDialogResult(ctx, c, msg.ID)
				switch mode {
				case "failed", "empty", "transient":
					if err != nil || r.State != ProjectInboxProcessed || !strings.Contains(r.Body, launch.RunID) || !strings.Contains(r.Body, "中断") {
						t.Fatalf("no verified recovery: %+v err=%v", r, err)
					}
					if err := commitProjectDialogAnswer(ctx, store, msg, "late model output"); !errors.Is(err, ErrProjectInboxConflict) {
						t.Fatalf("late reply won: %v", err)
					}
				case "stopped":
					if !errors.Is(err, ErrProjectInboxRevoked) {
						t.Fatalf("stop lost: %+v err=%v", r, err)
					}
				default:
					if err != nil || r.State != ProjectInboxConsumed || r.Body != "" {
						t.Fatalf("uncertain reply changed: %+v %v", r, err)
					}
				}
				if err := svc.recoverDialogReplies(ctx, store, c); err != nil {
					t.Fatal(err)
				}
			}
			runs, err := store.ListRunflowsForTask(ctx, fx.tasks["task-a"])
			if err != nil || len(runs) != 1 || runs[0].ID != launch.RunID || len(fx.agent.seen) != 2 {
				t.Fatalf("replayed: runs=%d calls=%d err=%v", len(runs), len(fx.agent.seen), err)
			}
		})
	}
}

func TestProjectDialogProcessWriteFailure(t *testing.T) {
	ctx := t.Context()
	fx := newLCDialogActionFixture(t, "atomic_consumption", func(context.Context, RouterAgentRequest) (RouterAgentResult, error) {
		return RouterAgentResult{FinalText: "ok"}, nil
	})
	msg := fx.postMessage(t, "atomic", "记录进程失败时不要丢消息")
	c := fx.mainBinding(t)
	if _, err := fx.store.db.ExecContext(ctx, "CREATE TRIGGER fail_record_process BEFORE INSERT ON project_dialog_process BEGIN SELECT RAISE(ABORT, 'process write failed'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || !strings.Contains(err.Error(), "process write failed") {
		t.Fatalf("expected process write failure: %v", err)
	}
	r, err := fx.svc.ProjectDialogResult(ctx, c, msg.ID)
	if err != nil || r.State != ProjectInboxReceived || len(fx.agent.seen) != 0 {
		t.Fatalf("failed write consumed input: %+v err=%v calls=%d", r, err, len(fx.agent.seen))
	}
	if _, err := fx.store.db.ExecContext(ctx, "DROP TRIGGER fail_record_process"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	r, err = fx.svc.ProjectDialogResult(ctx, c, msg.ID)
	if err != nil || r.State != ProjectInboxProcessed || r.Body != "ok" || len(fx.agent.seen) != 1 {
		t.Fatalf("retry failed: %+v err=%v calls=%d", r, err, len(fx.agent.seen))
	}
}

func TestProjectEmptyReplyKeepsSplit(t *testing.T) {
	for _, tc := range []string{"verified", "changed", "wrong-binding"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			f := nativeDialogFixture(t, "empty-split", nil)
			main := f.binds["main"]
			msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "create", Body: "分别核对两份材料"})
			must(t, err, "post")
			var ids []string
			f.agent.run = func(call context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
				turn, _ := ProjectContextTurnFromContext(call)
				turn.MarkProjectSendStarted()
				for i, title := range []string{"A", "B"} {
					split := WithProjectTaskSplit(call, ProjectTaskSplit{MessageID: msg.ID, Sequence: i, Goal: title})
					card, _, _, err := f.svc.CreateBoundProjectTaskOnce(split, CreateTaskInput{RootID: f.rootID, Name: title, Input: msg.Body}, main)
					must(t, err, "create")
					ids = append(ids, card.Task.ID)
				}
				switch tc {
				case "changed":
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_task_intakes SET payload_hash='changed' WHERE task_id=?", ids[1])
				case "wrong-binding":
					_, err = f.store.db.ExecContext(ctx, "UPDATE project_contexts SET revision=revision+1 WHERE task_id=?", ids[1])
				}
				must(t, err, "mutate")
				return RouterAgentResult{SessionKey: req.SessionKey}, nil
			}
			result, turnErr := f.svc.RunProjectDialogTurn(ctx, msg, 0)
			r, err := f.svc.ProjectDialogResult(ctx, main, msg.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc != "verified" {
				if turnErr == nil || r.State != ProjectInboxConsumed || r.Body != "" {
					t.Fatalf("unverified intake: %+v %v", r, turnErr)
				}
				return
			}
			if turnErr != nil || r.State != ProjectInboxProcessed || !strings.Contains(r.Body, "建卡") || result.Result.FinalText != r.Body || len(ids) != 2 {
				t.Fatalf("lost intake: %+v %v", r, turnErr)
			}
			for _, id := range ids {
				origin, err := splitOrigin(ctx, f.store, main, id)
				if err != nil || origin.ID != msg.ID || strings.Count(r.Body, id) != 1 {
					t.Fatalf("lost split %s: %+v %v", id, r, err)
				}
			}
			if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || len(f.agent.seen) != 1 {
				t.Fatal("duplicate dispatch")
			}
		})
	}
}
