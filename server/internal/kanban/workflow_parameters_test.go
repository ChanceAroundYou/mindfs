package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Task 11：成功 Run 保存普通 Workflow 时，paths / branch / files /
// environment / inputs 要被提取成参数，缺失值不能被误替换，原值也不能残留。
func TestExtractWorkflowParametersParameterizesKnownValues(t *testing.T) {
	input := "修复登录页"
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{
				ID:   "execute",
				Kind: NodeKindAgent,
				Params: map[string]any{
					"prompt": "在 /home/acme/project 的 feature/login 分支修复 src/login.go；" +
						"API_BASE=https://staging.example.com；需求：修复登录页",
					"env": map[string]any{"API_BASE": "https://staging.example.com"},
				},
			},
		},
	}
	sources := workflowParameterSources{
		ProjectPath: "/home/acme/project",
		Branch:      "feature/login",
		Files:       []string{"src/login.go"},
		Environment: map[string]string{"API_BASE": "https://staging.example.com"},
		Input:       input,
	}

	got, params := ExtractWorkflowParameters(graph, sources)
	if len(params) != 5 {
		t.Fatalf("parameters = %+v, want 5 (path/branch/file/environment/input)", params)
	}
	for _, kind := range []string{
		WorkflowParameterKindPath,
		WorkflowParameterKindBranch,
		WorkflowParameterKindFile,
		WorkflowParameterKindEnvironment,
		WorkflowParameterKindInput,
	} {
		if param := paramByKind(params, kind); param == nil {
			t.Fatalf("missing parameter kind %q in %+v", kind, params)
		}
	}

	prompt, _ := got.Nodes[0].Params["prompt"].(string)
	for _, placeholder := range []string{
		"{param.project_path}", "{param.branch}", "{param.file_1}",
		"{param.env_API_BASE}", "{param.input}",
	} {
		if !strings.Contains(prompt, placeholder) {
			t.Fatalf("prompt %q missing %s", prompt, placeholder)
		}
	}
	for _, concrete := range []string{"/home/acme/project", "feature/login", "src/login.go", "https://staging.example.com", input} {
		if strings.Contains(prompt, concrete) {
			t.Fatalf("prompt still contains concrete value %q: %q", concrete, prompt)
		}
	}

	// 提取必须是纯函数：来源图不能被原地改写。
	original, _ := graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(original, "/home/acme/project") {
		t.Fatalf("ExtractWorkflowParameters mutated the source graph: %q", original)
	}
}

// Task 11：agent 节点的结构字段 path / files 也承载具体项目路径与文件，保存成
// 普通 Workflow 时必须一起参数化；model 这类枚举/选择字段必须原样保留，不能被
// 当成可替换文本。重绑时项目根换成新值，model 仍保持原枚举。
func TestExtractWorkflowParametersParameterizesStructuralFilePath(t *testing.T) {
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{
				ID:   "execute",
				Kind: NodeKindAgent,
				Params: map[string]any{
					"path":  "/home/acme/project",
					"files": []any{"src/login.go"},
					"model": "sonnet",
				},
			},
		},
	}
	sources := workflowParameterSources{
		ProjectPath: "/home/acme/project",
		Files:       []string{"src/login.go"},
	}

	got, params := ExtractWorkflowParameters(graph, sources)
	node := got.Nodes[0].Params
	if path, _ := node["path"].(string); path != "{param.project_path}" {
		t.Fatalf("structural path = %q, want {param.project_path}", path)
	}
	files, _ := node["files"].([]any)
	if len(files) != 1 || files[0] != "{param.file_1}" {
		t.Fatalf("structural files = %#v, want [{param.file_1}]", files)
	}
	if model, _ := node["model"].(string); model != "sonnet" {
		t.Fatalf("model = %q, want untouched sonnet enum", model)
	}
	if param := paramByName(params, "project_path"); param == nil || param.Kind != WorkflowParameterKindPath {
		t.Fatalf("project_path parameter missing or wrong kind: %+v", params)
	}
	if param := paramByName(params, "file_1"); param == nil || param.Kind != WorkflowParameterKindFile {
		t.Fatalf("file_1 parameter missing or wrong kind: %+v", params)
	}

	// 分别重绑，确认 path 与 files 各自独立：任一侧覆盖不互相掩盖。
	byPath := BindWorkflowParameters(got, params, map[string]string{"project_path": "/new/root"})
	pathNode := byPath.Nodes[0].Params
	if path, _ := pathNode["path"].(string); path != "/new/root" {
		t.Fatalf("rebound path = %q, want /new/root", path)
	}
	if files, _ := pathNode["files"].([]any); len(files) != 1 || files[0] != "src/login.go" {
		t.Fatalf("files changed by project_path override: %#v, want default [src/login.go]", files)
	}
	if model, _ := pathNode["model"].(string); model != "sonnet" {
		t.Fatalf("rebound model = %q, want untouched sonnet enum", model)
	}

	byFile := BindWorkflowParameters(got, params, map[string]string{"file_1": "docs/new.go"})
	fileNode := byFile.Nodes[0].Params
	if files, _ := fileNode["files"].([]any); len(files) != 1 || files[0] != "docs/new.go" {
		t.Fatalf("rebound files = %#v, want [docs/new.go]", files)
	}
	if path, _ := fileNode["path"].(string); path != "/home/acme/project" {
		t.Fatalf("path changed by file_1 override: %q, want default /home/acme/project", path)
	}
}

