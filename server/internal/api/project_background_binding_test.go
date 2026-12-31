package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/mindfs"
)

func TestProjectBackgroundBindingStaleWriteHandoff(t *testing.T) {
	ctx := t.Context()
	f := newPendingAskAnswerFixture(t)
	ref := projectref.ProjectRef{ProjectID: "project_bg", RootID: f.root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	c, err := f.svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: f.root.ID, Ref: ref, ContextKey: mindfs.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	var invoked, checked bool
	f.svc.SetRouterAgent(projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		turn, ok := mindfs.ProjectContextTurnFromContext(ctx)
		if !ok {
			return mindfs.RouterAgentResult{}, errors.New("missing turn")
		}
		binding := &routerToolBindings{}
		specs, finish := binding.BeginTurn(turn.TurnID, []mindfs.RouterToolSpec{{Name: "project_record_acceptance", Handler: func(context.Context, json.RawMessage) (string, error) { invoked = true; return "", nil }}}, turn.ValidateToolCall)
		defer finish()
		rs := f.svc.RouterServiceForRoot(f.root.ID)
		user, err := rs.BeginProjectContextTurn(ctx, c, "foreground")
		if err != nil {
			return mindfs.RouterAgentResult{}, err
		}
		defer rs.FinishProjectContextTurn(ctx, user)
		if _, err = rs.CommitProjectContextAction(ctx, user, mindfs.ProjectContextAction{DecisionID: "decision1", Kind: "modify", PayloadJSON: `{"target":"changed"}`}); err != nil {
			return mindfs.RouterAgentResult{}, err
		}
		_, err = specs[0].Handler(ctx, []byte("{}"))
		checked = errors.Is(err, mindfs.ErrProjectContextAuthVersionStale)
		return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}))
	rs := f.svc.RouterServiceForRoot(f.root.ID)
	defer rs.Close()
	event, _, err := f.svc.PostProjectTaskEvent(ctx, c, mindfs.TaskWakeBatch{RootID: f.root.ID, RequestID: "stale-event", TaskWakeTarget: mindfs.TaskWakeTarget{UserID: "owner", SessionKey: "ordinary"}, Events: []mindfs.TaskWakeEvent{{TaskID: "task_a", Reason: "success"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, event, 0); err != nil || invoked || !checked {
		t.Fatalf("background write called=%t checked=%t err=%v", invoked, checked, err)
	}
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: f.root.ID, Ref: ref, Source: "workspace", Timeline: "project-main", Body: "进度", ClientMessageID: "status"})
	if err != nil {
		t.Fatal(err)
	}
	env, _, err := f.svc.ProjectDialogTurnPrompt(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	for _, bg := range env.Backgrounds {
		if bg.Ref == "deferred:"+event.ID && strings.Contains(bg.Body, "task_id=task_a") {
			return
		}
	}
	t.Fatal("binding rejection dropped event handoff")
}

func checkProjectEventTransport(t *testing.T, svc *mindfs.Service, c mindfs.ProjectContext, requests *atomic.Int32) {
	t.Helper()
	// Use actual SDK admission, tool binding, receive, execution and result
	// delivery. Event transport must never reopen the foreground session.
	for i := range 2 {
		requests.Store(0)

		event, created, err := svc.PostProjectTaskEvent(t.Context(), c, mindfs.TaskWakeBatch{
			RootID: c.RootID, RequestID: fmt.Sprintf("sdk-event-%d", i), TaskWakeTarget: mindfs.TaskWakeTarget{UserID: "owner", SessionKey: "ordinary"},
			Events: []mindfs.TaskWakeEvent{{TaskID: "task_a", Reason: "success"}},
		})
		if err != nil || !created {
			t.Fatalf("event: %v created=%t", err, created)
		}
		bg, err := svc.RunProjectDialogTurn(t.Context(), event, 20*time.Second)
		if err != nil || bg.Result.SessionKey == "" || bg.Result.SessionKey == c.SessionKey || bg.Result.FinalText != "received" || requests.Load() != 2 || bg.Session != nil {
			t.Fatalf("event transport: %v calls=%d result=%+v", err, requests.Load(), bg)
		}
	}
}

func seedObservedTask(t *testing.T, svc *mindfs.Service, root string) {
	t.Helper()
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	const id = "task_d83d19ce2859f201"
	if _, err = store.CreateTask(t.Context(), mindfs.Task{ID: id, RootID: root, TaskNumber: 295, Name: "archived-evidence", Status: mindfs.StatusSuccess}, mindfs.TaskEvent{ID: "created", TaskID: id, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SetTaskArchived(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
}
