package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type routerToolEnv struct {
	store     *TaskStore
	brief     *SituationBrief
	collector *routerTurnCollector
	// transcripts 是 router_read_session 的读端口；nil 时该工具显式报错。
	transcripts RouterTranscriptReader
	// toolReplay 给 router_read_session 的进度视图提供已完成工具调用；
	// nil 时只报输出水位，不把「读不到工具」伪装成「没有工具」。
	toolReplay RouterToolCallReplayReader
	// worktreeFinisher 是收尾端口；nil 时 finish_worktree 显式报错。
	worktreeFinisher ActivityWorktreeFinisher
	// sessionMaintainer 是无损会话维护端口；nil 时相关工具显式报错。
	sessionMaintainer ActivitySessionMaintainer
	// sessionRepointer 是 Router 会话改目录端口；nil 时 repoint_session 显式报错。
	sessionRepointer ActivitySessionRepointer
}

func (e *routerToolEnv) tools() []RouterToolSpec {
	tools := []RouterToolSpec{
		e.inspectRunTool(),
		e.inspectRunGraphTool(),
		e.readSessionTool(),
		e.sayTool(),
		e.renameTaskTool(),
		e.runWorkflowTool(),
		e.messageAgentTool(),
		e.askUserTool(),
		e.silentTool(),
		e.deliverTool(),
		e.settleDirectReplyTool(),
		e.sendToNodeTool(),
		e.answerTool(),
		e.completeTaskTool(),
		e.recordAcceptanceTool(),
		e.setNodeModelTool(),
		e.setNodeSessionTool(),
		e.skipNodeTool(),
		e.routerPatchRunTool(),
		e.finishWorktreeTool(),
		e.sessionMaintenanceTool(),
		e.repointSessionTool(),
		e.saveWorkflowTool(),
		e.requestSaveWorkflowTool(),
		e.createApprovalTool(),
		// 执行层暂停/恢复不依赖 supervision 开关：事实看 Execution 快照，
		// 合法性由 Service.Pause/Resume 的状态机兜底。
		e.pauseTaskTool(),
		e.resumeTaskTool(),
	}
	// 监管工具只要实例开着监管就出现，与本轮有没有观测块无关（S1/S2）。
	return withRouterToolMetadata(append(tools, e.supervisionTools()...))
}

func withRouterToolMetadata(tools []RouterToolSpec) []RouterToolSpec {
	result := make([]RouterToolSpec, 0, len(tools)+8)
	for i := range tools {
		legacyName := tools[i].Name
		canonicalName := canonicalRouterToolName(legacyName)
		tools[i].Name = canonicalName
		tools[i].Mutability = RouterToolMutability(tools[i].Class)
		tools[i].Object = routerToolObject(canonicalName)
		tools[i].Action = strings.TrimPrefix(canonicalName, "router_")
		tools[i].RequiresSupervision = tools[i].Mutability == RouterToolMutable && tools[i].Object == RouterToolNode
		tools[i].Destructive = isDestructiveRouterTool(canonicalName)
		result = append(result, tools[i])
		if canonicalName != legacyName {
			alias := tools[i]
			alias.Name = legacyName
			result = append(result, alias)
		}
	}
	return result
}

func canonicalRouterToolName(name string) string {
	aliases := map[string]string{
		"router_run_workflow":      "router_start_workflow",
		"router_resume_run":        "router_resume_workflow",
		"router_patch_run":         "router_patch_workflow",
		"router_inspect_run":       "router_inspect_workflow",
		"router_inspect_run_graph": "router_inspect_workflow_graph",
		"router_read_session":      "router_read_node_session",
		"router_say":               "router_message_user",
		"router_silent":            "router_stay_silent",
	}
	if canonical, ok := aliases[name]; ok {
		return canonical
	}
	return name
}

func validateRouterToolMetadata(tool RouterToolSpec) error {
	if tool.Name == "" || tool.Description == "" || tool.Handler == nil {
		return fmt.Errorf("incomplete tool metadata")
	}
	if tool.Object == "" || tool.Mutability == "" || tool.Action == "" {
		return fmt.Errorf("missing object, mutability, or action metadata")
	}
	if tool.Destructive && tool.Mutability != RouterToolMutable {
		return fmt.Errorf("destructive tool must be mutable")
	}
	if tool.RequiresSupervision && tool.Mutability != RouterToolMutable {
		return fmt.Errorf("supervision requirement only applies to mutable tools")
	}
	return nil
}

