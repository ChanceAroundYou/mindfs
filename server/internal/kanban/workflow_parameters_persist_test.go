package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

func hasParamValue(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// insertWorkflowTestActivity 写一条测试活动，返回可直接传给 persistWorkflowRun 的
// agent 活动行。用非 user 类型，避免干扰 previous_input 的取值。
func insertWorkflowTestActivity(t *testing.T, f *activityServiceFixture, id string) *TaskActivity {
	t.Helper()
	act := &TaskActivity{
		ID:        id,
		TaskID:    "task-1",
		RootID:    f.root.ID,
		Type:      ActivityTypeSystemEvent,
		Author:    RoleAgent,
		Role:      RoleAgent,
		Body:      "节点开始",
		CreatedAt: time.Now().UTC(),
	}
	if err := NewActivityStore(f.tasks.db).Insert(context.Background(), act); err != nil {
		t.Fatalf("insert activity %s: %v", id, err)
	}
	return act
}

// Run 创建点必须在落库前 fail closed：版本声明了 input 参数，但当前任务没有用户
// 输入，空覆盖会清掉保存的默认值，此时不允许把 {param.input} 带进执行期。
func TestPersistWorkflowRunRejectsUnresolvedDeclaredParameter(t *testing.T) {
	f := setupActivityService(t)
	ctx := context.Background()
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	agentAct := insertWorkflowTestActivity(t, f, "act-run-unresolved")
	version := WorkflowVersion{
		Version: "wf-unresolved:v1",
		Graph: wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": "需求：{param.input}",
		})),
		Parameters: []WorkflowParameter{{Name: "input", Kind: WorkflowParameterKindInput, Value: "保存时的旧需求"}},
	}
	_, err = f.service.persistWorkflowRun(ctx, task, version, "", agentAct, "")
	if err == nil {
		t.Fatal("persistWorkflowRun should reject unresolved declared parameter")
	}
	if !strings.Contains(err.Error(), "unresolved workflow parameter") || !strings.Contains(err.Error(), "{param.input}") {
		t.Fatalf("error = %v, want unresolved workflow parameter {param.input}", err)
	}
}

// 版本未声明任何参数时也要校验：图里引用了参数表里没有的占位符，必须在 Run 创建
// 前拒绝，而不是把字面量带进执行期。
func TestPersistWorkflowRunRejectsPlaceholderWithoutDeclaredParameters(t *testing.T) {
	f := setupActivityService(t)
	ctx := context.Background()
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	agentAct := insertWorkflowTestActivity(t, f, "act-run-nodecl")
	version := WorkflowVersion{
		Version: "wf-nodecl:v1",
		Graph: wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": " token={param.secret_token}",
		})),
	}
	_, err = f.service.persistWorkflowRun(ctx, task, version, "", agentAct, "")
	if err == nil {
		t.Fatal("persistWorkflowRun should reject placeholder without declared parameters")
	}
	if !strings.Contains(err.Error(), "unresolved workflow parameter") || !strings.Contains(err.Error(), "{param.secret_token}") {
		t.Fatalf("error = %v, want unresolved {param.secret_token}", err)
	}
}

// 当前任务没有 worktree 时，worktree_path 回到项目根，绝不沿用保存时的默认
// worktree，也不允许把它留成未绑定占位符。
func TestPersistWorkflowRunFallsBackWorktreePathToProjectRoot(t *testing.T) {
	f := setupActivityService(t)
	ctx := context.Background()
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if strings.TrimSpace(task.WorktreePath) != "" {
		t.Fatalf("fixture worktree path = %q, want empty", task.WorktreePath)
	}
	agentAct := insertWorkflowTestActivity(t, f, "act-run-worktree")
	version := WorkflowVersion{
		Version: "wf-worktree:v1",
		Graph: wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": "root={param.worktree_path}",
		})),
		Parameters: []WorkflowParameter{{Name: "worktree_path", Kind: WorkflowParameterKindPath, Value: "保存时的旧worktree"}},
	}
	run, err := f.service.persistWorkflowRun(ctx, task, version, "", agentAct, "")
	if err != nil {
		t.Fatalf("persistWorkflowRun: %v", err)
	}
	prompt, _ := run.Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, f.root.RootPath) {
		t.Fatalf("prompt %q should fall back to project root %q", prompt, f.root.RootPath)
	}
	if strings.Contains(prompt, "保存时的旧worktree") {
		t.Fatalf("prompt %q leaked saved worktree default", prompt)
	}
}

