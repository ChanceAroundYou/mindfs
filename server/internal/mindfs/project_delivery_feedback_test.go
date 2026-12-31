package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// This exercises projection and transaction boundaries; TestProjectOwnerLoop
// covers the actual workflow, review and completion producing these records.
func TestProjectDeliveryFeedback(t *testing.T) {
	ctx := t.Context()
	f := nativeDialogFixture(t, "feedback", nil)
	b := f.mainBinding(t)
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Timeline: "project-main", ClientMessageID: "initial", Body: "补齐后归档"}
	original, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	must(t, err, "post")
	var task Task
	f.agent.run = func(c context.Context, r RouterAgentRequest) (RouterAgentResult, error) {
		off := false
		d, _, _, err := f.svc.CreateBoundProjectTaskOnce(WithProjectTaskSplit(c, ProjectTaskSplit{MessageID: original.ID, Goal: "核验"}), CreateTaskInput{RootID: f.rootID, Name: "核验", Input: original.Body, StartImmediately: &off}, b)
		task = d.Task
		return RouterAgentResult{SessionKey: r.SessionKey, FinalText: "已派工"}, err
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, original, 0)
	must(t, err, "initial reply")
	input.Origin = projectDeliveryOrigin
	if _, _, err = f.svc.PostProjectDialogMessage(ctx, input); err == nil {
		t.Fatal("external delivery origin accepted")
	}
	seq := 1
	p := projectCloseoutProposal{Ref: b.Ref, Owner: b.OwnerID, Decision: "completion-id", Kind: "complete_task", Args: projectCloseoutArgs{TaskID: task.ID, ActionSeq: &seq, RunID: "run", Summary: "按要求补齐材料"}}
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO project_decisions(project_id,decision_id,version,request_id,kind,payload_json,created_at) VALUES(?, ?, 1, 'complete:decision','project_complete_task',?,'now')`, b.ProjectID, p.Decision, string(mustJSON(t, p)))
	must(t, err, "decision")
	must(t, f.store.UpdateTaskResultSummary(ctx, task.ID, p.Args.Summary), "summary")
	must(t, f.store.UpdateTaskStatus(ctx, task.ID, StatusSuccess, true), "task success")
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, SessionKey: b.SessionKey, Ref: b.Ref, background: true, holder: f.rs}
	// Resume from the immutable approval proposal with no live model turn.
	proposal := p
	proposal.Kind = "archive_task"
	proposal.Decision = "archive-decision"
	proposal.BackgroundArchive = true
	var restored projectCloseoutProposal
	must(t, json.Unmarshal(mustJSON(t, proposal), &restored), "reload archive proposal")
	effect := (&projectActionResume{}).effect(restored)
	archive := func() error {
		c := context.WithValue(ctx, projectEffectKey{}, effect)
		_, err := f.store.SetTaskArchived(c, task.ID, true)
		return err
	}
	page := func(before int64) WorkspacePage {
		pg, err := f.svc.WorkspaceChatPage(ctx, b, before)
		must(t, err, "page")
		return pg
	}
	if pg := page(0); len(pg.Messages) != 1 || pg.Messages[0].Answer != "已派工" {
		t.Fatalf("initial page %+v", pg)
	}
	// A status flag without a matching completion record proves nothing.
	must(t, archive(), "archive without receipt")
	if pg := page(0); len(pg.Messages) != 1 {
		t.Fatalf("unverified result %+v", pg)
	}
	_, err = f.store.SetTaskArchived(ctx, task.ID, false)
	must(t, err, "restore")
	must(t, f.store.UpsertTaskCompletion(ctx, TaskCompletion{TaskID: task.ID, RunID: "run", DecisionID: p.Decision, Status: CompletionStatusCompleted, ReportJSON: "{}"}), "receipt")
	// Reproduce a stale successful Task read with a subsequently cancelled
	// card or edited summary inside the transaction. Neither can announce success.
	for _, change := range []string{"status='cancelled'", "result_summary='changed'"} {
		func() {
			stale, err := f.store.GetTask(ctx, task.ID)
			must(t, err, "read original")
			tx, err := f.store.db.BeginTx(ctx, nil)
			must(t, err, "begin stale snapshot")
			defer tx.Rollback()
			stale.ArchivedAt = "2026-12-31T11:00:00Z"
			_, err = tx.ExecContext(ctx, "UPDATE tasks SET archived_at=?, "+change+" WHERE id=?", stale.ArchivedAt, task.ID)
			must(t, err, "change terminal fact")
			must(t, recordProjectDelivery(ctx, tx, stale, effect), "stale task")
			var n int
			must(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_dialog_messages WHERE origin=?`, projectDeliveryOrigin).Scan(&n), "count deliveries")
			if n != 0 {
				t.Fatalf("stale delivery after %s", change)
			}
		}()
	}
	effect.action = "archive-2"
	_, err = f.store.db.ExecContext(ctx, `CREATE TRIGGER fail_feedback BEFORE INSERT ON project_dialog_messages WHEN NEW.origin='task_delivery' BEGIN SELECT RAISE(ABORT,'feedback storage failure');END`)
	must(t, err, "fault")
	if err = archive(); err == nil || !strings.Contains(err.Error(), "feedback storage failure") {
		t.Fatalf("fault not reached: %v", err)
	}
	got, err := f.store.GetTask(ctx, task.ID)
	if err != nil || got.ArchivedAt != "" {
		t.Fatalf("partial archive %+v %v", got, err)
	}
	_, err = f.store.db.ExecContext(ctx, "DROP TRIGGER fail_feedback")
	must(t, err, "restore storage")
	must(t, archive(), "archive")
	must(t, archive(), "retry")
	pg := page(0)
	if len(pg.Messages) != 2 || pg.Messages[0].Answer != "已派工" || pg.ReplyPending || pg.StopMessageID != "" {
		t.Fatalf("history %+v", pg)
	}
	m := pg.Messages[1]
	if m.Kind != "delivery" || m.Body != "" || !strings.Contains(m.Answer, p.Args.Summary) || m.Sequence <= original.Sequence || len(page(m.Sequence).Messages) != 1 {
		t.Fatalf("bad delivery %+v", m)
	}
	raw, err := projectHistoryRead(ctx, turn, f.store, projectHistoryArgs{MessageID: m.ID})
	if err != nil || !strings.Contains(raw, `"role":"router"`) || !strings.Contains(raw, p.Args.Summary) {
		t.Fatalf("feedback lookup %s %v", raw, err)
	}
	for _, q := range []projectHistoryArgs{{SnapshotSeq: original.Sequence}, {Query: "不匹配"}} {
		before, readErr := projectHistoryRead(ctx, turn, f.store, q)
		if readErr != nil || strings.Contains(before, p.Args.Summary) {
			t.Fatalf("delivery crossed cursor or query %v: %s", readErr, before)
		}
	}
	for _, q := range []projectHistoryArgs{{Query: "补齐材料"}, {MessageID: m.ID, Around: 1}} {
		after, readErr := projectHistoryRead(ctx, turn, f.store, q)
		if readErr != nil || strings.Count(after, p.Args.Summary) != 1 {
			t.Fatalf("missing or duplicated delivery: %s %v", after, readErr)
		}
	}
	delta, err := projectDialogDeltaMessages(ctx, f.store.db, f.rootID, b.ProjectID, b.ContextKey, original.Sequence, m.Sequence+1)
	if err != nil || len(delta) > 0 {
		t.Fatalf("delivery became prompt input %+v %v", delta, err)
	}
	if _, err := nextProjectDialogMessage(ctx, f.store, b); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("feedback admitted as input: %v", err)
	}
	if _, err = f.store.db.ExecContext(ctx, `UPDATE project_inbox_messages SET state='revoked' WHERE request_id=?`, projectDialogInboxRequestID(original.ID)); err != nil {
		t.Fatal(err)
	}
	for _, row := range page(0).Messages {
		if row.Kind == "delivery" {
			t.Fatalf("revoked delivery exposed %s", row.ID)
		}
	}

	if _, err := projectHistoryRead(ctx, turn, f.store, projectHistoryArgs{MessageID: m.ID}); !errors.Is(err, ErrProjectDialogResultNotFound) {
		t.Fatalf("revoked delivery remains searchable: %v", err)
	}
}