// 参数重绑定：调用方给出新值时必须替换占位符，未覆盖的按保存时的默认值填充。
func TestBindWorkflowParametersRebindsOverridesAndDefaults(t *testing.T) {
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{
				ID:   "execute",
				Kind: NodeKindAgent,
				Params: map[string]any{
					"prompt": "{param.project_path}|{param.branch}|{param.file_1}|{param.env_API_BASE}|{param.input}|{previous_output}",
				},
			},
		},
	}
	params := []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old/project"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "feature/old"},
		{Name: "file_1", Kind: WorkflowParameterKindFile, Value: "src/old.go"},
		{Name: "env_API_BASE", Kind: WorkflowParameterKindEnvironment, Value: "https://old.example.com"},
		{Name: "input", Kind: WorkflowParameterKindInput, Value: "旧需求"},
	}

	got := BindWorkflowParameters(graph, params, map[string]string{
		"project_path": "/new/project",
		"branch":       "main",
		"input":        "新需求",
	})
	prompt, _ := got.Nodes[0].Params["prompt"].(string)
	want := "/new/project|main|src/old.go|https://old.example.com|新需求|{previous_output}"
	if prompt != want {
		t.Fatalf("bound prompt = %q, want %q", prompt, want)
	}
}

// 绑定必须单次扫描：参数值代入模板后就变成内容，绝不能被后续参数名再次替换。
// 连续 strings.ReplaceAll 会按名字顺序二次替换注入值里的字面量。
func TestBindWorkflowParametersDoesNotRescanInjectedValues(t *testing.T) {
	t.Run("literal of name sorted after injector", func(t *testing.T) {
		graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": "A {param.input} B {param.worktree_path}",
		}))
		params := []WorkflowParameter{
			{Name: "input", Kind: WorkflowParameterKindInput, Value: "默认需求"},
			{Name: "worktree_path", Kind: WorkflowParameterKindPath, Value: "/old/wt"},
		}
		got := BindWorkflowParameters(graph, params, map[string]string{
			"input":         "用户提到 {param.worktree_path} 这个字面量",
			"worktree_path": "/new/wt",
		})
		prompt, _ := got.Nodes[0].Params["prompt"].(string)
		want := "A 用户提到 {param.worktree_path} 这个字面量 B /new/wt"
		if prompt != want {
			t.Fatalf("bound prompt = %q, want %q (injected value must not be rescanned)", prompt, want)
		}
	})

	t.Run("branch literal injected through input", func(t *testing.T) {
		graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
			"prompt": "A {param.branch} B {param.input}",
		}))
		params := []WorkflowParameter{
			{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "feature/old"},
			{Name: "input", Kind: WorkflowParameterKindInput, Value: "默认需求"},
		}
		got := BindWorkflowParameters(graph, params, map[string]string{
			"branch": "feature/new",
			"input":  "需求里引用了 {param.branch} 字面量",
		})
		prompt, _ := got.Nodes[0].Params["prompt"].(string)
		want := "A feature/new B 需求里引用了 {param.branch} 字面量"
		if prompt != want {
			t.Fatalf("bound prompt = %q, want %q (only template slot replaced)", prompt, want)
		}
	})
}

