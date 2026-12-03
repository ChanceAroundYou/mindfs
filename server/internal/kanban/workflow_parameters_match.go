package kanban

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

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
