package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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

type workflowParameterMatcher struct {
	replacements []workflowParameterReplacement
	used         map[string]bool
}

func applyWorkflowParameterValue(value any, key string, inEnvironment bool, matcher *workflowParameterMatcher) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for childKey, child := range typed {
			childEnv := inEnvironment || childKey == "env" || childKey == "environment"
			out[childKey] = applyWorkflowParameterValue(child, childKey, childEnv, matcher)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = applyWorkflowParameterValue(child, key, inEnvironment, matcher)
		}
		return out
	case string:
		if !workflowParameterTextKey(key) && !workflowParameterPathKey(key) && !inEnvironment {
			return typed
		}
		return matcher.replace(typed)
	default:
		return value
	}
}

func (m *workflowParameterMatcher) replace(text string) string {
	for _, replacement := range m.replacements {
		next, changed := replaceWorkflowParameterToken(text, replacement.param.Value, replacement.placeholder, replacement.param.Kind)
		if changed {
			text = next
			m.used[replacement.param.Name] = true
		}
	}
	return text
}

func bindWorkflowParameterValue(value any, key string, inEnvironment bool, values map[string]string) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for childKey, child := range typed {
			childEnv := inEnvironment || childKey == "env" || childKey == "environment"
			out[childKey] = bindWorkflowParameterValue(child, childKey, childEnv, values)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = bindWorkflowParameterValue(child, key, inEnvironment, values)
		}
		return out
	case string:
		if !workflowParameterTextKey(key) && !workflowParameterPathKey(key) && !inEnvironment {
			return typed
		}
		return bindWorkflowParameterText(typed, values)
	default:
		return value
	}
}

// bindWorkflowParameterText 单次从左到右扫描模板，把 {param.<name>} 替换成
// 对应值。被代入的值不会被再次扫描 —— 参数值里的字面量 {param.x} 是内容，
// 不是模板的一部分。逐个 strings.ReplaceAll 会按名字顺序二次替换注入值，把
// 用户输入里的字面量误改成别的参数值。
func bindWorkflowParameterText(text string, values map[string]string) string {
	var builder strings.Builder
	cursor := 0
	for cursor < len(text) {
		i := strings.Index(text[cursor:], "{"+workflowParameterPlaceholderPrefix)
		if i < 0 {
			builder.WriteString(text[cursor:])
			break
		}
		start := cursor + i
		afterPrefix := start + len("{"+workflowParameterPlaceholderPrefix)
		rest := text[afterPrefix:]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			// 未闭合的片段原样保留，交给上游校验。
			builder.WriteString(text[cursor:])
			break
		}
		name := rest[:end]
		builder.WriteString(text[cursor:start])
		if value, ok := values[name]; ok && strings.TrimSpace(value) != "" {
			builder.WriteString(value)
		} else {
			builder.WriteString(text[start : afterPrefix+end+1])
		}
		cursor = afterPrefix + end + 1
	}
	return builder.String()
}

// workflowParameterTextKey 判定某个字段是否承载可参数化的自由文本。
func workflowParameterTextKey(key string) bool {
	switch key {
	case "prompt", "message", "expression", "exit_expression":
		return true
	}
	return false
}

// workflowParameterPathKey 判定是否为结构化路径字段（path / file / files）。这些
// 字段承载具体项目路径与文件，保存成可复用 Workflow 时必须一起参数化；它们是
// 结构字段，不是自由文本，因此单独成列，不和 workflowParameterTextKey 混用。
// model 等枚举/选择字段不在其列，保持原样。
func workflowParameterPathKey(key string) bool {
	switch key {
	case "path", "file", "files":
		return true
	}
	return false
}

func workflowParameterPlaceholder(name string) string {
	return "{" + workflowParameterPlaceholderPrefix + name + "}"
}