// 来源 Run 的节点执行组合、artifact refs、权限要求与参数一起落库；保存后仍是
// 普通 Workflow：版本可读、可再次发布，图里的具体值已换成占位符。
func TestSaveWorkflowParameterizesSuccessfulRunAndKeepsSourceEvidence(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-param", "run-param", twoAgentGraph())
	run.IntegrationBranch = "feature/login"
	run.ActivityID = "act-param-input"
	run.NodeStates = map[string]string{}
	for _, node := range run.Graph.Nodes {
		run.NodeStates[node.ID] = NodeRunSuccess
	}
	if err := store.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatalf("SaveWorkflowRun: %v", err)
	}
	acts := NewActivityStore(store.db)
	if err := acts.Insert(ctx, &TaskActivity{
		ID: "act-param-input", TaskID: run.TaskID, Type: ActivityTypeUserMessage,
		Role: RoleUser, Body: "修复登录页", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("insert user activity: %v", err)
	}
	if _, _, err := NewRouterStore(store.db).InsertEvent(ctx, RouterEvent{
		ID: "revt-param-file", RootID: root.ID, TaskID: run.TaskID, RunID: run.ID,
		Kind: RouterEventStepObserved, InstanceKey: "file:src/login.go",
		StepID: "file:src/login.go", StepKind: RouterStepKindFile, StepSeq: 1,
		ArtifactRef: "session:sess-param", Summary: "modified src/login.go",
		Status: RouterEventDone, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("insert file step: %v", err)
	}
	if err := store.UpsertWorkflowNodeRun(ctx, NodeRun{
		ID: "nr-param-execute", RunID: run.ID, NodeID: "execute", Attempt: 1,
		Agent: "claude", Harness: "claude", Model: "sonnet", Status: NodeRunSuccess,
		WorktreeBranch: "feature/login",
	}); err != nil {
		t.Fatalf("UpsertWorkflowNodeRun: %v", err)
	}

	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	graph := WorkflowDefinition{
		Nodes: []WorkflowNode{
			{
				ID:   "execute",
				Kind: NodeKindAgent,
				Params: map[string]any{
					"prompt": "在 " + root.RootPath + " 的 feature/login 分支修复 src/login.go；" +
						"API_BASE=https://staging.example.com；需求：修复登录页",
					"env":      map[string]any{"API_BASE": "https://staging.example.com"},
					"requires": []any{ConnectorCapabilityMCP},
					// 结构字段也承载具体项目路径与文件；files 的值来自上面
					// 真实 Router File 事件（file:src/login.go），不是合成值。
					"path":  root.RootPath,
					"files": []any{"src/login.go"},
				},
			},
		},
	}
	action := RouterAction{
		Kind: RouterActionSaveWorkflow, WorkflowID: "wf-param", WorkflowName: "参数化保存",
		Scope: WorkflowScopeProject, Graph: &graph, Reason: "复用到同类任务",
	}
	activity := publishActivityService(t, svc, task.RootID)
	if err := activity.applyRouteSaveWorkflow(ctx, &RouterDecision{ID: "decision-param", TaskID: task.ID}, task, action); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}

	version, err := workflows.GetVersion(ctx, "wf-param:v1")
	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if len(version.Parameters) != 4 {
		t.Fatalf("version parameters = %+v, want 4", version.Parameters)
	}
	prompt, _ := version.Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "{param.project_path}") || strings.Contains(prompt, root.RootPath) {
		t.Fatalf("saved prompt not parameterized: %q", prompt)
	}
	// 逐节点分支是执行期临时产物，保存后保持字面量，不再变成 branch_2。
	if !strings.Contains(prompt, "feature/login") {
		t.Fatalf("saved prompt should keep per-node branch literal, got %q", prompt)
	}
	// 结构字段 path/files 也随保存被参数化，且值来自真实运行来源。
	if savedPath, _ := version.Graph.Nodes[0].Params["path"].(string); savedPath != "{param.project_path}" {
		t.Fatalf("saved structural path = %q, want {param.project_path}", savedPath)
	}
	if savedFiles, _ := version.Graph.Nodes[0].Params["files"].([]any); len(savedFiles) != 1 || savedFiles[0] != "{param.file_1}" {
		t.Fatalf("saved structural files = %#v, want [{param.file_1}]", savedFiles)
	}

	meta, err := workflows.GetMeta(ctx, "wf-param")
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if meta.SourceRunID != run.ID {
		t.Fatalf("source run = %q, want %q", meta.SourceRunID, run.ID)
	}
	if len(meta.Parameters) != 4 {
		t.Fatalf("meta parameters = %+v, want 4", meta.Parameters)
	}
	if len(meta.SourceNodes) != 1 || meta.SourceNodes[0].Agent != "claude" ||
		meta.SourceNodes[0].Harness != "claude" || meta.SourceNodes[0].Model != "sonnet" {
		t.Fatalf("source nodes lost execution combination: %+v", meta.SourceNodes)
	}
	if !hasParamValue(meta.SourceArtifactRefs, "session:sess-param") ||
		!hasParamValue(meta.SourceArtifactRefs, "file:src/login.go") {
		t.Fatalf("source artifacts = %+v, want session + file refs", meta.SourceArtifactRefs)
	}
	if !hasParamValue(meta.SourcePermissions, ConnectorCapabilityMCP) {
		t.Fatalf("source permissions = %+v, want %q", meta.SourcePermissions, ConnectorCapabilityMCP)
	}

	rebound := BindWorkflowParameters(version.Graph, version.Parameters, map[string]string{
		"project_path": "/srv/new-project",
		"branch":       "main",
		"input":        "新的登录页需求",
	})
	reboundPrompt, _ := rebound.Nodes[0].Params["prompt"].(string)
	for _, want := range []string{"/srv/new-project", "新的登录页需求", "src/login.go", "https://staging.example.com", "feature/login"} {
		if !strings.Contains(reboundPrompt, want) {
			t.Fatalf("rebound prompt %q missing %q", reboundPrompt, want)
		}
	}
	if reboundPath, _ := rebound.Nodes[0].Params["path"].(string); reboundPath != "/srv/new-project" {
		t.Fatalf("rebound structural path = %q, want /srv/new-project", reboundPath)
	}
	if reboundFiles, _ := rebound.Nodes[0].Params["files"].([]any); len(reboundFiles) != 1 || reboundFiles[0] != "src/login.go" {
		t.Fatalf("rebound structural files = %#v, want [src/login.go]", reboundFiles)
	}
}