func isDestructiveRouterTool(name string) bool {
	return strings.Contains(name, "cancel") || strings.Contains(name, "teardown")
}

func routerToolObject(name string) RouterToolObject {
	switch {
	case strings.Contains(name, "task"):
		return RouterToolTask
	case strings.Contains(name, "worktree"):
		return RouterToolWorktree
	case strings.Contains(name, "node"), strings.Contains(name, "session"):
		return RouterToolNode
	case strings.Contains(name, "user"), strings.Contains(name, "approval"), name == "router_say", name == "router_silent":
		return RouterToolUser
	default:
		return RouterToolWorkflow
	}
}

func (e *routerToolEnv) sayTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_say",
		Description: "向用户回复一句话（不执行任务）。purpose=chat 是正常对话，progress 是进度说明，summary 是 Run 成功结算这一轮的结果总结（同时写入任务结果摘要）。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"body":    map[string]any{"type": "string", "minLength": 1},
			"purpose": map[string]any{"type": "string", "enum": []string{"chat", "progress", "summary"}},
		}, []string{"body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Body    string `json:"body"`
				Purpose string `json:"purpose"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", errors.New("body required")
			}
			purpose := strings.TrimSpace(args.Purpose)
			if purpose == "" {
				purpose = "chat"
				// 运行期事件回合的 say 是进度汇报，不是对话；默认 progress。
				if isRuntimeEventBrief(e.brief) {
					purpose = "progress"
				}
			}
			switch purpose {
			case "chat", "progress", "summary":
			default:
				return "", fmt.Errorf("invalid purpose %q", purpose)
			}
			return e.record(RouterAction{Kind: RouterActionSay, Body: body, Purpose: purpose})
		},
	}
}

func (e *routerToolEnv) runWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_run_workflow",
		Description: "为任务启动一次 workflow 执行。workflow_id 必须来自 brief.workflows；也可以直接给 graph 起草一张临时 workflow（项目内、免批，不进目录）。两者只能二选一。有活动执行时禁止调用。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"workflow_id": map[string]any{"type": "string", "minLength": 1},
			"version_id":  map[string]any{"type": "string"},
			"graph": map[string]any{
				"type":        "object",
				"description": "临时 workflow：nodes（id/kind/params）+ edges（from/to）。最多 12 个节点，结构按编辑器同一套规则校验。agent 节点的 params.agent 可省略（默认 claude）。可给 defaults.model 设整张图的默认模型（节点 params.model 优先）",
			},
			"session_mode": map[string]any{
				"type": "string", "enum": []string{RouterSessionModeNew, RouterSessionModeContinue},
				"description": "new（默认）= 这一轮开一段新会话；continue = 接续任务最近在用的会话",
			},
			"reason": map[string]any{"type": "string"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				WorkflowID  string              `json:"workflow_id"`
				VersionID   string              `json:"version_id"`
				Graph       *WorkflowDefinition `json:"graph"`
				SessionMode string              `json:"session_mode"`
				Reason      string              `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			workflowID := strings.TrimSpace(args.WorkflowID)
			versionID := strings.TrimSpace(args.VersionID)
			if args.Graph != nil && (workflowID != "" || versionID != "") {
				return "", errors.New("give either graph or workflow_id/version_id, not both")
			}
			sessionMode := strings.TrimSpace(args.SessionMode)
			switch sessionMode {
			case "":
				sessionMode = RouterSessionModeNew
			case RouterSessionModeNew, RouterSessionModeContinue:
			default:
				return "", fmt.Errorf("session_mode must be %q or %q", RouterSessionModeNew, RouterSessionModeContinue)
			}
			action := RouterAction{
				Kind:        RouterActionRunWorkflow,
				WorkflowID:  workflowID,
				VersionID:   versionID,
				SessionMode: sessionMode,
				Reason:      truncateRouterText(args.Reason, 500),
			}
			if args.Graph != nil {
				graph, err := sanitizeRouterGraph(args.Graph)
				if err != nil {
					return "", err
				}
				action.Graph = graph
				return e.record(action)
			}
			if workflowID == "" {
				return "", errors.New("run_workflow requires workflow_id, version_id or graph")
			}
			// 运行期事件回合的 brief 不带 workflow 目录（T8 有意置空：事件回合本来
			// 就禁止开新执行）。这里不再按目录拒绝，否则模型看到的是「没有这个
			// workflow」而不是「运行期不许跑 workflow」；统一交给运行期白名单。
			if !isRuntimeEventBrief(e.brief) && !briefHasWorkflow(e.brief, workflowID) {
				return "", fmt.Errorf("workflow %q is not available for this task", workflowID)
			}
			return e.record(action)
		},
	}
}

