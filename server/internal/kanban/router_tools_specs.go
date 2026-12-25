package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type routerToolEnv struct {
	store     *TaskStore
	service   *Service
	brief     *SituationBrief
	collector *routerTurnCollector
	// transcripts 是 router_read_node_session 的读端口；nil 时该工具显式报错。
	transcripts RouterTranscriptReader
	// toolReplay 给 router_read_node_session 的进度视图提供已完成工具调用；
	// nil 时只报输出水位，不把「读不到工具」伪装成「没有工具」。
	toolReplay RouterToolCallReplayReader
	// worktreeFinisher 是收尾端口；nil 时 finish_worktree 显式报错。
	worktreeFinisher ActivityWorktreeFinisher
	// sessionMaintainer 是无损会话维护端口；nil 时相关工具显式报错。
	sessionMaintainer ActivitySessionMaintainer
	// sessionRepointer 是 Router 会话改目录端口；nil 时 repoint_session 显式报错。
	sessionRepointer ActivitySessionRepointer
	// workflows 是控制面 Workflow 目录；nil 时 inspect_workflow / edit_workflow 显式报错。
	workflows *WorkflowStore
	// readBoundary 是 Router 只读工具的授权与能力边界；nil 或未验证时固定只读工具默认关闭。
	readBoundary *RouterReadBoundary
	// readTarget 是已由可信服务侧验证过的项目级只读目标；非空时直接用于项目主对话
	// 只读回合，不要求 Task brief / 边界再次从任务上下文推导。
	readTarget *routerReadTarget
}

// RouterToolSurface 返回 canonical registry 的完整工具面（含 schema 与 handler）。
// api 侧的 SDK 绑定一致性测试与无效调用诊断用它对照名字；构造器不依赖 env 状态，
// 空 env 即可构造。
func RouterToolSurface() []RouterToolSpec { return (&routerToolEnv{}).tools() }

// tools 是 Router 的唯一工具注册表。每个构造器显式声明自己的 Name / Object /
// Action（派发用的 RouterActionKind，只读工具用语义动词）；不存在旧名 alias，
// 旧名称一律解析不到（G-WTM canonical surface）。
//
// 工具面按对象组织（Plan 2026-12-19 §24 三）：task / workflow / runflow / node /
// user（交互）+ 只读检查。旧的分发、恢复、维护类工具已并入对应对象工具。
func (e *routerToolEnv) tools() []RouterToolSpec {
	tools := []RouterToolSpec{
		// workflow（静态定义，控制面）
		e.listWorkflowsTool(),
		e.inspectWorkflowTool(),
		e.saveWorkflowTool(),
		e.requestSaveWorkflowTool(),
		// runflow（一次运行的可变快照）
		e.inspectRunflowTool(),
		e.pauseTaskTool(),
		e.runWorkflowTool(),
		e.routerPatchRunTool(),
		// task
		e.inspectTaskTool(),
		e.renameTaskTool(),
		e.completeTaskTool(),
		e.archiveTaskTool(RouterActionArchiveTask, "归档当前已完成或取消的任务，并标记相关会话。"),
		e.archiveTaskTool(RouterActionUnarchiveTask, "取消当前任务归档，不恢复任务执行或会话。"),
		e.scheduleCheckTool(),
		// 资源（任务工作区）
		e.inspectWorktreeTool(),
		e.manageWorktreeTool(),
		e.finishWorktreeTool(),
		// 只读边界（2c）：授权根内的固定只读操作，禁止任意命令与写入
		e.readFileTool(),
		e.readGitDiffTool(),
		e.readLogTool(),
		e.readResourceTool(),
		// node
		e.inspectNodeTool(),
		e.readSessionTool(),
		e.sendToNodeTool(),
		e.answerTool(),
		e.setNodeModelTool(),
		e.setNodeSessionTool(),
		// user（交互）
		e.sayTool(),
		e.askUserTool(),
		e.silentTool(),
		e.createApprovalTool(),
	}
	// 监管工具只要实例开着监管就出现，与本轮有没有观测块无关（S1/S2）。
	return withRouterToolMetadata(append(tools, e.supervisionTools()...))
}

func withRouterToolMetadata(tools []RouterToolSpec) []RouterToolSpec {
	for i := range tools {
		tools[i].Mutability = RouterToolMutability(tools[i].Class)
	}
	return tools
}

var routerToolObjects = map[RouterToolObject]bool{
	RouterToolTask: true, RouterToolWorkflow: true, RouterToolRunflow: true,
	RouterToolNode: true, RouterToolUser: true,
}

func validateRouterToolMetadata(tool RouterToolSpec) error {
	if tool.Name == "" || tool.Description == "" || tool.Handler == nil {
		return fmt.Errorf("incomplete tool metadata")
	}
	if tool.Object == "" || tool.Mutability == "" || tool.Action == "" {
		return fmt.Errorf("missing object, mutability, or action metadata")
	}
	if !routerToolObjects[tool.Object] {
		return fmt.Errorf("tool %s has unknown object %q", tool.Name, tool.Object)
	}
	if tool.Destructive && tool.Mutability != RouterToolMutable {
		return fmt.Errorf("destructive tool must be mutable")
	}
	if tool.RequiresSupervision && tool.Mutability != RouterToolMutable {
		return fmt.Errorf("supervision requirement only applies to mutable tools")
	}
	return nil
}

