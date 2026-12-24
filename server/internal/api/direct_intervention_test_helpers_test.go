package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

type lcAPICanceller struct {
	mu    sync.Mutex
	calls []kanban.RunflowNode
}

func (c *lcAPICanceller) CancelWorkflowNode(_ context.Context, nr kanban.RunflowNode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, nr)
	return nil
}

func (c *lcAPICanceller) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

type lcDirectAPIFixture struct {
	app        *AppContext
	svc        *kanban.Service
	store      *kanban.TaskStore
	manager    *session.Manager
	root       fs.RootInfo
	taskID     string
	sess       *session.Session
	sessionKey string
	node       kanban.RunflowNode
	router     *chi.Mux
	canceller  *lcAPICanceller
}

func newLCDirectAPIFixture(t *testing.T, taskStatus string, withNode bool) *lcDirectAPIFixture {
	t.Helper()
	ctx := context.Background()
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := mkdirAllForSessionNaming(projectPath); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	app := &AppContext{Dirs: registry, Prober: testProberWithAgents("claude")}
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	app.Kanban = kanban.NewService(app)
	svc, err := app.GetKanbanService()
	if err != nil {
		t.Fatalf("GetKanbanService: %v", err)
	}
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	t.Cleanup(func() {
		if _, err := app.RemoveRoot(root.RootPath); err != nil {
			t.Logf("remove test root %s: %v", root.ID, err)
		}
	})
	taskID := "task-di-api"
	if _, err := store.CreateTask(ctx, kanban.Task{
		ID: taskID, RootID: root.ID, TaskNumber: 1, Name: "直接干预 API", Status: taskStatus,
	}, kanban.TaskEvent{ID: "ev-" + taskID, TaskID: taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	created, err := (&usecase.Service{Registry: app}).CreateSession(ctx, usecase.CreateSessionInput{
		RootID: root.ID,
		Input:  session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "worker", TaskID: taskID},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, created.Key); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	f := &lcDirectAPIFixture{
		app: app, svc: svc, store: store, manager: manager, root: root, taskID: taskID,
		sess: created, sessionKey: created.Key, canceller: &lcAPICanceller{},
	}
	svc.SetWorkflowNodeCanceller(f.canceller)
	if withNode {
		f.node = f.bindRunningNode(t, created.Key)
	}
	h := &HTTPHandler{AppContext: app}
	f.router = chi.NewRouter()
	f.router.Post("/api/sessions/{key}/messages", h.handleSessionUserMessage)
	return f
}

func (f *lcDirectAPIFixture) bindRunningNode(t *testing.T, sessionKey string) kanban.RunflowNode {
	t.Helper()
	ctx := context.Background()
	graph := kanban.WorkflowDefinition{
		Defaults: &kanban.WorkflowDefaults{Model: "sonnet"},
		Nodes:    []kanban.WorkflowNode{{ID: "node-1", Name: "执行", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "执行"}}},
	}
	run := &kanban.Runflow{ID: "run-di-api", TaskID: f.taskID, Revision: 1, Graph: graph}
	if err := f.store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	claimed, won, err := f.store.ClaimRunflowNode(ctx, kanban.RunflowNode{
		ID: "nr-di-api", RunID: run.ID, NodeID: "node-1", Status: kanban.RunflowNodePending,
	})
	if err != nil || !won {
		t.Fatalf("ClaimRunflowNode won=%v err=%v", won, err)
	}
	if err := f.store.BeginRunflowNode(ctx, claimed, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	if err := f.store.BindWorkflowNodeSession(ctx, claimed, sessionKey); err != nil {
		t.Fatalf("BindWorkflowNodeSession: %v", err)
	}
	node, err := f.store.RunflowNodeByKey(ctx, run.ID, "node-1", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	return node
}

func (f *lcDirectAPIFixture) postMessage(key, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/"+key+"/messages", strings.NewReader(body))
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *lcDirectAPIFixture) waitTurn(t *testing.T, requestID string) {
	t.Helper()
	if _, ok := f.app.GetSessionStreamHub().WaitTurn(context.Background(), f.root.ID, f.sessionKey, requestID, 3*time.Second); !ok {
		t.Fatalf("turn %s was not registered", requestID)
	}
}

func (f *lcDirectAPIFixture) interventions(t *testing.T) []kanban.DirectIntervention {
	t.Helper()
	list, err := f.store.ProjectInterventions().List(context.Background(), f.root.ID, f.taskID)
	if err != nil {
		t.Fatalf("List direct interventions: %v", err)
	}
	return list
}

func lcSessionMessageBody(rootID, message string, extra map[string]string) string {
	parts := []string{
		`"root_id":"` + rootID + `"`,
		`"message":"` + strings.ReplaceAll(message, `"`, `\"`) + `"`,
	}
	for k, v := range extra {
		parts = append(parts, `"`+k+`":"`+v+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}
