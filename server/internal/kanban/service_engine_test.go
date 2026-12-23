package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// newMigratableService 造一个带 workflow 控制面库的 Service + 一个空白任务。
// 任务没有阶段，迁移只能按显式发布的 workflow version 建 Run。
func newMigratableService(t *testing.T) (*Service, string, Task) {
	t.Helper()
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	svc.Workflows = NewWorkflowStoreAt(t.TempDir())
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID,
		Name:   "migrate me",
		Input:  "", // empty to avoid triggering background activity goroutine
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return svc, root.ID, detail.Task
}

func publishTestVersion(t *testing.T, svc *Service, graph WorkflowDefinition) string {
	t.Helper()
	ctx := context.Background()
	draft, err := svc.Workflows.CreateDraft(ctx, "wf-migrate", "", "tester", graph)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	ver, err := svc.Workflows.PublishDraft(ctx, "wf-migrate", draft.ResolvedRevision(), "tester")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	return ver.Version
}

func TestMigrateTaskToRunflowBindsPublishedVersion(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			wfNode("gate", NodeKindHumanGate),
			wfNode("build", NodeKindAgent),
		},
		Edges: []WorkflowEdge{{From: "gate", To: "build"}},
	}
	versionID := publishTestVersion(t, svc, graph)

	run, engine, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, versionID, "tester")
	if err != nil {
		t.Fatalf("MigrateTaskToRunflow: %v", err)
	}
	if engine.Engine != EngineWorkflow || engine.RunflowID != run.ID {
		t.Fatalf("engine=%+v, want workflow/%s", engine, run.ID)
	}
	if run.TaskID != task.ID {
		t.Fatalf("run task=%s, want %s", run.TaskID, task.ID)
	}
	if run.Version != versionID {
		t.Fatalf("run version=%q, want published %q", run.Version, versionID)
	}
	if len(run.Graph.Nodes) != 2 || len(run.Graph.Edges) != 1 {
		t.Fatalf("graph nodes/edges = %d/%d, want inline snapshot of published version",
			len(run.Graph.Nodes), len(run.Graph.Edges))
	}
	if run.Graph.Nodes[0].ID != "gate" || run.Graph.Nodes[1].ID != "build" {
		t.Fatalf("graph = %+v, want published node ids", run.Graph.Nodes)
	}
	if run.Graph.RootID != task.RootID {
		t.Fatalf("graph root=%q, want %q", run.Graph.RootID, task.RootID)
	}
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := store.RunflowForTask(ctx, task.ID)
	if err != nil || persisted.ID != run.ID {
		t.Fatalf("task-node run=%+v err=%v, want persisted run %q", persisted, err, run.ID)
	}
}

func TestMigrateTaskToRunflowRequiresVersion(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	if _, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, "", "tester"); err == nil {
		t.Fatal("迁移必须指定 workflow version：任务已无阶段可推导图")
	}
}

// 迁移后引擎绑定必须让位：再次迁移幂等拒绝，且不改任何状态。
func TestMigrateTaskToRunflowRejectsSecondMigration(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	versionID := publishTestVersion(t, svc, wfDef(wfNode("build", NodeKindAgent)))
	if _, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, versionID, "tester"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// 迁移会异步启动 driver，任务状态在 MigrateTaskToRunflow 返回后才推进；
	// 不先等它停稳，before 可能读到 pending 而 after 已是 running。
	if err := svc.WaitRunflowIdle(ctx, rootID, task.ID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	before, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if _, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, versionID, "tester"); !errors.Is(err, ErrTaskAlreadyWorkflow) {
		t.Fatalf("second migrate err=%v, want ErrTaskAlreadyWorkflow", err)
	}
	after, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if after.Status != before.Status {
		t.Fatalf("重复迁移改了状态：before=%s after=%s", before.Status, after.Status)
	}
}

func TestMigrateTaskToRunflowRejectsTerminalTask(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	versionID := publishTestVersion(t, svc, wfDef(wfNode("build", NodeKindAgent)))
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusSuccess, true); err != nil {
		t.Fatalf("set terminal: %v", err)
	}
	if _, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, versionID, "tester"); err == nil {
		t.Fatal("终态任务不该迁移出无人认领的 Run")
	}
}