// 触发留言 body 为空时，input 回落到任务最近一条用户输入（与迁移路径一致）；
// 仍为空才让校验报错。
func TestPersistWorkflowRunFallsBackInputToPreviousUserInput(t *testing.T) {
	f := setupActivityService(t)
	ctx := context.Background()
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if err := NewActivityStore(f.tasks.db).Insert(ctx, &TaskActivity{
		ID:        "act-user-input",
		TaskID:    task.ID,
		RootID:    f.root.ID,
		Type:      ActivityTypeUserMessage,
		Author:    RoleUser,
		Role:      RoleUser,
		Body:      "任务第一条需求",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("insert user input: %v", err)
	}
	agentAct := insertWorkflowTestActivity(t, f, "act-run-input")
	version := WorkflowVersion{
		Version: "wf-input:v1",
		Graph: wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": "需求：{param.input}",
		})),
		Parameters: []WorkflowParameter{{Name: "input", Kind: WorkflowParameterKindInput, Value: "保存时的旧需求"}},
	}
	run, err := f.service.persistWorkflowRun(ctx, task, version, "", agentAct, "")
	if err != nil {
		t.Fatalf("persistWorkflowRun: %v", err)
	}
	prompt, _ := run.Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "任务第一条需求") {
		t.Fatalf("prompt %q should fall back to previous user input", prompt)
	}
	if strings.Contains(prompt, "保存时的旧需求") {
		t.Fatalf("prompt %q leaked saved input default", prompt)
	}
}

// 保存 Workflow 时只参数化固定四槽位（项目根、任务 worktree、Run 分支、最近
// 用户输入）加文件与环境；逐节点 worktree 路径/分支与任务首条输入是执行期
// 临时产物，不再变成 path_N / branch_N / input_N。
func TestExtractWorkflowParametersSkipsPerNodeWorktreePathsAndInitialInput(t *testing.T) {
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "root /srv/root task /srv/task-wt node /srv/node-wt checkout main taskbranch feature/task nodebranch feature/node input 最近需求正文 initial 初始需求正文",
	}))
	sources := workflowParameterSources{
		ProjectPath:  "/srv/root",
		WorktreePath: "/srv/task-wt",
		Branch:       "main",
		Input:        "最近需求正文",
	}
	got, params := ExtractWorkflowParameters(graph, sources)
	prompt, _ := got.Nodes[0].Params["prompt"].(string)

	for _, name := range []string{"path_3", "branch_2", "branch_3", "input_2"} {
		if paramByName(params, name) != nil {
			t.Fatalf("unexpected per-node parameter %q in %v", name, params)
		}
	}
	for _, literal := range []string{"{param.project_path}", "{param.worktree_path}", "{param.branch}", "{param.input}"} {
		if !strings.Contains(prompt, literal) {
			t.Fatalf("prompt %q should parameterize %s", prompt, literal)
		}
	}
	for _, literal := range []string{"/srv/node-wt", "feature/task", "feature/node", "初始需求正文"} {
		if !strings.Contains(prompt, literal) {
			t.Fatalf("prompt %q should keep per-node literal %q verbatim", prompt, literal)
		}
	}

	// 项目根为空但任务 worktree 非空时，worktree 不能因为字段缺失被顶替成
	// project_path：抽取结果只应出现 worktree_path。
	gapped := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "wt /srv/task-wt",
	}))
	_, gappedParams := ExtractWorkflowParameters(gapped, workflowParameterSources{WorktreePath: "/srv/task-wt"})
	if paramByName(gappedParams, "project_path") != nil {
		t.Fatalf("empty project root must not shift worktree into project_path: %v", gappedParams)
	}
	if paramByName(gappedParams, "worktree_path") == nil {
		t.Fatalf("worktree_path should still be parameterized: %v", gappedParams)
	}
}

// sourcesForSave 不能把空项目根去重掉、再让任务 worktree 顶替成 project_path。
// 这条直接走保存路径的汇总函数，复现「root 为空、只有 worktree」的形状。
func TestExtractWorkflowParametersRootEmptyKeepsWorktreeNamed(t *testing.T) {
	f := setupActivityService(t)
	ctx := context.Background()
	task, err := f.tasks.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	task.WorktreePath = "/srv/task-wt"
	// 直接清空 root 路径，模拟项目根尚未解析出来的节点。
	f.tasks.root.RootPath = ""
	run := &WorkflowRun{ID: "run-root-empty", TaskID: task.ID, IntegrationBranch: ""}
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "wt /srv/task-wt",
	}))
	sources := f.service.workflowParameterSourcesForSave(ctx, task, run, graph)
	got, params := ExtractWorkflowParameters(graph, sources)
	prompt, _ := got.Nodes[0].Params["prompt"].(string)
	if paramByName(params, "project_path") != nil {
		t.Fatalf("empty project root must not become project_path: %v (prompt %q)", params, prompt)
	}
	if paramByName(params, "worktree_path") == nil || !strings.Contains(prompt, "{param.worktree_path}") {
		t.Fatalf("worktree should be parameterized as worktree_path: %v (prompt %q)", params, prompt)
	}
}