// 二次保存已参数化版本时，仍被图引用的旧默认值不能丢；已被编辑掉的参数
// 不必继续保留，本次从具体值提取的同名参数优先。
func TestMergeWorkflowParametersKeepsReferencedDefaults(t *testing.T) {
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "execute", Kind: NodeKindAgent,
		Params: map[string]any{"prompt": "{param.project_path}|{param.branch}"},
	}}}
	existing := []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old/project"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "feature/old"},
		{Name: "removed", Kind: WorkflowParameterKindFile, Value: "src/removed.go"},
	}
	extracted := []WorkflowParameter{
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "feature/new"},
	}
	got := mergeWorkflowParameters(existing, extracted, graph)
	if len(got) != 2 {
		t.Fatalf("merged parameters = %+v, want project_path + branch", got)
	}
	if param := paramByName(got, "project_path"); param == nil || param.Value != "/old/project" {
		t.Fatalf("project_path default lost: %+v", got)
	}
	if param := paramByName(got, "branch"); param == nil || param.Value != "feature/new" {
		t.Fatalf("branch extraction did not override default: %+v", got)
	}
	if param := paramByName(got, "removed"); param != nil {
		t.Fatalf("unreferenced parameter kept: %+v", got)
	}
}

func paramByName(params []WorkflowParameter, name string) *WorkflowParameter {
	for i := range params {
		if params[i].Name == name {
			return &params[i]
		}
	}
	return nil
}

func paramByKind(params []WorkflowParameter, kind string) *WorkflowParameter {
	for i := range params {
		if params[i].Kind == kind {
			return &params[i]
		}
	}
	return nil
}

func wfNodeWithParams(id, kind string, params map[string]any) WorkflowNode {
	n := wfNode(id, kind)
	n.Params = params
	return n
}

func TestUpdateDraftDropsParametersUnreferencedByNewGraph(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path} on {param.branch}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-drop", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-drop"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()
	seeded, err := s.GetDraft(ctx, "wf-drop")
	if err != nil {
		t.Fatal(err)
	}

	newGraph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path}",
	}))
	updated, err := s.UpdateDraft(ctx, "wf-drop", seeded.Revision, "agent", newGraph)
	if err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}
	if got := paramByName(updated.Parameters, "branch"); got != nil {
		t.Fatalf("unreferenced branch parameter should be dropped, got %+v", updated.Parameters)
	}
	if got := paramByName(updated.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", updated.Parameters)
	}

	v, err := s.PublishDraft(ctx, "wf-drop", updated.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
}