// replaceWorkflowParameterToken 只替换完整 token，避免 branch=main 吃掉 domain
// 这类更大单词的一部分；路径里的 "/" 不算 token 字符，因此 project path 与
// file 可以分别参数化。
//
// branch 是例外：'.'、'-'、'/' 都属于分支名 token，所以 main.go / main-menu
// 不会被当成 main 分支；而 main 这种常见单词还要求出现在明确的 git 语境里
// （main 分支 / checkout main），避免改写散文。
func replaceWorkflowParameterToken(text, value, placeholder, kind string) (string, bool) {
	if value == "" {
		return text, false
	}
	var builder strings.Builder
	changed := false
	cursor := 0
	for cursor < len(text) {
		index := strings.Index(text[cursor:], value)
		if index < 0 {
			builder.WriteString(text[cursor:])
			break
		}
		index += cursor
		end := index + len(value)
		if workflowParameterTokenBoundary(text, index, end, kind) &&
			workflowParameterReplacementAllowed(text, index, end, value, kind) {
			builder.WriteString(text[cursor:index])
			builder.WriteString(placeholder)
			changed = true
			cursor = end
			continue
		}
		builder.WriteString(text[cursor:end])
		cursor = end
	}
	return builder.String(), changed
}

func workflowParameterReplacementAllowed(text string, start, end int, value, kind string) bool {
	if kind != WorkflowParameterKindBranch {
		return true
	}
	if workflowBranchValueUnambiguous(value) {
		return true
	}
	return workflowBranchContext(text, start, end)
}

// workflowBranchValueUnambiguous 判断分支名是否自带 git ref 分隔符。带分隔符
// 的值（feature/login、release-1.2）几乎不会出现在散文或文件名里，可以直接替换。
func workflowBranchValueUnambiguous(value string) bool {
	return strings.ContainsAny(value, "./-")
}

var workflowBranchContextKeywords = []string{
	"branches", "branch", "checkout", "switch", "refs", "ref", "head",
	"分支", "检出", "切到", "切换",
}

// workflowBranchContext 要求常见单词型分支名（main/dev/trunk）紧邻 git 语境。
func workflowBranchContext(text string, start, end int) bool {
	return workflowBranchKeywordBefore(text[:start]) || workflowBranchKeywordAfter(text[end:])
}

func workflowBranchKeywordBefore(prefix string) bool {
	prefix = strings.TrimRightFunc(prefix, workflowBranchContextTrimmer)
	lower := strings.ToLower(prefix)
	for _, keyword := range workflowBranchContextKeywords {
		if strings.HasSuffix(lower, keyword) {
			return true
		}
	}
	return false
}

func workflowBranchKeywordAfter(suffix string) bool {
	suffix = strings.TrimLeftFunc(suffix, workflowBranchContextTrimmer)
	lower := strings.ToLower(suffix)
	for _, keyword := range workflowBranchContextKeywords {
		if !strings.HasPrefix(lower, keyword) {
			continue
		}
		// 英文关键词要求词边界，避免 branch 命中 branchless 这类单词。
		if keyword[0] < utf8.RuneSelf && len(suffix) > len(keyword) {
			if next, _ := utf8.DecodeRuneInString(suffix[len(keyword):]); unicode.IsLetter(next) {
				continue
			}
		}
		return true
	}
	return false
}

func workflowBranchContextTrimmer(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ':', '"', '\'', '`', '(', ')', '[', ']', '<', '>', '=',
		'，', '：', '「', '」', '『', '』', '。', '、':
		return true
	}
	return false
}

func workflowParameterTokenBoundary(text string, start, end int, kind string) bool {
	if start > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:start])
		if workflowParameterTokenRune(r) {
			return false
		}
		if kind == WorkflowParameterKindBranch && workflowBranchSeparator(r) {
			// 分隔符紧跟在单词后（path/main）时属于命令的一部分，不能拆。
			if prev, _ := utf8.DecodeLastRuneInString(text[:start-size]); unicode.IsLetter(prev) || unicode.IsDigit(prev) {
				return false
			}
		}
	}
	if end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		if workflowParameterTokenRune(r) {
			return false
		}
		if kind == WorkflowParameterKindBranch && workflowBranchSeparator(r) {
			// 只有后面还接着单词（main.go / main-menu / main/sub）时才算
			// 分支 token 的内部；句末的 main. 仍应被识别为分支名。
			if next, _ := utf8.DecodeRuneInString(text[end+size:]); unicode.IsLetter(next) || unicode.IsDigit(next) {
				return false
			}
		}
	}
	return true
}

func workflowParameterTokenRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func workflowBranchSeparator(r rune) bool {
	return r == '.' || r == '-' || r == '/'
}

func workflowParameterNameToken(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			builder.WriteRune(r)
		} else {
			builder.WriteByte('_')
		}
	}
	name := strings.Trim(builder.String(), "_")
	if name == "" {
		return "value"
	}
	return name
}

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
