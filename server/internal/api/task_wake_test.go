package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestLCTaskWakeSession(t *testing.T) {
	t.Setenv("MINDFS_TASK_DB_DIR", t.TempDir())
	app, root, m := newWindowTestApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	counter := filepath.Join(t.TempDir(), "prompts")
	t.Setenv("MINDFS_TEST_DELIVERY_COUNTER", counter)
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "delivery-test", Command: binary, Protocol: agent.ProtocolACP, Args: []string{"-test.run=^TestDeliveryACPHelper$", "--", counter}}}})
	defer app.Agents.CloseAll()
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "local"}, "acct")
	app.Kanban = kanban.NewService(app)
	chat, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "delivery-test", Name: "Control"})
	if err != nil {
		t.Fatal(err)
	}
	id := agentgw.CallerIdentity{Role: agentgw.RoleChat, UserID: "acct", SessionKey: chat.Key, RootID: root}
	h := &HTTPHandler{AppContext: app}
	// Install the update signal, but drive RunTaskWakes explicitly below.
	app.taskWakeChanges = make(chan struct{}, 1)
	req := httptest.NewRequest("POST", "/api/tasks", strings.NewReader(`{"root_id":"`+root+`","wake":{"session_key":"wrong"}}`))
	req = req.WithContext(context.WithValue(ctx, sessionCallerKey{}, id))
	rec := httptest.NewRecorder()
	h.handleKanbanTaskCreate(rec, req)
	var d kanban.TaskDetail
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil || d.Task.ID == "" {
		t.Fatal(rec.Body.String())
	}
	var receipt struct {
		Wake string `json:"wake_subscription"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || receipt.Wake != "waiting" {
		t.Fatalf("missing create receipt: %v %q", err, receipt.Wake)
	}
	for _, who := range []string{chat.Key, "different-chat"} {
		caller := id
		caller.SessionKey = who
		query := httptest.NewRequest("GET", "/local/api/agent/tasks/"+d.Task.ID, nil)
		query = query.WithContext(context.WithValue(ctx, sessionCallerKey{}, caller))
		out := httptest.NewRecorder()
		h.serveLocalAgentTaskDetail(out, query, caller, "", true, d.Task.ID)
		receipt.Wake = ""
		if err := json.Unmarshal(out.Body.Bytes(), &receipt); err != nil || out.Code != 200 || (receipt.Wake == "waiting") != (who == chat.Key) {
			t.Fatalf("read receipt %q: %v %s", who, err, out.Body.String())
		}
	}
	if _, err := app.Kanban.UpdateTaskLastError(ctx, root, d.Task.ID, "nonpublic text"); err != nil {
		t.Fatal(err)
	}
	hub := app.GetSessionStreamHub()
	hub.SetPendingReply(root, chat.Key, "Control")
	got := make(chan kanban.TaskWakeBatch, 1)
	loop, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.Kanban.RunTaskWakes(loop, "acct", nil, func(_ context.Context, b kanban.TaskWakeBatch) (kanban.TaskWakeResult, error) {
			got <- b
			return kanban.TaskWakeBusy, nil
		})
	}()
	var b kanban.TaskWakeBatch
	select {
	case b = <-got:
		stop()
		<-done
	case <-ctx.Done():
		t.Fatal("no automatic subscription")
	}
	if b.SessionKey != chat.Key || len(b.Events) != 1 || b.Events[0].TaskID != d.Task.ID {
		t.Fatalf("wrong target %+v", b)
	}
	check := func(want kanban.TaskWakeResult) {
		t.Helper()
		if result, err := app.deliverTaskWake(ctx, b); err != nil || result != want {
			t.Fatalf("delivery %v want %v error %v", result, want, err)
		}
	}
	check(kanban.TaskWakeBusy)
	if hub.HasQueuedSessionMessage(chat.Key) {
		t.Fatal("wake entered user queue")
	}
	hub.ClearSessionPending(chat.Key, "")
	app.taskWakeChanges = make(chan struct{}, 1)
	check(kanban.TaskWakeSubmitted)
	outcome, ok := hub.WaitTurn(ctx, root, b.SessionKey, b.RequestID, 10*time.Second)
	if !ok || outcome.Status != TurnWaitCompleted {
		t.Fatalf("turn: %+v", outcome)
	}
	select {
	case <-app.taskWakeChanges:
	case <-ctx.Done():
		t.Fatal("wake turn did not settle")
	}
	check(kanban.TaskWakeDelivered)
	data, err := os.ReadFile(counter)
	if err != nil || string(data) != "1" {
		t.Fatalf("prompts %q %v", data, err)
	}
	current, err := m.Get(ctx, chat.Key, 0)
	if err != nil || len(current.Exchanges) == 0 || current.Exchanges[0].Sender == nil || current.Exchanges[0].Sender.FromRole != "task_event" {
		t.Fatalf("missing event provenance %v", err)
	}
	if _, err := m.SetArchived(ctx, chat.Key, true); err != nil {
		t.Fatal(err)
	}
	b.RequestID = "ambiguous"
	if _, err := m.ClaimDelivery(ctx, b.SessionKey, uiDeliveryID(b.RequestID)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.deliverTaskWake(ctx, b); err != session.ErrDeliveryOutcomeUnknown {
		t.Fatalf("ambiguous replay: %v", err)
	}
	b.RequestID = "new"
	check(kanban.TaskWakeClosed)
}

func TestLCTaskWakeIdentity(t *testing.T) {
	for _, id := range []agentgw.CallerIdentity{
		{}, {Role: agentgw.RoleWorker, UserID: "u", RootID: "r", SessionKey: "worker", TaskID: "task"},
		{Role: agentgw.RoleChat, UserID: "u", RootID: "other", SessionKey: "other"},
		{Role: agentgw.RoleLocalCLI, UserID: "u", RootID: "r", SessionKey: "console"},
	} {
		req := httptest.NewRequest("POST", "/api/tasks", nil)
		req = req.WithContext(context.WithValue(req.Context(), sessionCallerKey{}, id))
		if target := taskWakeTarget(req, "r"); target.SessionKey != "" {
			t.Fatalf("unexpected binding %+v", target)
		}
	}
}

func TestLCTaskWakeGateway(t *testing.T) {
	f := newGovernanceFixture(t)
	app := f.handler.AppContext
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "u1")
	app.taskWakeChanges = make(chan struct{}, 1)
	id := agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: f.root.ID, SessionKey: "origin", Role: agentgw.RoleChat}
	req := httptest.NewRequest("POST", "/local/api/agent/tasks", strings.NewReader(`{"name":"isolated"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(t.Context(), sessionCallerKey{}, id))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != 200 || decodeGovernanceBody(t, rec)["wake_subscription"] != "waiting" {
		t.Fatalf("gateway %d %s", rec.Code, rec.Body.String())
	}
}