func (e *routerToolEnv) saveWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name: "router_save_workflow",
		Description: "把一张 workflow 固化进目录。项目级新条目直接生效；全局条目或修改已有条目会先落一张待批准卡，" +
			"由用户在任务详情里批准后生效。graph 与 base_workflow_id 二选一（后者从既有条目派生一份副本，不改来源条目）。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"workflow_id": map[string]any{"type": "string", "minLength": 1, "description": "目录里的条目 id（小写短横线）"},
			"name":        map[string]any{"type": "string", "description": "展示名"},
			"scope":       map[string]any{"type": "string", "enum": []string{WorkflowScopeProject, WorkflowScopeGlobal}},
			"graph":       map[string]any{"type": "object", "description": "要固化的图（与 base_workflow_id 二选一）。agent 节点的 params.agent 可省略（默认 claude）。可给 defaults.model 设整张图的默认模型（节点 params.model 优先）"},
			"base_workflow_id": map[string]any{
				"type": "string", "description": "从目录里这一版派生（复制它的图；可再用 graph 覆盖）",
			},
			"reason": map[string]any{"type": "string"},
		}, []string{"workflow_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				WorkflowID     string              `json:"workflow_id"`
				Name           string              `json:"name"`
				Scope          string              `json:"scope"`
				Graph          *WorkflowDefinition `json:"graph"`
				BaseWorkflowID string              `json:"base_workflow_id"`
				Reason         string              `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			workflowID := strings.TrimSpace(args.WorkflowID)
			if workflowID == "" {
				return "", errors.New("workflow_id required")
			}
			baseID := strings.TrimSpace(args.BaseWorkflowID)
			if args.Graph != nil && baseID != "" {
				return "", errors.New("give either graph or base_workflow_id, not both")
			}
			if args.Graph == nil && baseID == "" {
				return "", errors.New("save_workflow requires graph or base_workflow_id")
			}
			scope := strings.TrimSpace(args.Scope)
			switch scope {
			case "":
				scope = WorkflowScopeProject
			case WorkflowScopeProject, WorkflowScopeGlobal:
			default:
				return "", fmt.Errorf("scope must be %q or %q", WorkflowScopeProject, WorkflowScopeGlobal)
			}
			if baseID != "" && !briefHasWorkflow(e.brief, baseID) {
				return "", fmt.Errorf("workflow %q is not available to derive from", baseID)
			}
			action := RouterAction{
				Kind:         RouterActionSaveWorkflow,
				WorkflowID:   workflowID,
				WorkflowName: strings.TrimSpace(args.Name),
				Scope:        scope,
				DerivedFrom:  baseID,
				Reason:       truncateRouterText(args.Reason, 500),
			}
			if args.Graph != nil {
				graph, err := sanitizeRouterGraph(args.Graph)
				if err != nil {
					return "", err
				}
				action.Graph = graph
			}
			return e.record(action)
		},
	}
}

func (e *routerToolEnv) messageAgentTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_message_agent",
		Description: "把任务交给任务主会话的普通 agent 回合（可读文件、改代码）。有活动执行时禁止调用。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"body":   map[string]any{"type": "string", "minLength": 1},
			"reason": map[string]any{"type": "string"},
		}, []string{"body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Body   string `json:"body"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", errors.New("body required")
			}
			return e.record(RouterAction{
				Kind:   RouterActionMessageAgent,
				Body:   body,
				Reason: truncateRouterText(args.Reason, 500),
			})
		},
	}
}