func TestApplyWorkflowDraftPatchDropsParametersUnreferencedByNewGraph(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path} on {param.branch}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-patch-drop", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-patch-drop"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()
	d, err := s.GetDraft(ctx, "wf-patch-drop")
	if err != nil {
		t.Fatal(err)
	}

	updated, _, err := s.ApplyWorkflowDraftPatch(ctx, "wf-patch-drop", WorkflowPatch{
		BaseRevision: d.Revision,
		Operations: []WorkflowPatchOperation{{
			ID:     "op-1",
			Op:     "update_future_node",
			NodeID: "n1",
			Node:   &WorkflowNode{ID: "n1", Kind: NodeKindAgent, Name: "n1", Params: map[string]any{"prompt": "run in {param.project_path}"}},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyWorkflowDraftPatch: %v", err)
	}
	if got := paramByName(updated.Parameters, "branch"); got != nil {
		t.Fatalf("unreferenced branch parameter should be dropped, got %+v", updated.Parameters)
	}
	if got := paramByName(updated.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", updated.Parameters)
	}

	v, err := s.PublishDraft(ctx, "wf-patch-drop", updated.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
}

func TestPublishDraftFiltersStaleParametersFromVersion(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-stale-pub", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	d, err := s.GetDraft(ctx, "wf-stale-pub")
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-stale-pub"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()

	// 预置 meta 行：没有这一行时 publishDraftLocked 的 meta.Parameters 同步分支
	// 根本不会执行，断言会退化成「nil 里没有 branch」的空转。
	if err := s.UpdateMeta(ctx, "wf-stale-pub", &WorkflowMeta{
		Name: "Stale publish",
		Parameters: []WorkflowParameter{
			{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
		},
	}); err != nil {
		t.Fatalf("UpdateMeta seed: %v", err)
	}

	v, err := s.PublishDraft(ctx, "wf-stale-pub", d.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
	if got := paramByName(v.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", v.Parameters)
	}
	meta, err := s.GetMeta(ctx, "wf-stale-pub")
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if meta.Name != "Stale publish" {
		t.Fatalf("meta row was not reused by publish, name = %q", meta.Name)
	}
	if got := paramByName(meta.Parameters, "branch"); got != nil {
		t.Fatalf("meta should not retain stale branch parameter: %+v", meta.Parameters)
	}
	if got := paramByName(meta.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("meta should carry the filtered published parameters, got %+v", meta.Parameters)
	}
}

// derived_from 的参数化 Workflow 必须带上来源版本的参数默认值；否则发布出的新
// 版本会把 {param.*} 冻结成没有值的占位符，运行时直接漏给 Agent。
func TestDerivedWorkflowPublishPreservesBaseParameters(t *testing.T) {
	_, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	base := publishGraph()
	base.RootID = ""
	base.Nodes[0].Params["prompt"] = "run in {param.project_path}"
	if _, err := commitWorkflowPublish(ctx, workflows, WorkflowPublishRequest{
		WorkflowID: "wf-param-base",
		Name:       "参数基础",
		Scope:      WorkflowScopeProject,
		Graph:      base,
		Parameters: []WorkflowParameter{{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/srv/app"}},
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed base version: %v", err)
	}

	action := RouterAction{
		Kind:         RouterActionSaveWorkflow,
		WorkflowID:   "wf-param-derived",
		WorkflowName: "参数派生",
		Scope:        WorkflowScopeProject,
		DerivedFrom:  "wf-param-base",
		Reason:       "派生时保留参数默认值",
	}
	decision := &RouterDecision{ID: "decision-derived-param", TaskID: task.ID, RootID: task.RootID}
	if err := publishActivityService(t, svc, task.RootID).applyRouteSaveWorkflow(ctx, decision, task, action); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	versions := versionsOf(t, workflows, "wf-param-derived")
	if len(versions) != 1 {
		t.Fatalf("want 1 derived version, got %d", len(versions))
	}
	got := paramByName(versions[0].Parameters, "project_path")
	if got == nil || got.Value != "/srv/app" {
		t.Fatalf("derived parameters = %+v, want project_path=/srv/app", versions[0].Parameters)
	}
	prompt, _ := versions[0].Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "{param.project_path}") {
		t.Fatalf("derived graph prompt = %q, want {param.project_path}", prompt)
	}
}

// 发布是冻结点：图里还有 {param.<name>} 却没有对应值时，禁止写出版本。
func TestPublishDraftRejectsUnresolvedParameterPlaceholder(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path}",
	}))
	if _, err := store.CreateDraft(ctx, "wf-unresolved", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	d, err := store.GetDraft(ctx, "wf-unresolved")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, "wf-unresolved", d.Revision, "user"); err == nil || !strings.Contains(err.Error(), "unresolved workflow parameter") {
		t.Fatalf("PublishDraft error = %v, want unresolved workflow parameter", err)
	}
	if versions := versionsOf(t, store, "wf-unresolved"); len(versions) != 0 {
		t.Fatalf("unresolved publish created %d versions", len(versions))
	}
}

// 畸形占位符（空名、非法字符、未闭合）同样在发布前拒绝，且不能误伤
// {previous_output} 这类 Router 占位符。
func TestPublishDraftRejectsMalformedParameterPlaceholder(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	for name, prompt := range map[string]string{
		"empty":        "run in {param.}",
		"invalid":      "run in {param.bad name}",
		"unterminated": "run in {param.project_path",
	} {
		t.Run(name, func(t *testing.T) {
			workflowID := "wf-malformed-" + name
			graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{"prompt": prompt}))
			if _, err := store.CreateDraft(ctx, workflowID, "", "agent", graph); err != nil {
				t.Fatalf("CreateDraft: %v", err)
			}
			d, err := store.GetDraft(ctx, workflowID)
			if err != nil {
				t.Fatalf("GetDraft: %v", err)
			}
			if _, err := store.PublishDraft(ctx, workflowID, d.Revision, "user"); err == nil || !strings.Contains(err.Error(), "malformed workflow parameter") {
				t.Fatalf("PublishDraft error = %v, want malformed workflow parameter", err)
			}
		})
	}
}

// Router 运行期占位符不是工作流参数，不能被参数校验误伤。
func TestPublishDraftAllowsRouterPlaceholdersWithoutParameters(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "continue from {previous_output}",
	}))
	if _, err := store.CreateDraft(ctx, "wf-router-placeholder", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	d, err := store.GetDraft(ctx, "wf-router-placeholder")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, "wf-router-placeholder", d.Revision, "user"); err != nil {
		t.Fatalf("PublishDraft with router placeholder: %v", err)
	}
}