func (e *routerToolEnv) sayTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_message_user",
		Object:      RouterToolUser,
		Action:      string(RouterActionSay),
		Description: "向用户回复一句话（不执行任务）。purpose=chat 是正常对话，progress 是进度说明，summary 是 Run 成功结算这一轮的结果总结（同时写入任务结果摘要）。severity 标注紧急程度（info/warning/error），用于需要用户主动关注、而不是顺口一提的事项。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"body":     map[string]any{"type": "string", "minLength": 1},
			"purpose":  map[string]any{"type": "string", "enum": []string{"chat", "progress", "summary"}},
			"severity": map[string]any{"type": "string", "enum": []string{"info", "warning", "error"}, "description": "给了 severity 就是提请注意的说明（落库带紧急度），不是普通回复"},
		}, []string{"body"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Body     string `json:"body"`
				Purpose  string `json:"purpose"`
				Severity string `json:"severity"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", errors.New("body required")
			}
			// 当前回合的投递在工具收集结束后才执行，不能提前给用户回执。
			if e.brief != nil && e.brief.Task.Status == StatusRunning && (strings.Contains(body, "已送达执行节点") || strings.Contains(body, "已送达节点")) && !strings.Contains(body, "未确认") && !strings.Contains(body, "是否") {
				return "", errors.New("无法确认本轮投递；请用 router_send_to_node 转交，不要提前报告送达")
			}
			if severity := strings.TrimSpace(args.Severity); severity != "" {
				switch severity {
				case "info", "warning", "error":
				default:
					return "", fmt.Errorf("invalid severity %q (want info|warning|error)", severity)
				}
				return e.record(RouterAction{
					Kind: RouterActionNotifyUser, MessageUser: true,
					Body:     body,
					Severity: severity,
				})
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
			return e.record(RouterAction{Kind: RouterActionSay, Body: body, Purpose: purpose, MessageUser: true})
		},
	}
}

func (e *routerToolEnv) runWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_start_runflow",
		Object:      RouterToolRunflow,
		Action:      string(RouterActionRunWorkflow),
		Description: "为任务启动一次执行。workflow_id 必须来自可用 workflow 清单（router_list_workflows 或 router_inspect_workflow）；也可以直接给 graph 起草一张临时 workflow（项目内、免批，不进目录）；两者都不给则启动内置单节点执行（普通 agent 回合，可读文件改代码，此时 body 必填）。有活动执行时禁止调用。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"workflow_id": map[string]any{"type": "string", "minLength": 1, "description": "可用清单里的 workflow id；与 graph 二选一；都不给 = 内置单节点执行"},
			"version_id":  map[string]any{"type": "string"},
			"graph": map[string]any{
				"type":        "object",
				"description": "临时 workflow：nodes（id/kind/params）+ edges（from/to）。最多 12 个节点，结构按编辑器同一套规则校验。agent 节点的 params.agent 可省略（默认 claude）。可给 defaults.model 设整张图的默认模型（节点 params.model 优先）",
			},
			"body": map[string]any{"type": "string", "minLength": 1, "description": "内置单节点执行时交给 agent 的指令；给 workflow_id/graph 时不需要"},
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
				Body        string              `json:"body"`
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
			body := strings.TrimSpace(args.Body)
			reason := truncateRouterText(args.Reason, 500)
			if workflowID == "" && versionID == "" && args.Graph == nil {
				// 内置单节点执行：不给 workflow 也不给临时图时走主会话 agent 回合。
				if body == "" {
					return "", errors.New("built-in execution requires body (the instruction for the agent)")
				}
				return e.recordStart(RouterAction{
					Kind:   RouterActionMessageAgent,
					Body:   body,
					Reason: reason,
				})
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
				Reason:      reason,
			}
			if args.Graph != nil {
				graph, err := sanitizeRouterGraph(args.Graph)
				if err != nil {
					return "", err
				}
				if err := e.checkNodeParamEnums(graph); err != nil {
					return "", err
				}
				action.Graph = graph
				return e.recordStart(action)
			}
			// workflow 可用性按真实目录判定（knowsWorkflow）：事件回合的 brief 不附
			// 目录，但目录在库里，任何回合同等可查；条目不存在才如实报错。
			if !e.knowsWorkflow(workflowID) {
				return "", fmt.Errorf("workflow %q is not available for this task", workflowID)
			}
			return e.recordStart(action)
		},
	}
}

func (e *routerToolEnv) saveWorkflowTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_edit_workflow",
		Object: RouterToolWorkflow,
		Action: string(RouterActionSaveWorkflow),
		Description: "编辑 workflow 静态定义：所有保存都落一张待批准卡，用户在任务详情批准后才写入目录；" +
			"批准绑定请求时的 revision，条目被改过则批准失效、须重新发起。原地保存必须带 base_revision（inspect_workflow 返回的 revision）；" +
			"graph 与 base_workflow_id 二选一（后者从既有条目派生一份新条目副本，不改来源条目）。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"workflow_id": map[string]any{"type": "string", "minLength": 1, "description": "目录里的条目 id（小写短横线）"},
			"name":        map[string]any{"type": "string", "description": "展示名"},
			"scope":       map[string]any{"type": "string", "enum": []string{WorkflowScopeProject, WorkflowScopeGlobal}},
			"graph":       map[string]any{"type": "object", "description": "要保存的图（与 base_workflow_id 二选一）。agent 节点的 params.agent 可省略（默认 claude）。可给 defaults.model 设整张图的默认模型（节点 params.model 优先）"},
			"base_revision": map[string]any{
				"type": "string", "description": "原地保存的 CAS 令牌：inspect_workflow 返回的 revision；批准绑定这一版，条目被改过则批准失效",
			},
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
				BaseRevision   string              `json:"base_revision"`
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
				return "", errors.New("edit_workflow requires graph or base_workflow_id")
			}
			baseRevision := strings.TrimSpace(args.BaseRevision)
			if baseRevision != "" && args.Graph == nil {
				return "", errors.New("base_revision is an in-place save: give the full graph, not base_workflow_id")
			}
			scope := strings.TrimSpace(args.Scope)
			switch scope {
			case "":
				scope = WorkflowScopeProject
			case WorkflowScopeProject, WorkflowScopeGlobal:
			default:
				return "", fmt.Errorf("scope must be %q or %q", WorkflowScopeProject, WorkflowScopeGlobal)
			}
			if baseID != "" && !e.knowsWorkflow(baseID) {
				return "", fmt.Errorf("workflow %q is not available to derive from", baseID)
			}
			action := RouterAction{
				Kind:         RouterActionSaveWorkflow,
				WorkflowID:   workflowID,
				WorkflowName: strings.TrimSpace(args.Name),
				Scope:        scope,
				DerivedFrom:  baseID,
				BaseRevision: baseRevision,
				Reason:       truncateRouterText(args.Reason, 500),
			}
			if args.Graph != nil {
				graph, err := sanitizeRouterGraph(args.Graph)
				if err != nil {
					return "", err
				}
				if err := e.checkNodeParamEnums(graph); err != nil {
					return "", err
				}
				action.Graph = graph
			}
			return e.record(action)
		},
	}
}

func (e *routerToolEnv) askUserTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_ask_user",
		Object:      RouterToolUser,
		Action:      string(RouterActionAskUser),
		Description: "向用户提出新问题（结论先说、提问在后）：question 是问题，options 可选（2–4 个具体选项）。Router 不能回答自己的提问，也不能撤回；挂起的问题只能由用户提交回答。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"question": map[string]any{"type": "string", "minLength": 1},
			"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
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
			if len(args.Answers) > 0 {
				return "", errors.New("ask_user cannot answer a question; only the user answers Router questions")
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
		Name:        "router_stay_silent",
		Object:      RouterToolUser,
		Action:      string(RouterActionSilent),
		Description: "确实无需回复时使用。reason 会落库供审计。",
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

func (e *routerToolEnv) scheduleCheckTool() RouterToolSpec {
	return RouterToolSpec{Name: "router_schedule_check", Object: RouterToolTask, Action: "schedule_check", Class: RouterToolWrite,
		Description: "预约一次任务检查。at 为未来 RFC3339 时间，reason 为检查事项。",
		InputSchema: objectSchema(map[string]any{"at": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}}, []string{"at", "reason"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct{ At, Reason string }
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", err
			}
			at, err := time.Parse(time.RFC3339, args.At)
			reason := strings.TrimSpace(args.Reason)
			if err != nil || at.Unix() <= time.Now().Unix() || reason == "" || len(reason) > 1024 {
				return "", errors.New("expected future RFC3339 at and nonempty reason (max 1024 bytes)")
			}
			if e.store == nil || e.brief == nil {
				return "", errors.New("missing task context")
			}
			task := e.brief.Task
			payload, err := json.Marshal(map[string]any{"due": at.Unix(), "excerpt": reason})
			if err != nil {
				return "", err
			}
			key := fmt.Sprintf("check:%d:%s", at.Unix(), reason)
			ev, _, err := NewRouterStore(e.store.db).InsertEvent(ctx, RouterEvent{
				RootID: task.RootID, TaskID: task.ID, Kind: RouterEventScheduledCheck, InstanceKey: key,
				TurnID: routerEventTurnID(task.ID, RouterEventScheduledCheck, key), PayloadJSON: string(payload),
			})
			if err != nil {
				return "", err
			}
			return ev.ID, nil
		}}
}
