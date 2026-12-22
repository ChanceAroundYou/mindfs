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
		run.NodeStates[node.ID] = RunflowNodeSuccess
	}
	if err := store.SaveRunflow(ctx, run); err != nil {
		t.Fatalf("SaveRunflow: %v", err)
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
	if err := store.UpsertRunflowNode(ctx, RunflowNode{
		ID: "nr-param-execute", RunID: run.ID, NodeID: "execute",
		Agent: "claude", Model: "sonnet", Status: RunflowNodeSuccess,
		WorktreeBranch: "feature/login",
	}); err != nil {
		t.Fatalf("UpsertRunflowNode: %v", err)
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
	// 2026-12-19 起固化保存都要用户批准，批准后才写目录（2026-12-21 起锚点是统一 pending_asks）。
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval approve: %v", err)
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
		meta.SourceNodes[0].Model != "sonnet" {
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