// ad-hoc Run（没有发布版本，绑定步骤没跑过）执行边界：prompt 里仍有
// {param.*} 时，必须在外部 Agent 回合前失败。
func TestResolveWorkflowNodePromptRejectsUnboundParameterPlaceholder(t *testing.T) {
	_, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, "run in {param.project_path}", map[string]string{
		"previous_input":     "fix login",
		"previous_output":    "",
		"task_initial_input": "fix login",
		"task_number":        "1",
	}, true)
	if err == nil || !strings.Contains(err.Error(), "{param.project_path}") || !strings.Contains(err.Error(), "工作流参数未绑定") {
		t.Fatalf("resolveWorkflowNodePrompt error = %v, want unresolved {param.project_path}", err)
	}
}

// 复用保存自别的任务的 Workflow 时，如果当前任务没有 worktree，空覆盖值必须
// 清掉来源默认值：把占位符留到运行期显式报错，而不是把来源任务的 worktree
// 路径硬绑进来。默认值来自另一个任务，跨任务复用等于把执行目录指错。
func TestBindWorkflowParametersEmptyOverrideDoesNotLeakSourceDefault(t *testing.T) {
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "在 {param.worktree_path} 修复",
	}))
	params := []WorkflowParameter{{
		Name:  "worktree_path",
		Kind:  WorkflowParameterKindPath,
		Value: "/source/other-task-worktree",
	}}
	got := BindWorkflowParameters(graph, params, map[string]string{"worktree_path": ""})
	prompt, _ := got.Nodes[0].Params["prompt"].(string)
	if strings.Contains(prompt, "/source/other-task-worktree") {
		t.Fatalf("empty override leaked source default: %q", prompt)
	}
	if !strings.Contains(prompt, "{param.worktree_path}") {
		t.Fatalf("empty override should leave the placeholder unresolved, got %q", prompt)
	}
	if _, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, prompt, map[string]string{
		"previous_input": "需求", "previous_output": "", "task_initial_input": "需求", "task_number": "1",
	}, true); err == nil {
		t.Fatal("unresolved worktree_path placeholder should fail closed at execution")
	}
}

// branch 提取不能把常见分支名 main 当成普通单词替换：main.go / main-menu 是
// 文件名，the main goal 是散文；只有明确的 git 分支语境（main 分支 / checkout
// main）才替换。带分隔符的分支名（feature/login）本身足够明确，不要求语境。
func TestExtractWorkflowParametersBranchBoundaryAndContext(t *testing.T) {
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "修改 main.go 和 main-menu 样式；the main goal stays；path/main.go 不动；在 main 分支发布；checkout main.",
	}))
	got, params := ExtractWorkflowParameters(graph, workflowParameterSources{Branch: "main"})
	prompt, _ := got.Nodes[0].Params["prompt"].(string)
	for _, unchanged := range []string{"main.go", "main-menu", "the main goal"} {
		if !strings.Contains(prompt, unchanged) {
			t.Fatalf("prompt %q should keep %q unchanged", prompt, unchanged)
		}
	}
	if strings.Count(prompt, "{param.branch}") != 2 {
		t.Fatalf("prompt %q should parameterize only the two explicit branch mentions", prompt)
	}
	if !strings.HasSuffix(prompt, "checkout {param.branch}.") {
		t.Fatalf("sentence-final branch mention should still match, got %q", prompt)
	}
	if paramByName(params, "branch") == nil {
		t.Fatalf("branch parameter missing: %+v", params)
	}

	// feature/login 这类带分隔符的分支名不依赖语境即可替换。
	graph = wfDef(wfNodeWithParams("n2", NodeKindAgent, map[string]any{
		"prompt": "回到 feature/login 继续",
	}))
	got, _ = ExtractWorkflowParameters(graph, workflowParameterSources{Branch: "feature/login"})
	prompt, _ = got.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "{param.branch}") {
		t.Fatalf("explicit ref feature/login should be parameterized, got %q", prompt)
	}
}

