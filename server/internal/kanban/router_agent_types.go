package kanban

import (
	"context"
	"encoding/json"
)

// Router 回合与工具类型的落点。router_types.go 已接近 500 行硬线，这里承接
// Agent 结果、工具白名单与预留的 ModelPolicy；RouterAgentRequest 因锚点仍留在
// router_types.go。

type RouterTurnMeta struct {
	Model                             string
	PromptHash                        string
	FinalText                         string
	LatencyMS                         int
	PromptTokens                      int
	CompletionTokens                  int
	UsageReported                     bool
	CacheReadTokens, CacheWriteTokens *int
}

type RouterAgentResult struct {
	SessionKey string
	FinalText  string
	Meta       RouterTurnMeta
	// ConfigDir/Cwd 由 agent 适配层回填，供 router_sessions 诊断；
	// kanban 层不知道账户目录布局。
	ConfigDir string
	Cwd       string
}

type RouterAgent interface {
	RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error)
	CloseRouterSession(ctx context.Context, rootID, sessionKey string) error
}

// ---- Tool ----

type RouterToolClass string

const (
	RouterToolRead  RouterToolClass = "read"
	RouterToolWrite RouterToolClass = "write"
)

type RouterToolObject string

type RouterToolMutability string

const (
	RouterToolTask     RouterToolObject = "task"
	RouterToolWorkflow RouterToolObject = "workflow"
	RouterToolRunflow  RouterToolObject = "runflow"
	RouterToolNode     RouterToolObject = "node"
	RouterToolUser     RouterToolObject = "user"
)

const (
	RouterToolReadOnly RouterToolMutability = "read"
	RouterToolMutable  RouterToolMutability = "write"
)

type RouterToolSpec struct {
	Name                string
	Description         string
	InputSchema         map[string]any
	Class               RouterToolClass
	Object              RouterToolObject
	Mutability          RouterToolMutability
	Action              string
	RequiresSupervision bool
	Destructive         bool
	// Handler 必须对 read 工具直接执行、对 write 工具只记录动作并返回
	// {"status":"recorded","seq":N}。handler 不依赖 SDK 类型。
	Handler func(ctx context.Context, args json.RawMessage) (string, error)
}

type RouterToolPolicy struct {
	AllowedTools    []string
	DisallowedTools []string
	DenyByDefault   bool
}

// RouterNamedToolPrefix 是进程内 MCP server 暴露给 CLI 的工具名前缀。
const RouterNamedToolPrefix = "mcp__mindfs_router__"

// DefaultRouterToolPolicy 是 Router 会话的唯一工具白名单：只允许进程内
// Router MCP 工具，其它一切（文件、Shell、网络、子代理、原生提问）默认拒绝。
func DefaultRouterToolPolicy() RouterToolPolicy {
	return RouterToolPolicy{
		AllowedTools: []string{RouterNamedToolPrefix + "*"},
		DisallowedTools: []string{
			"Bash", "Read", "Write", "Edit", "MultiEdit", "Glob", "Grep",
			"WebFetch", "WebSearch", "Task", "AskUserQuestion", "TodoWrite",
			"NotebookEdit",
		},
		DenyByDefault: true,
	}
}

// ---- ModelPolicy（预留，P1 不实现） ----

type ModelPolicy interface {
	SelectRouterModel(ctx context.Context, task Task, trigger RouterTrigger) (string, error)
}