// The compatibility grant requires an actual user decision. Unlike the
// automatic-policy loop, the continuation has no originating turn context.
func TestProjectDeliveryFeedbackAfterApproval(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	main := f.mainBinding(t)
	f.next = func(context.Context, RouterAgentRequest) error { return nil }
	original, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
		RootID: f.rootID, Ref: f.ref, Source: "workspace", Timeline: "project-main", ClientMessageID: "original", Body: "交付 result.txt"})
	must(t, err, "post")
	f.serveProjectDialog(t, original)
	// Associate the fixture's existing execution with the real input.
	_, err = f.store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at)
 VALUES('origin',?,'task_created',json_object('input',?,'project_intake',1,'project_split',json_object('message_id',?)),?)`,
		f.tasks["task-a"], original.Body, original.ID, original.CreatedAt)
	must(t, err, "split origin")
	f.approve(t, f.request(t, "record_acceptance", lcEvidence("result.txt"), true))
	f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "verified result"}, true))
	// Only the proposal is made from a simulated background turn.
	previous := f.agent.run
	f.agent.run = func(c context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turn, _ := ProjectContextTurnFromContext(c)
		turn.background = true
		defer func() { turn.background = false }()
		return previous(c, req)
	}
	ask := f.request(t, "archive_task", nil, true)
	check := func(want int) {
		t.Helper()
		page, err := f.svc.WorkspaceChatPage(ctx, main, 0)
		must(t, err, "chat")
		got := 0
		for _, m := range page.Messages {
			if m.Kind == "delivery" && strings.Contains(m.Answer, "verified result") {
				got++
			}
		}
		if got != want {
			t.Fatalf("deliveries=%d want=%d chat=%+v", got, want, page)
		}
	}
	check(0)
	f.approve(t, ask)
	check(1)
}