// 已发布版本的 Run 在创建点已经绑定完成，执行期不再扫描 {param.*}：上游节点
// 产出或用户输入里出现字面量 {param.foo} 时，那是被代入的内容，不是未绑定参数。
func TestResolveWorkflowNodePromptIgnoresPlaceholderLiteralsFromUserContent(t *testing.T) {
	values := map[string]string{
		"previous_input":     "需求正文",
		"previous_output":    "上游输出里提到 {param.foo} 字面量",
		"task_initial_input": "需求正文",
		"task_number":        "1",
	}
	resolved, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, "上游结论：{previous_output}", values, false)
	if err != nil {
		t.Fatalf("published run content should not be scanned for placeholders: %v", err)
	}
	if !strings.Contains(resolved, "{param.foo}") {
		t.Fatalf("resolved prompt %q should preserve upstream literal {param.foo}", resolved)
	}
}

// 用户输入经 {param.input} 绑定后本身可能含字面量 {param.foo}（例如需求里
// 贴了一段模板）。绑定后它就是 prompt 内容；已发布 Run 的执行期不再扫描，
// 不能把它误判成模板残留。
func TestResolveWorkflowNodePromptKeepsInputParameterLiteralPlaceholder(t *testing.T) {
	userInput := "把模板里的 {param.foo} 换成真实值"
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "需求：{param.input}",
	}))
	params := []WorkflowParameter{{
		Name:  "input",
		Kind:  WorkflowParameterKindInput,
		Value: "默认需求",
	}}
	bound := BindWorkflowParameters(graph, params, map[string]string{"input": userInput})
	boundPrompt, _ := bound.Nodes[0].Params["prompt"].(string)
	if strings.Contains(boundPrompt, "{param.input}") {
		t.Fatalf("bound prompt %q should have {param.input} replaced by the override", boundPrompt)
	}
	values := map[string]string{
		"input":              userInput,
		"previous_input":     userInput,
		"previous_output":    "",
		"task_initial_input": userInput,
		"task_number":        "1",
	}
	resolved, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, boundPrompt, values, false)
	if err != nil {
		t.Fatalf("literal {param.foo} bound through {param.input} is content, not an unbound parameter: %v", err)
	}
	if !strings.Contains(resolved, userInput) {
		t.Fatalf("resolved prompt %q should keep user input %q verbatim", resolved, userInput)
	}
	if !strings.Contains(resolved, "{param.foo}") {
		t.Fatalf("resolved prompt %q should keep the literal {param.foo} from the user text", resolved)
	}
}

// 绑定值里带来的畸形 {param.*} 片段同样是内容：发布阶段已经拒绝过作者图里的
// 畸形/未声明占位符，绑定后还能出现的畸形片段只可能来自参数值本身（用户留言
// 或上游产出）。已发布 Run 的执行期不再扫描，原样保留。
func TestResolveWorkflowNodePromptIgnoresMalformedPlaceholderInsideBoundValue(t *testing.T) {
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "需求：{param.input}",
	}))
	params := []WorkflowParameter{{Name: "input", Kind: WorkflowParameterKindInput, Value: "默认需求"}}
	for _, userInput := range []string{"把 {param.} 换成真实值", "把 {param. 换成真实值"} {
		bound := BindWorkflowParameters(graph, params, map[string]string{"input": userInput})
		boundPrompt, _ := bound.Nodes[0].Params["prompt"].(string)
		resolved, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, boundPrompt, map[string]string{
			"previous_input":     userInput,
			"previous_output":    "",
			"task_initial_input": userInput,
			"task_number":        "1",
		}, false)
		if err != nil {
			t.Fatalf("malformed fragment %q inside a bound value is content: %v", userInput, err)
		}
		if !strings.Contains(resolved, userInput) {
			t.Fatalf("resolved prompt %q should keep %q verbatim", resolved, userInput)
		}
	}
}