func (e *routerToolEnv) askUserTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_ask_user",
		Description: "两种用法，别混：①发新提问卡——信息不足或有风险时向用户提问（可与一个 router_say 同轮，结论先说提问在后），question/options 是问题与选项；②关掉开着的卡——本轮 brief.pending_question 非空、且你能替用户拍板（有依据的执行细节）时，给 answers（q_0/q_1… → 答案，取自 pending_question.options 里的选项原文）并在同轮继续执行/监管动作，系统以 answered_by=router 关卡并落绑定留言。两用法都带则拒绝。发卡仍不能与执行/监管动作同轮（提问与开工混在一轮用户会误判），关卡可以。worker 收尾的备选先判断能否代答：有依据的执行细节能判断的先直接回答，只有缺少依据或命中用户偏好/不可逆/额度权限类边界时才整理成 2–4 个具体 options 转成提问。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"question": map[string]any{"type": "string", "minLength": 1},
			"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"answers":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Question string            `json:"question"`
				Options  []string          `json:"options"`
				Answers  map[string]string `json:"answers"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			// 关卡分支：answers 非空 → 回答 brief 里开着的那张卡。
			answers := make(map[string]string, len(args.Answers))
			for k, v := range args.Answers {
				if v = strings.TrimSpace(v); v != "" {
					answers[strings.TrimSpace(k)] = v
				}
			}
			if len(answers) > 0 {
				if e == nil || e.brief == nil || e.brief.PendingQuestion == nil {
					return "", errors.New("没有开着的提问卡可答：brief.pending_question 为空")
				}
				return e.record(RouterAction{
					Kind:           RouterActionAskUser,
					Answers:        answers,
					AnsweredCardID: e.brief.PendingQuestion.ActivityID,
				})
			}
			question := strings.TrimSpace(args.Question)
			if question == "" {
				return "", errors.New("question required")
			}
			options := make([]string, 0, len(args.Options))
			for _, option := range args.Options {
				if option = strings.TrimSpace(option); option != "" {
					options = append(options, option)
				}
			}
			return e.record(RouterAction{Kind: RouterActionAskUser, Question: question, Options: options})
		},
	}
}

func (e *routerToolEnv) silentTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_silent",
		Description: "确实无需回复时使用。必须单独使用；reason 会落库供审计。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"reason": map[string]any{"type": "string"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(raw, &args)
			reason := strings.TrimSpace(args.Reason)
			if reason == "" {
				reason = "no action"
			}
			return e.record(RouterAction{Kind: RouterActionSilent, Reason: reason})
		},
	}
}

func (e *routerToolEnv) deliverTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_deliver_to_active_run",
		Description: "把用户留言转交给活动 Agent 节点；由运行层在该节点回合结束后按 FIFO 投递。多个节点同时活动时必须用 node_id 指定一个目标，或 broadcast=true 显式广播；不写目标只兼容恰好一个活动节点的情形。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"body":      map[string]any{"type": "string", "minLength": 1},
			"reason":    map[string]any{"type": "string"},
			"node_id":   map[string]any{"type": "string", "description": "目标节点的图内 ID；只能选当前活动 Agent 节点之一"},
			"broadcast": map[string]any{"type": "boolean", "description": "显式投递给全部活动 Agent 节点；与 node_id 互斥"},
		}, []string{"body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Body      string `json:"body"`
				Reason    string `json:"reason"`
				NodeID    string `json:"node_id"`
				Broadcast bool   `json:"broadcast"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", errors.New("body required")
			}
			if err := e.deliverTargetError(args.NodeID, args.Broadcast); err != nil {
				return "", err
			}
			return e.record(RouterAction{
				Kind:      RouterActionDeliver,
				Body:      body,
				NodeID:    strings.TrimSpace(args.NodeID),
				Broadcast: args.Broadcast,
				Reason:    truncateRouterText(args.Reason, 500),
			})
		},
	}
}
