package kanban

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// normalizeWorkflowParameters 校验并去重保存参数：名字必须能安全嵌进
// {param.<name>}，kind 只认五类，同一名字不允许出现两次。
func normalizeWorkflowParameters(params []WorkflowParameter) ([]WorkflowParameter, error) {
	if len(params) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]WorkflowParameter, 0, len(params))
	for _, param := range params {
		param.Name = strings.TrimSpace(param.Name)
		param.Kind = strings.TrimSpace(param.Kind)
		param.Value = strings.TrimSpace(param.Value)
		if param.Name == "" || param.Value == "" {
			return nil, errors.New("workflow parameter name and value required")
		}
		if !validWorkflowParameterName(param.Name) {
			return nil, fmt.Errorf("workflow parameter name %q is not safe for {param.<name>}", param.Name)
		}
		switch param.Kind {
		case WorkflowParameterKindPath, WorkflowParameterKindBranch, WorkflowParameterKindFile,
			WorkflowParameterKindEnvironment, WorkflowParameterKindInput:
		default:
			return nil, fmt.Errorf("workflow parameter %q has unknown kind %q", param.Name, param.Kind)
		}
		if seen[param.Name] {
			return nil, fmt.Errorf("workflow parameter %q declared twice", param.Name)
		}
		seen[param.Name] = true
		out = append(out, param)
	}
	sortWorkflowParameters(out)
	return out, nil
}

