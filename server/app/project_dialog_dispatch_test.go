package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/mindfs"
)

type workspaceDispatchAgent struct {
	turns     chan error
	immediate bool
	task      string
}

func (*workspaceDispatchAgent) CloseRouterSession(context.Context, string, string) error { return nil }
func (a *workspaceDispatchAgent) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	if turn, ok := mindfs.ProjectContextTurnFromContext(ctx); ok && turn.RuntimeSessionKey() != turn.SessionKey {
		return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "后台事件已核对"}, nil
	}
	a.turns <- a.check(ctx, req)
	return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "已处理"}, nil
}

func (a *workspaceDispatchAgent) check(ctx context.Context, req mindfs.RouterAgentRequest) error {
	tools := map[string]mindfs.RouterToolSpec{}
	for _, tool := range req.Tools {
		tools[tool.Name] = tool
	}
	if a.task != "" {
		if a.immediate {
			if tools["project_create_task"].Handler == nil || !strings.Contains(req.Prompt, "verify first dispatch") {
				return fmt.Errorf("queued proposal repeated an immediate dispatch: %s", req.Prompt)
			}
			return nil
		}
		for _, key := range []string{"router_start_runflow", "project_record_acceptance", "project_request_repair", "project_complete_task", "project_archive_task"} {
			if tools[key].Handler == nil {
				return fmt.Errorf("missing %s", key)
			}
		}
		if tools["project_create_task"].Handler == nil || !strings.Contains(req.Prompt, a.task) || !strings.Contains(req.Prompt, "implement from workspace") {
			return fmt.Errorf("invalid proposal turn: %s", req.Prompt)
		}
		body, err := tools["router_start_runflow"].Handler(ctx, []byte(fmt.Sprintf(`{"action_seq":0,"task_id":%q,"graph":{"nodes":[{"id":"notify","kind":"notify","params":{"message":"example"}}]}}`, a.task)))
		if err != nil || !strings.Contains(body, `"started":true`) {
			return fmt.Errorf("proposal: %s %v", body, err)
		}
		return nil
	}
	for _, key := range []string{"project_find_files", "project_tasks", "project_create_task"} {
		if tools[key].Handler == nil {
			return fmt.Errorf("missing %s", key)
		}
	}
	if tools["router_start_runflow"].Handler == nil {
		return fmt.Errorf("missing start tool in empty project")
	}
	if _, err := tools["router_start_runflow"].Handler(ctx, []byte(`{"task_id":"old-unrelated","graph":{"nodes":[{"id":"notify","kind":"notify","params":{"message":"invalid"}}]}}`)); err == nil {
		return fmt.Errorf("empty project accepted a foreign task")
	}
	paths, err := tools["project_find_files"].Handler(ctx, []byte(`{"query":"AgentSelect"}`))
	if err != nil || !strings.Contains(paths, "src/AgentSelect.tsx") || strings.Contains(paths, "secret") || strings.Contains(paths, ".mindfs") {
		return fmt.Errorf("paths: %s %v", paths, err)
	}
	if _, err := tools["project_find_files"].Handler(ctx, []byte(`{"path":"../"}`)); err == nil {
		return fmt.Errorf("cross root path accepted")
	}
	cards, err := tools["project_tasks"].Handler(ctx, []byte(`{"task_number":294}`))
	if err != nil || !strings.Contains(cards, "success") || strings.Contains(cards, `"archived_at":""`) || !strings.Contains(cards, "archived_at") || strings.Contains(cards, "unrelated") {
		return fmt.Errorf("tasks: %s %v", cards, err)
	}
	create := tools["project_create_task"].Handler
	if _, err := create(ctx, []byte(`{"name":"unrelated","root":"other"}`)); err == nil {
		return fmt.Errorf("cross root field accepted")
	}
	input := []byte(`{"name":"agent selection"}`)
	body, err := create(ctx, input)
	var out struct {
		ID    string `json:"task_id"`
		State string `json:"state"`
	}
	if err != nil || json.Unmarshal([]byte(body), &out) != nil || out.ID == "" || out.State != "proposal_queued" {
		return fmt.Errorf("create: %s %v", body, err)
	}
	a.task = out.ID
	caps, err := tools["router_capabilities"].Handler(ctx, []byte(fmt.Sprintf(`{"task":%q,"name":"router_start_runflow"}`, a.task)))
	if err != nil || !strings.Contains(caps, `"available_for_task":true`) || !strings.Contains(caps, `"available":true`) {
		return fmt.Errorf("same-turn capabilities: %s %v", caps, err)
	}
	cards, err = tools["project_tasks"].Handler(ctx, []byte(fmt.Sprintf(`{"task":%q}`, a.task)))
	if err != nil || !strings.Contains(cards, `"proposal_receipt":"received"`) || !strings.Contains(cards, `"next_action":"router_capabilities"`) {
		return fmt.Errorf("queued proposal: %s %v", cards, err)
	}
	again, err := create(ctx, input)
	if err != nil || again != body {
		return fmt.Errorf("replay: %s %v", again, err)
	}
	if _, err := create(ctx, []byte(`{"name":"other"}`)); err == nil {
		return fmt.Errorf("changed input accepted")
	}
	if a.immediate {
		payload := []byte(fmt.Sprintf(`{"task":%q,"graph":{"nodes":[{"id":"notify","kind":"notify","params":{"message":"example"}}]}}`, a.task))
		started, err := tools["router_start_runflow"].Handler(ctx, payload)
		if err != nil || !strings.Contains(started, `"started":true`) {
			return fmt.Errorf("same-turn start: %s %v", started, err)
		}
	}
	return nil
}

