package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestProjectBackgroundDoesNotBlockWorkspace(t *testing.T) {
	f := newLCTaskEventFixture(t, "proj_bg_foreground")
	c := f.ensureBinding(t, f.ref)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	batch := lcTaskEventBatch(f.root, "bg-1", TaskWakeEvent{TaskID: "task_a", Reason: "success"})
	evt, _, err := f.postEvent(t, ctx, c, batch)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan RouterAgentRequest, 1)
	release := make(chan struct{})
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(ctx context.Context, req RouterAgentRequest) {
			turn, _ := ProjectContextTurnFromContext(ctx)
			if turn.TurnID != "dialog:"+evt.ID {
				return
			}
			types.CountProjectRequest(ctx)
			types.CountProjectRequest(ctx)
			types.ObserveProjectEvent(ctx)
			started <- req
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	stop, done := lcStartServe(t, f.svc, f.rs, c)
	defer lcStopServe(t, stop, done)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: c.RootID, Ref: c.Ref, Source: "workspace", Timeline: "project-main", Body: "先暂停", ClientMessageID: "live-user"})
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool { return f.receipt(t, projectDialogInboxRequestID(msg.ID)).State == ProjectInboxProcessed })
	page, err := f.svc.WorkspaceChatPage(ctx, c, 0)
	if err != nil || !page.InternalTurn || page.ReplyPending || page.StopMessageID != "" {
		t.Fatalf("actual busy, no stoppable user: %+v %v", page, err)
	}
	close(release)
	waitForCondition(t, func() bool { return f.receipt(t, batch.RequestID).State == ProjectInboxProcessed })
	var rows []projectTurnUsage
	for _, id := range []string{evt.ID, msg.ID} {
		var raw string
		if err := f.store(t).db.QueryRowContext(ctx, `SELECT usage_json FROM project_turn_usage WHERE json_extract(usage_json,'$.turn_id')=?`, "dialog:"+id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var usage projectTurnUsage
		if err := json.Unmarshal([]byte(raw), &usage); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, usage)
	}
	if !rows[0].Background || rows[0].Requests == nil || *rows[0].Requests != 2 || rows[0].FirstEventMS == nil || rows[0].ToolMS == nil || rows[1].Background || rows[1].Requests != nil || rows[1].FirstEventMS != nil {
		t.Fatalf("mixed or invented metrics: %+v", rows)
	}
	rec, err := f.rs.store.ProjectContextSession(ctx, c.ProjectID, c.ContextKey)
	if err != nil || rec == nil || rec.TurnID != "dialog:"+msg.ID || rec.SessionKey != c.SessionKey {
		t.Fatalf("late event changed user runtime: %+v %v", rec, err)
	}
}