func validWorkflowParameterName(name string) bool {
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func sortWorkflowParameters(params []WorkflowParameter) {
	order := map[string]int{
		WorkflowParameterKindPath:        0,
		WorkflowParameterKindBranch:      1,
		WorkflowParameterKindFile:        2,
		WorkflowParameterKindEnvironment: 3,
		WorkflowParameterKindInput:       4,
	}
	sort.SliceStable(params, func(i, j int) bool {
		oi, ok := order[params[i].Kind]
		if !ok {
			oi = len(order)
		}
		oj, ok := order[params[j].Kind]
		if !ok {
			oj = len(order)
		}
		if oi != oj {
			return oi < oj
		}
		return params[i].Name < params[j].Name
	})
}

// mergeWorkflowParameters 保留来源版本里仍被图引用的参数；本次从具体值
// 新提取的同名参数优先。二次保存已参数化的工作流时不会把占位符变成无默认值。
func mergeWorkflowParameters(existing, extracted []WorkflowParameter, graph WorkflowDefinition) []WorkflowParameter {
	byName := map[string]WorkflowParameter{}
	for _, param := range filterWorkflowParametersReferencedByGraph(existing, graph) {
		byName[param.Name] = param
	}
	for _, param := range extracted {
		byName[param.Name] = param
	}
	if len(byName) == 0 {
		return nil
	}
	out := make([]WorkflowParameter, 0, len(byName))
	for _, param := range byName {
		out = append(out, param)
	}
	sortWorkflowParameters(out)
	return out
}

// filterWorkflowParametersReferencedByGraph 只保留仍被图引用的参数。
// 草稿更新/补丁/发布都可能删掉占位符；未被引用的参数默认值会变成陈旧元数据。
func filterWorkflowParametersReferencedByGraph(params []WorkflowParameter, graph WorkflowDefinition) []WorkflowParameter {
	if len(params) == 0 {
		return nil
	}
	out := make([]WorkflowParameter, 0, len(params))
	for _, param := range params {
		if workflowGraphUsesParameter(graph, param.Name) {
			out = append(out, param)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func workflowGraphUsesParameter(graph WorkflowDefinition, name string) bool {
	payload, err := json.Marshal(graph)
	if err != nil {
		return false
	}
	return strings.Contains(string(payload), workflowParameterPlaceholder(name))
}

// workflowParameterPlaceholders 扫描图里所有 {param.<name>} 占位符。
// names 是合法且被引用的参数名；malformed 记录空名、非法字符或未闭合的片段。
func workflowParameterPlaceholders(graph WorkflowDefinition) (names []string, malformed []string) {
	payload, err := json.Marshal(graph)
	if err != nil {
		return nil, []string{fmt.Sprintf("<unmarshalable graph: %v>", err)}
	}
	return scanWorkflowParameterPlaceholders(string(payload))
}

// scanWorkflowParameterPlaceholders 只认 {param. 前缀；{previous_output} 这类
// Router 运行期占位符不在此列，避免运行/发布守卫误伤它们。
func scanWorkflowParameterPlaceholders(text string) (names []string, malformed []string) {
	seen := map[string]bool{}
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], "{param.")
		if i < 0 {
			break
		}
		start := offset + i
		afterPrefix := start + len("{param.")
		rest := text[afterPrefix:]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			malformed = append(malformed, truncateWorkflowParameterToken(text[start:]))
			break
		}
		name := rest[:end]
		token := text[start : afterPrefix+end+1]
		if name == "" || !validWorkflowParameterName(name) {
			malformed = append(malformed, token)
			// 从 {param. 之后继续扫描，避免嵌套占位符漏报。
			offset = afterPrefix
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		offset = afterPrefix + end + 1
	}
	sort.Strings(names)
	sort.Strings(malformed)
	return names, malformed
}

func truncateWorkflowParameterToken(token string) string {
	const limit = 48
	if len(token) > limit {
		return token[:limit] + "..."
	}
	return token
}

// validateWorkflowParameterBindings 是发布与保存前的共同守卫：图里引用的每个
// {param.<name>} 都必须有非空默认值，畸形占位符直接拒绝；占位符落在绑定器
// 不处理的字段（例如节点 Name、节点 ID）时同样拒绝，否则字面量会带进运行期。
func validateWorkflowParameterBindings(graph WorkflowDefinition, params []WorkflowParameter, where string) error {
	return validateWorkflowParameterValues(graph, workflowParameterEffectiveValues(params, nil), where)
}

// validateWorkflowParameterValues 是发布与 Run 创建前的共同守卫，接收已合并的
// 有效值（workflowParameterEffectiveValues 的结果）。分三层拒绝：
//
//  1. 畸形占位符（空名、非法字符、未闭合）直接拒绝；
//  2. 图里引用了却没有非空值的参数 → 未绑定；Run 创建时这里就是 fail closed，
//     不允许把模板占位符带进执行期；
//  3. 用探针值绑定一遍后仍有残留，说明占位符落在绑定器不处理的字段。
func validateWorkflowParameterValues(graph WorkflowDefinition, values map[string]string, where string) error {
	names, malformed := workflowParameterPlaceholders(graph)
	if len(malformed) > 0 {
		return fmt.Errorf("%s: malformed workflow parameter placeholder(s): %s", where, strings.Join(malformed, ", "))
	}
	if len(names) == 0 {
		return nil
	}
	var missing []string
	for _, name := range names {
		if _, ok := values[name]; !ok {
			missing = append(missing, workflowParameterPlaceholder(name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: unresolved workflow parameter placeholder(s): %s", where, strings.Join(missing, ", "))
	}
	// 用探针值把每个参数都绑定一遍：绑定器覆盖的字段里占位符应当全部消失。
	// 还有残留就说明它落在非绑定字段，发布出去也只能在运行期原样使用。
	params := make([]WorkflowParameter, 0, len(names))
	for _, name := range names {
		params = append(params, WorkflowParameter{Name: name, Value: "workflow-param-probe"})
	}
	leftover, leftoverMalformed := workflowParameterPlaceholders(BindWorkflowParameters(graph, params, nil))
	if len(leftoverMalformed) > 0 {
		return fmt.Errorf("%s: malformed workflow parameter placeholder(s): %s", where, strings.Join(leftoverMalformed, ", "))
	}
	if len(leftover) > 0 {
		sort.Strings(leftover)
		placeholders := make([]string, 0, len(leftover))
		for _, name := range leftover {
			placeholders = append(placeholders, workflowParameterPlaceholder(name))
		}
		return fmt.Errorf("%s: workflow parameter placeholder(s) in non-bindable field(s): %s", where, strings.Join(placeholders, ", "))
	}
	return nil
}

// workflowUnresolvedParameterPlaceholder 是 ad-hoc Run 执行期的严格守卫：图里
// 任何 {param.*} —— 命名的或畸形的 —— 都是未绑定的模板残留，全部报错。第二个
// 返回值区分畸形片段，供调用方给出不同措辞。
//
// 已发布版本的 Run 不走这里：它们在创建点已经 fail-closed 绑定完毕，残留的
// 占位符只可能来自用户内容或上游产出，按内容处理（见 workflowRunIsAdhoc）。
func workflowUnresolvedParameterPlaceholder(text string) (string, bool) {
	names, malformed := scanWorkflowParameterPlaceholders(text)
	if len(malformed) > 0 {
		return malformed[0], true
	}
	if len(names) > 0 {
		return workflowParameterPlaceholder(names[0]), false
	}
	return "", false
}