// 迁移路径也要像普通 Run 一样绑定 {param.input}：用任务最近一条用户留言，
// 而不是版本里的保存时默认值。否则迁移出来的 Run 会带着别的需求文本。
func TestMigrateTaskToRunflowBindsTaskInput(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if err := NewActivityStore(store.db).Insert(ctx, &TaskActivity{
		ID:        "act-migrate-input",
		TaskID:    task.ID,
		RootID:    rootID,
		Type:      ActivityTypeUserMessage,
		Author:    "user",
		Role:      RoleUser,
		Body:      "迁移后的真实需求",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("insert user input: %v", err)
	}
	graph := wfDef(wfNodeWithParams("build", NodeKindAgent, map[string]any{
		"prompt": "需求：{param.input}",
	}))
	version, err := commitWorkflowPublish(ctx, svc.Workflows, WorkflowPublishRequest{
		WorkflowID: "wf-migrate-input",
		Name:       "迁移绑定输入",
		Scope:      WorkflowScopeProject,
		Graph:      graph,
		Parameters: []WorkflowParameter{{
			Name: "input", Kind: WorkflowParameterKindInput, Value: "保存时的旧需求",
		}},
	}, rootID, "tester")
	if err != nil {
		t.Fatalf("publish version: %v", err)
	}

	run, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, version.Version, "tester")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	prompt, _ := run.Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "迁移后的真实需求") {
		t.Fatalf("migrated prompt %q should bind the task input", prompt)
	}
	if strings.Contains(prompt, "保存时的旧需求") {
		t.Fatalf("migrated prompt %q leaked the saved input default", prompt)
	}
}

// 迁移也是 Run 创建点：版本声明的 input 参数在当前任务没有用户输入时没有可绑定
// 的值，必须在落库前拒绝，不能把 {param.input} 带进执行期。
func TestMigrateTaskToRunflowRejectsUnresolvedDeclaredParameter(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	graph := wfDef(wfNodeWithParams("build", NodeKindAgent, map[string]any{
		"prompt": "需求：{param.input}",
	}))
	version, err := commitWorkflowPublish(ctx, svc.Workflows, WorkflowPublishRequest{
		WorkflowID: "wf-migrate-unresolved",
		Name:       "迁移拒绝未绑定",
		Scope:      WorkflowScopeProject,
		Graph:      graph,
		Parameters: []WorkflowParameter{{Name: "input", Kind: WorkflowParameterKindInput, Value: "保存时的旧需求"}},
	}, rootID, "tester")
	if err != nil {
		t.Fatalf("publish version: %v", err)
	}
	_, _, err = svc.MigrateTaskToRunflow(ctx, rootID, task.ID, version.Version, "tester")
	if err == nil {
		t.Fatal("MigrateTaskToRunflow should reject unresolved declared parameter")
	}
	if !strings.Contains(err.Error(), "unresolved workflow parameter") || !strings.Contains(err.Error(), "{param.input}") {
		t.Fatalf("error = %v, want unresolved workflow parameter {param.input}", err)
	}
}

// 迁移路径的 worktree_path 同样回落到项目根，而不是保存时的旧 worktree。
func TestMigrateTaskToRunflowFallsBackWorktreePathToProjectRoot(t *testing.T) {
	ctx := context.Background()
	svc, rootID, task := newMigratableService(t)
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if strings.TrimSpace(task.WorktreePath) != "" {
		t.Fatalf("fixture worktree path = %q, want empty", task.WorktreePath)
	}
	graph := wfDef(wfNodeWithParams("build", NodeKindAgent, map[string]any{
		"prompt": "root={param.worktree_path}",
	}))
	version, err := commitWorkflowPublish(ctx, svc.Workflows, WorkflowPublishRequest{
		WorkflowID: "wf-migrate-worktree",
		Name:       "迁移回落到项目根",
		Scope:      WorkflowScopeProject,
		Graph:      graph,
		Parameters: []WorkflowParameter{{Name: "worktree_path", Kind: WorkflowParameterKindPath, Value: "保存时的旧worktree"}},
	}, rootID, "tester")
	if err != nil {
		t.Fatalf("publish version: %v", err)
	}
	run, _, err := svc.MigrateTaskToRunflow(ctx, rootID, task.ID, version.Version, "tester")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	prompt, _ := run.Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, store.root.RootPath) {
		t.Fatalf("prompt %q should fall back to project root %q", prompt, store.root.RootPath)
	}
	if strings.Contains(prompt, "保存时的旧worktree") {
		t.Fatalf("prompt %q leaked saved worktree default", prompt)
	}
}

func TestCanonicalWorkflowBinding(t *testing.T) {
	svc, root, task := newMigratableService(t)
	ctx := context.Background()
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []bool{false, true} {
		if old {
			if _, err := store.db.Exec(`INSERT INTO task_execution_engines(task_id,engine,runflow_id,updated_at) VALUES(?, 'legacy','','')`, task.ID); err != nil {
				t.Fatal(err)
			}
		}
		got, err := store.TaskEngine(ctx, task.ID)
		if err != nil || got.Engine != "conversation" {
			t.Errorf("old=%v: %+v %v", old, got, err)
		}
	}
}