func TestProjectEventStaleWriteAndSingleStop(t *testing.T) {
	f := newLCTaskEventFixture(t, "proj_bg_stale")
	c := f.ensureBinding(t, f.ref)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	batch := lcTaskEventBatch(f.root, "bg-2", TaskWakeEvent{TaskID: "task_a", Reason: "success"})
	evt, _, err := f.postEvent(t, ctx, c, batch)
	if err != nil {
		t.Fatal(err)
	}
	eventStarted := make(chan *ProjectContextTurn, 1)
	userStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(ctx context.Context, req RouterAgentRequest) {
			turn, _ := ProjectContextTurnFromContext(ctx)
			if turn.TurnID != "dialog:"+evt.ID {
				userStarted <- struct{}{}
				<-ctx.Done()
				return
			}
			eventStarted <- turn
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	stop, done := lcStartServe(t, f.svc, f.rs, c)
	defer lcStopServe(t, stop, done)
	var event *ProjectContextTurn
	select {
	case event = <-eventStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	count := 0
	write := event.guardBackgroundWrites([]RouterToolSpec{{Name: "project_record_acceptance", Class: RouterToolWrite, Handler: func(context.Context, json.RawMessage) (string, error) { count++; return "", nil }}})[0].Handler
	if _, err = write(ctx, nil); err != nil || count != 1 {
		t.Fatalf("current event blocked %v", err)
	}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: c.RootID, Ref: c.Ref, Source: "workspace", Timeline: "project-main", Body: "暂停操作", ClientMessageID: "user-stop"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-userStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	page, err := f.svc.WorkspaceChatPage(ctx, c, 0)
	if err != nil || page.InternalTurn || page.StopMessageID != msg.ID || !page.ReplyPending {
		t.Fatalf("user stop target: %+v %v", page, err)
	}
	if _, err = write(ctx, nil); !errors.Is(err, ErrProjectContextAuthVersionStale) || count != 1 {
		t.Fatalf("stale event wrote count=%d err=%v", count, err)
	}
	if err = f.svc.StopProjectDialog(ctx, c, msg.ID); err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, func() bool { return f.svc.workspaceTurn(c) == nil })
	if f.svc.workspaceLane(c, true) != event {
		t.Fatal("user stop cancelled event")
	}
	close(release)
	waitForCondition(t, func() bool { return f.receipt(t, batch.RequestID).State == ProjectInboxProcessed })
}

func TestProjectBackgroundFailureIsolation(t *testing.T) {
	f := newLCTaskEventFixture(t, "proj_event_isolation")
	c := f.ensureBinding(t, f.ref)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	batch := lcTaskEventBatch(f.root, "wait-event", TaskWakeEvent{TaskID: "task_a", Reason: "success"})
	evt, _, err := f.postEvent(t, ctx, c, batch)
	must(t, err, "post")
	ready := make(chan struct{})
	release := make(chan struct{})
	f.agent.set(func(a *lcTaskEventAgent) {
		a.run = func(ctx context.Context, req RouterAgentRequest) {
			turn, _ := ProjectContextTurnFromContext(ctx)
			if turn.TurnID != "dialog:"+evt.ID {
				return
			}
			close(ready)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	stop, done := lcStartServe(t, f.svc, f.rs, c)
	defer lcStopServe(t, stop, done)
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	f.agent.set(func(a *lcTaskEventAgent) { a.fail = errors.New("user provider failed") })
	msg := f.postUser(t, "first", "检查任务")
	waitForCondition(t, func() bool {
		return f.receipt(t, projectDialogInboxRequestID(msg.ID)).State == ProjectInboxConsumed && f.svc.workspaceTurn(c) == nil
	})
	f.agent.set(func(a *lcTaskEventAgent) { a.fail = nil })
	second := f.postUser(t, "next", "继续核实")
	waitForCondition(t, func() bool {
		return f.receipt(t, projectDialogInboxRequestID(second.ID)).State == ProjectInboxProcessed
	})
	if f.svc.workspaceLane(c, true) == nil {
		t.Fatal("failed foreground cancelled the event")
	}
	close(release)
	waitForCondition(t, func() bool { return f.receipt(t, batch.RequestID).State == ProjectInboxProcessed })
	if f.agent.calls.Load() != 3 {
		t.Fatal("lost or replayed a turn")
	}
}

func TestProjectBackgroundUnresolvedAndTaskInstruction(t *testing.T) {
	f := newLCTaskEventFixture(t, "proj_input_ledger")
	c := f.ensureBinding(t, f.ref)
	ctx := t.Context()
	store := f.store(t)
	post := func(id, source, timeline, body string) ProjectDialogMessage {
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: c.RootID, Ref: c.Ref, Source: source, Timeline: timeline, Body: body, ClientMessageID: id})
		must(t, err, "user")
		return msg
	}
	first := post("pending", "workspace", "project-main", "先停止")
	id := projectDialogInboxRequestID(first.ID)
	must(t, f.svc.consumeProjectDialogReceipt(ctx, c, first, id, id), "consume")
	batch := lcTaskEventBatch(f.root, "bg-write", TaskWakeEvent{TaskID: "task_a", Reason: "success"})
	evt, _, err := f.postEvent(t, ctx, c, batch)
	must(t, err, "post")
	err = f.svc.consumeProjectDialogReceipt(ctx, c, evt, batch.RequestID, "dialog:"+evt.ID)
	must(t, err, "consume event")
	turn := &ProjectContextTurn{RootID: c.RootID, OwnerID: c.OwnerID, ProjectID: c.ProjectID, ContextKey: c.ContextKey, Ref: c.Ref, SessionKey: c.SessionKey, TurnID: "dialog:" + evt.ID, holder: f.rs, background: true}
	refresh := func() {
		_, _, seq, err := f.svc.projectDialogTurnPrompt(ctx, evt)
		must(t, err, "refresh")
		turn.userSequence = seq
	}
	refresh()
	check := func(task string, blocked bool) {
		t.Helper()
		err := turn.checkEventInput(ctx, store, task)
		if blocked && !errors.Is(err, ErrProjectContextAuthVersionStale) || !blocked && err != nil {
			t.Fatalf("task=%s blocked=%v error=%v", task, blocked, err)
		}
	}
	check("task_a", true)
	next := post("resume", "workspace", "project-main", "已核实，继续")
	env, _, err := f.svc.ProjectDialogTurnPrompt(ctx, next)
	must(t, err, "preview")
	found := false
	for _, bg := range env.Backgrounds {
		if bg.Ref == "deferred:"+evt.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("dropped deferred reconciliation")
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, next, 0)
	must(t, err, "resume")
	// The old event snapshot cannot gain authority merely because the
	// user request was answered while the event was running.
	check("task_a", true)
	refresh()
	check("task_a", false)
	instruction := post("change", "task:task_a", "task-instruction", "保留当前版本")
	check("task_a", true)
	check("task_b", false)
	_, err = f.svc.RunProjectDialogTurn(ctx, instruction, 0)
	must(t, err, "answer")
	check("task_a", true)
	refresh()
	if turn.userSequence != instruction.Sequence {
		t.Fatal("task instruction missing from event handoff")
	}
	check("task_a", false)
}
