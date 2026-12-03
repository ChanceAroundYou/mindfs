package kanban

import (
	"context"
	"strings"
	"testing"
)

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