func TestProjectDialogDispatch(t *testing.T) {
	t.Run("immediate", func(t *testing.T) { checkProjectDialogDispatch(t, true) })
	t.Run("fallback", func(t *testing.T) { checkProjectDialogDispatch(t, false) })
}
func checkProjectDialogDispatch(t *testing.T, immediate bool) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	mgr.SetNodeIdentity(lcGrantNodeID, "controller-display")
	wireApprovalLedger(ws, mgr.NewHTTPHandler(ws, "test"))
	dir := t.TempDir()
	root, err := ws.Dirs.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(dir, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"src/AgentSelect.tsx", "src/secret-AgentSelect.txt"} {
		if err = os.WriteFile(filepath.Join(dir, p), []byte("body"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := ws.Kanban.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{root.ID, "unrelated"} {
		_, err = store.CreateTask(ctx, mindfs.Task{ID: "old-" + id, Name: id, TaskNumber: 294, Status: mindfs.StatusSuccess, RootID: id}, mindfs.TaskEvent{ID: "evt-" + id, TaskID: "old-" + id, Type: "created", CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.SetTaskArchived(ctx, "old-"+root.ID, true); err != nil {
		t.Fatal(err)
	}
	a := &workspaceDispatchAgent{immediate: immediate, turns: make(chan error, 3)}
	ws.Kanban.SetRouterAgent(a)
	// Stop the dispatcher and join its workflow before TempDir removes the root.
	t.Cleanup(func() {
		ws.Kanban.StopProjectDialogSupervisor()
		if a.task == "" {
			return
		}
		idle, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if err := ws.Kanban.WaitRunflowIdle(idle, root.ID, a.task); err != nil {
			t.Errorf("wait for dispatch workflow: %v", err)
		}
	})
	workspace := ws.ProjectPilotControl.Workspace
	v, err := workspace(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Enabled || !v.Active {
		t.Fatal("project unavailable without an explicit grant")
	}
	message, _, err := ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: v.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: "workspace-test", Body: "implement from workspace"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-a.turns:
			if err != nil {
				t.Fatal(err)
			}
			if immediate && i == 0 {
				_, _, err = ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: v.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: "workspace-check", Body: "verify first dispatch"})
				if err != nil {
					t.Fatal(err)
				}
			}
		case <-time.After(12 * time.Second):
			t.Fatalf("turn %d missing", i)
		}
	}
	v, err = workspace(ctx, root.ID)
	if err != nil || len(v.ManagedTasks) != 1 || v.ManagedTasks[0].TaskID != a.task {
		t.Fatalf("managed tasks: %+v %v", v.ManagedTasks, err)
	}
	rows, err := store.ListTasks(ctx, mindfs.ListTasksOptions{ExcludeArchived: true})
	if err != nil || len(rows) != 1 || rows[0].ID != a.task || rows[0].RunflowID == "" || !rows[0].ProjectManaged {
		t.Fatalf("unexpected dispatch %+v %v", rows, err)
	}
	runs, err := store.ListRunflowsForTask(ctx, a.task)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected one run; got %d, %v", len(runs), err)
	}
	if immediate {
		return
	}
	intakeCtx := mindfs.WithProjectTaskSplit(ctx, mindfs.ProjectTaskSplit{MessageID: message.ID, Sequence: 1, Goal: "another task"})
	second, err := ws.ProjectPilotControl.DialogTaskIntake(ws)(intakeCtx, v.Main, "another task", message.Body, func() error { return nil })
	if err != nil || second == "" || second == a.task {
		t.Fatalf("second intake: %q %v", second, err)
	}
	pre, err := ws.Kanban.ProjectTaskRoute(ctx, root.ID, second)
	if err != nil || !pre.Eligible {
		t.Fatalf("second pilot: %+v %v", pre, err)
	}
	rows, err = store.ListTasks(ctx, mindfs.ListTasksOptions{ExcludeArchived: true})
	if err != nil || len(rows) != 2 {
		t.Fatalf("task count: %+v %v", rows, err)
	}
}
