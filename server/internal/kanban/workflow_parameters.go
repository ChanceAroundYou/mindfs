package kanban

import (
	"context"
	"sort"
	"strconv"
	"strings"
)

// Task 11：成功后把动态 Workflow 里的具体路径、分支、文件、环境值和输入
// 提取成参数，保存的普通 Workflow 只保留 {param.<name>} 占位符。复用（新 Run
// 从已发布版本启动）时用当前任务上下文重绑定，未覆盖的参数使用保存时默认值。
const (
	WorkflowParameterKindPath        = "path"
	WorkflowParameterKindBranch      = "branch"
	WorkflowParameterKindFile        = "file"
	WorkflowParameterKindEnvironment = "environment"
	WorkflowParameterKindInput       = "input"
)

const workflowParameterPlaceholderPrefix = "param."

// WorkflowParameter 是保存普通 Workflow 时从成功 Run 提取的参数默认值。
// 参数随版本与元数据持久化，但仍由普通 Workflow 的版本/发布机制管理。
type WorkflowParameter struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type workflowParameterSources struct {
	// 四个可重绑定槽位用显式字段命名，不靠切片下标推断：项目根为空时，
	// 任务 worktree 仍必须是 worktree_path，不能前移成 project_path。
	ProjectPath  string
	WorktreePath string
	Branch       string
	Input        string
	Files        []string
	Environment  map[string]string
	Artifacts    []string
}

type workflowParameterReplacement struct {
	param       WorkflowParameter
	placeholder string
}

// ExtractWorkflowParameters 返回一份参数化后的图副本和实际用到的参数。
// 替换文本字段（prompt/message/expression/exit_expression）、结构化路径字段
// （path/file/files）与环境值；id/kind/agent/model/requires 等枚举/选择字段保持原样。
func ExtractWorkflowParameters(graph WorkflowDefinition, sources workflowParameterSources) (WorkflowDefinition, []WorkflowParameter) {
	replacements := buildWorkflowParameterReplacements(sources)
	if len(replacements) == 0 {
		return cloneGraph(graph), nil
	}
	matcher := &workflowParameterMatcher{replacements: replacements, used: map[string]bool{}}
	out := cloneGraph(graph)
	for i := range out.Nodes {
		params, _ := applyWorkflowParameterValue(out.Nodes[i].Params, "", false, matcher).(map[string]any)
		out.Nodes[i].Params = params
	}
	params := make([]WorkflowParameter, 0, len(matcher.used))
	for _, replacement := range replacements {
		if matcher.used[replacement.param.Name] {
			params = append(params, replacement.param)
		}
	}
	sortWorkflowParameters(params)
	return out, params
}

// BindWorkflowParameters 用参数默认值与调用方覆盖值把占位符换回具体值。
// 覆盖值显式为空表示「当前任务没有该值」：清掉保存时的默认值并保留占位符，
// 让下一层显式报错。绝不回落到来源任务的默认值 —— 例如当前任务没有 worktree
// 时，不能把保存时另一个任务的 worktree_path 硬绑进来。
//
// 绑定层不决定「当前任务的 worktree/input 从哪来」：worktree 缺失时回落到
// 项目根、触发留言为空时回落到最近用户输入，都在 Run 创建点解析后再传进来。
// 本函数只把「空覆盖 = 没有值」这条语义执行到底。
func BindWorkflowParameters(graph WorkflowDefinition, params []WorkflowParameter, overrides map[string]string) WorkflowDefinition {
	values := workflowParameterEffectiveValues(params, overrides)
	if len(values) == 0 {
		return cloneGraph(graph)
	}
	out := cloneGraph(graph)
	for i := range out.Nodes {
		params, _ := bindWorkflowParameterValue(out.Nodes[i].Params, "", false, values).(map[string]any)
		out.Nodes[i].Params = params
	}
	return out
}

// workflowParameterEffectiveValues 合并保存时默认值与本次调用覆盖值：非空默认值
// 起底，非空覆盖替换，显式空覆盖删除该名字（当前任务没有该值）。绑定与 Run
// 创建前的校验都用这一份结果，保证「校验看到的值」和「绑定进去的值」一致。
func workflowParameterEffectiveValues(params []WorkflowParameter, overrides map[string]string) map[string]string {
	values := map[string]string{}
	for _, param := range params {
		if strings.TrimSpace(param.Name) == "" {
			continue
		}
		if strings.TrimSpace(param.Value) != "" {
			values[param.Name] = param.Value
		}
	}
	for name, value := range overrides {
		if strings.TrimSpace(value) != "" {
			values[name] = value
		} else {
			delete(values, name)
		}
	}
	return values
}