// ad-hoc / 老图（没有发布版本，BindWorkflowParameters 没跑过）保持严格：图里
// 出现任何 {param.*} 都是未绑定的模板残留，必须 fail closed；畸形片段单独措辞，
// 不能混成「未绑定」。
func TestResolveWorkflowNodePromptStrictWhenRunDeclaresNoParameters(t *testing.T) {
	values := map[string]string{
		"previous_input":     "需求",
		"previous_output":    "",
		"task_initial_input": "需求",
		"task_number":        "1",
	}
	for _, prompt := range []string{"run in {param.anything}", "run in {param.missing}"} {
		if _, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, prompt, values, true); err == nil {
			t.Fatalf("ad-hoc graph prompt %q should still fail closed on {param.*}", prompt)
		} else if !strings.Contains(err.Error(), "工作流参数未绑定") {
			t.Fatalf("error %q should report an unbound workflow parameter", err)
		}
	}
	for _, prompt := range []string{"run in {param.}", "run in {param.bad name", "run in {param."} {
		if _, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, prompt, values, true); err == nil {
			t.Fatalf("ad-hoc graph prompt %q should fail closed on malformed placeholder", prompt)
		} else if !strings.Contains(err.Error(), "畸形工作流参数占位符") {
			t.Fatalf("error %q should word a malformed placeholder distinctly", err)
		}
	}
}

// workflowRunIsAdhoc 判定执行期是否仍需严格 {param.*} 守卫：nil、无 Version、
// adhoc: 前缀都是 ad-hoc；非空且非 adhoc 的版本即使记录已删也不再回退。
func TestWorkflowRunIsAdhoc(t *testing.T) {
	cases := []struct {
		name string
		run  *WorkflowRun
		want bool
	}{
		{"nil", nil, true},
		{"empty version", &WorkflowRun{}, true},
		{"adhoc prefix", &WorkflowRun{Version: "adhoc:run-1"}, true},
		{"published", &WorkflowRun{Version: "wf1:v2"}, false},
	}
	for _, tc := range cases {
		if got := workflowRunIsAdhoc(tc.run); got != tc.want {
			t.Fatalf("%s: workflowRunIsAdhoc = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// 已发布 Run 的版本记录被删除、控制面不可用时也不能回到严格扫描：执行期只看
// run.Version，不再查 WorkflowStore。
func TestResolveWorkflowNodePromptSkipsParameterScanForPublishedRunWithoutVersionRecord(t *testing.T) {
	run := &WorkflowRun{ID: "run-gone", Version: "wf-deleted:v9"}
	if workflowRunIsAdhoc(run) {
		t.Fatal("published run must not be treated as ad-hoc even without a version record")
	}
	resolved, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, "模板残留 {param.project_path}", map[string]string{
		"previous_input": "需求", "previous_output": "", "task_initial_input": "需求", "task_number": "1",
	}, workflowRunIsAdhoc(run))
	if err != nil {
		t.Fatalf("published run must not scan placeholders: %v", err)
	}
	if !strings.Contains(resolved, "{param.project_path}") {
		t.Fatalf("resolved prompt %q should keep the literal placeholder as content", resolved)
	}
}

// 已发布 Run 不再扫描 {param.*}：用户内容落在模板槽里时，字面量是内容而不是
// 未绑定参数。
func TestResolveWorkflowNodePromptAllowsDeclaredNameLiteralFromUserContent(t *testing.T) {
	values := map[string]string{
		"previous_input":     "用户提到 {param.branch}",
		"previous_output":    "",
		"task_initial_input": "用户提到 {param.branch}",
		"task_number":        "1",
	}
	resolved, err := resolveWorkflowNodePrompt(WorkflowNode{ID: "n1"}, "A {param.branch} B {previous_input}", values, false)
	if err != nil {
		t.Fatalf("published run should not scan placeholder literals: %v", err)
	}
	want := "A {param.branch} B 用户提到 {param.branch}"
	if resolved != want {
		t.Fatalf("resolved prompt = %q, want %q", resolved, want)
	}
}

// 参数只能绑定 prompt/message/expression/exit_expression、path/file/files 与
// env。占位符落在别的字段（例如节点 Name）时，绑定器永远不会替换它；发布阶段
// 必须拒绝，而不是让字面量带进运行期。
func TestPublishDraftRejectsPlaceholderInNonBindableField(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	node := wfNodeWithParams("n1", NodeKindAgent, map[string]any{"prompt": "hello"})
	node.Name = "run in {param.project_path}"
	_, err := commitWorkflowPublish(ctx, store, WorkflowPublishRequest{
		WorkflowID: "wf-non-bindable",
		Name:       "非绑定字段占位符",
		Scope:      WorkflowScopeProject,
		Graph:      wfDef(node),
		Parameters: []WorkflowParameter{{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/srv/repo"}},
	}, "", "agent")
	if err == nil {
		t.Fatal("placeholder in non-bindable field should fail publish")
	}
	if !strings.Contains(err.Error(), "non-bindable") {
		t.Fatalf("error %q should identify the non-bindable field", err)
	}
}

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