func buildWorkflowParameterReplacements(sources workflowParameterSources) []workflowParameterReplacement {
	seenValues := map[string]bool{}
	seenNames := map[string]bool{}
	var out []workflowParameterReplacement
	add := func(kind, name, value string) {
		value = strings.TrimSpace(value)
		if value == "" || len(value) < 3 || seenValues[value] {
			return
		}
		if name == "" || seenNames[name] {
			return
		}
		seenValues[value] = true
		seenNames[name] = true
		out = append(out, workflowParameterReplacement{
			param:       WorkflowParameter{Name: name, Kind: kind, Value: value},
			placeholder: workflowParameterPlaceholder(name),
		})
	}

	// 四个可重绑定槽位按字段名显式映射，不用下标推断：项目根为空时，任务
	// worktree 仍必须叫 worktree_path，不能前移成 project_path。逐节点
	// worktree 路径/分支不再参数化，保持字面量。
	add(WorkflowParameterKindPath, "project_path", sources.ProjectPath)
	add(WorkflowParameterKindPath, "worktree_path", sources.WorktreePath)
	add(WorkflowParameterKindBranch, "branch", sources.Branch)
	files := append([]string(nil), sources.Files...)
	sort.Strings(files)
	for i, file := range files {
		add(WorkflowParameterKindFile, "file_"+strconv.Itoa(i+1), file)
	}
	envKeys := make([]string, 0, len(sources.Environment))
	for key := range sources.Environment {
		envKeys = append(envKeys, key)
	}
	sort.Strings(envKeys)
	for _, key := range envKeys {
		add(WorkflowParameterKindEnvironment, "env_"+workflowParameterNameToken(key), sources.Environment[key])
	}
	// input 只取最近一条用户输入这一固定槽位；任务首条输入是执行期临时产物，
	// 不再参数化成 input_N。
	add(WorkflowParameterKindInput, "input", sources.Input)

	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].param.Value) != len(out[j].param.Value) {
			return len(out[i].param.Value) > len(out[j].param.Value)
		}
		return out[i].param.Name < out[j].param.Name
	})
	return out
}

var workflowBranchContextKeywords = []string{
	"branches", "branch", "checkout", "switch", "refs", "ref", "head",
	"分支", "检出", "切到", "切换",
}

// workflowParameterSourcesForSave 汇总成功 Run 中可用于参数化的具体值。
func (s *ActivityService) workflowParameterSourcesForSave(ctx context.Context, task Task, run *WorkflowRun, graph WorkflowDefinition) workflowParameterSources {
	sources := workflowParameterSources{Environment: map[string]string{}}
	// 只收集固定的两个路径槽位：项目根与当前任务 worktree。逐节点 worktree
	// 路径是执行期临时产物，不能变成可复用 Workflow 的参数默认值。字段各自
	// 命名，root 为空时不会被去重/下标逻辑顶替成 project_path。
	if s.tasks != nil {
		sources.ProjectPath = s.tasks.root.RootPath
	}
	sources.WorktreePath = task.WorktreePath
	sources.Branch = run.IntegrationBranch

	if s.tasks != nil {
		if events, err := NewRouterStore(s.tasks.db).ListEventsByTask(ctx, task.ID); err == nil {
			for _, event := range events {
				if event.RunID != run.ID {
					continue
				}
				if event.ArtifactRef != "" {
					sources.Artifacts = append(sources.Artifacts, event.ArtifactRef)
				}
				if event.StepKind == RouterStepKindFile && strings.HasPrefix(event.StepID, "file:") {
					path := strings.TrimPrefix(event.StepID, "file:")
					sources.Files = append(sources.Files, path)
					sources.Artifacts = append(sources.Artifacts, event.StepID)
				}
			}
		}
	}
	collectWorkflowParameterEnvironment(graph, sources.Environment)
	if s.tasks != nil {
		// 只保留最近一条用户输入：任务首条输入是执行期上下文，不再作为可复用默认值。
		values := WorkflowPromptValues(ctx, s.tasks, run, task)
		sources.Input = values["previous_input"]
	}

	sources.Files = uniqueSortedStrings(sources.Files)
	sources.Artifacts = uniqueSortedStrings(sources.Artifacts)
	return sources
}

func collectWorkflowParameterEnvironment(graph WorkflowDefinition, out map[string]string) {
	for _, node := range graph.Nodes {
		for _, key := range []string{"env", "environment"} {
			values, ok := node.Params[key].(map[string]any)
			if !ok {
				continue
			}
			for name, raw := range values {
				if value, ok := raw.(string); ok && strings.TrimSpace(value) != "" {
					out[name] = value
				}
			}
		}
	}
}

// WorkflowGraphPermissions 返回图里所有节点声明的能力要求（params.requires）。
func WorkflowGraphPermissions(graph WorkflowDefinition) []string {
	var out []string
	for _, node := range graph.Nodes {
		required, err := WorkflowNodeRequiredCapabilities(node)
		if err != nil {
			continue
		}
		out = append(out, required...)
	}
	return uniqueSortedStrings(out)
}

func uniqueSortedStrings(values []string) []string {
	out := uniqueStringsPreserveOrder(values)
	sort.Strings(out)
	return out
}

// uniqueStringsPreserveOrder 去重但保留调用方给的顺序（如 files 的声明顺序）。
func uniqueStringsPreserveOrder(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
