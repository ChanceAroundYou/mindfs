package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 监管写入工具的暴露条件：实例开着监管（mode != off）时，四个工具名在**每一轮**
// 都暴露，不管这一轮有没有观测块。
//
// 原因是会话级的：Router 会话只在 OpenSession 时把工具注册给 CLI，之后的回合只能
// 按名字换 handler（api/router_runtime.go 的 routerToolBindings）。事件回合再追加
// 的工具模型根本看不到 —— 隔离实例实测 2026-11-20：用户留言回合开出来的会话，到
// run_failed 回合里模型直接回「当前会话里没有可用的重试工具」。所以名字固定，
// 形状与可执行性由 handler 在调用时按本轮观测判断。

func (e *routerToolEnv) supervisionTools() []RouterToolSpec {
	if e == nil {
		return nil
	}
	// 工具名必须每轮稳定（会话里同名工具重复声明会打断缓存）；有没有观测由
	// 各 handler 用 errNoSupervisionTurn 拒绝，而不是靠不暴露名字来实现。
	obs := e.supervisionObservation()
	return []RouterToolSpec{
		e.resumeNodeTool(obs),
		e.reconcileNodeStateTool(obs),
		e.cancelNodeTool(obs),
		e.interruptNodeTool(obs),
	}
}

// supervisionObservation 返回本轮的观测块；没有观测（本回合无 Run/直连回复）
// 时返回 nil，各 handler 据此拒绝调用。mode=off 也有观测，不再是拒绝理由。
func (e *routerToolEnv) supervisionObservation() *SupervisionObservation {
	if e == nil || e.brief == nil {
		return nil
	}
	if e.brief.Supervision != nil {
		return e.brief.Supervision
	}
	return e.lazySupervisionObservation()
}

// lazySupervisionObservation builds the observation on demand for ordinary
// turns whose brief was not tagged as a supervision turn. Tool authority must
// not depend on the event source or turn type, so any turn bound to a task/run
// can inspect and operate on that run.
func (e *routerToolEnv) lazySupervisionObservation() *SupervisionObservation {
	if e.store == nil || e.service == nil {
		return nil
	}
	taskID := strings.TrimSpace(e.brief.Task.ID)
	if taskID == "" {
		return nil
	}
	runID := ""
	if e.brief.EventRun != nil {
		runID = e.brief.EventRun.ID
	}
	if runID == "" && e.brief.LatestRun != nil {
		runID = e.brief.LatestRun.ID
	}
	ctx := context.Background()
	if runID == "" {
		// 事件回合的 brief 不挂 LatestRun，但任务的当前 Run 就是管理动作的事实
		// 目标：按任务事实找 Run，而不是按回合来源拒绝。
		if run, err := e.store.RunflowForTask(ctx, taskID); err == nil && run != nil {
			runID = run.ID
		}
	}
	if runID == "" {
		return nil
	}
	task, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return nil
	}
	run, err := e.store.RunflowByID(ctx, runID)
	if err != nil || run == nil || run.TaskID != taskID {
		return nil
	}
	return e.service.supervisionObservation(ctx, e.store, task, run, time.Now())
}

// errNoSupervisionTurn 是「任务没有可监管的 Run」的统一拒绝文案：拒绝依据是
// 任务事实（没有 Runflow Run），不是回合来源或有没有监管块。
func errNoSupervisionTurn(name string) error {
	return fmt.Errorf("%s needs a workflow run to act on; this task has no runflow run", name)
}

func (e *routerToolEnv) resumeNodeTool(obs *SupervisionObservation) RouterToolSpec {
	description := "继续本轮节点或整轮执行。给 node_id 继续那个节点：失败默认续用原会话；取消需 restore=true；成功需 reopen=true；正在执行时不重复启动。" +
		"new 会开一个新会话；continue 会复用当前绑定会话，或复用 session_key 指定的同节点历史会话。" +
		"continue 只允许目标会话已经停止生成且属于本节点；会话仍在回复时请先用 interrupt_node 并等待节点状态更新。" +
		"若用户要求继续现有会话，只能选择 continue，也不能把 new 描述成沿用会话；新会话只会收到上一尝试的进度摘要。" +
		"unknown 节点必须先读会话或使用 brief 中的 progress 证据，确认旧尝试不会重复执行后再重试。" +
		"不给 node_id 则唤醒整轮 Run：让驱动重新检查并推进 ready 节点；所有节点都已 cancelled 的 Run 没有可推进的节点，此时应逐个 resume_node(restore=true)。"
	return RouterToolSpec{
		Name:        "router_resume_node",
		Object:      RouterToolNode,
		Action:      "resume_node",
		Description: description,
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id":      map[string]any{"type": "string", "minLength": 1, "description": "当前运行图节点 ID；不给 = 唤醒整轮 Run"},
			"restore":      map[string]any{"type": "boolean", "description": "显式恢复取消的节点"},
			"reopen":       map[string]any{"type": "boolean", "description": "显式重新打开已成功节点"},
			"session_mode": map[string]any{"type": "string", "enum": []string{RouterSessionModeNew, RouterSessionModeContinue}, "description": "默认续用已有绑定。new 开新会话，continue 续用绑定会话"},
			"session_key":  map[string]any{"type": "string", "description": "可选；session_mode=continue 时指定同一节点的历史会话"},
			"reason":       map[string]any{"type": "string", "description": "可选；写进重试账本或唤醒原因"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID      string `json:"node_id"`
				Restore     bool   `json:"restore"`
				Reopen      bool   `json:"reopen"`
				SessionMode string `json:"session_mode"`
				SessionKey  string `json:"session_key"`
				Reason      string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				// 整轮唤醒（原 resume_runflow 一档）：Run 还有未收尾节点时重新调度。
				if obs == nil {
					return "", errNoSupervisionTurn("router_resume_node")
				}
				if len(obs.OpenNodes) == 0 {
					return "", errors.New("resume_node needs at least one open node; open nodes: 0")
				}
				return e.record(RouterAction{
					Kind: RouterActionResumeRun,
					Body: truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
				})
			}
			if obs == nil {
				return "", errNoSupervisionTurn("router_resume_node")
			}
			sessionMode := strings.TrimSpace(args.SessionMode)
			if sessionMode != "" && sessionMode != RouterSessionModeNew && sessionMode != RouterSessionModeContinue {
				return "", fmt.Errorf("session_mode must be %q or %q", RouterSessionModeNew, RouterSessionModeContinue)
			}
			sessionKey := strings.TrimSpace(args.SessionKey)
			if sessionKey != "" && sessionMode != RouterSessionModeContinue {
				return "", errors.New("session_key requires session_mode=continue")
			}
			action := RouterAction{Reason: nodeID, SessionMode: sessionMode, BoundSessionKey: sessionKey,
				Body: truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit)}
			if row, ok := obs.resumeTargets[nodeID]; ok {
				// 严格工具适配器可能显式填入 continue。只允许保留原绑定，
				// 禁止切到历史会话或新建会话，随后仍由执行端复核节点快照。
				if args.Restore || args.Reopen || sessionKey != "" || (sessionMode != "" && sessionMode != RouterSessionModeContinue) {
					return "", errors.New("pending/skipped resume does not accept restore, reopen or session changes")
				}
				action.SessionMode = ""
				action.Kind = RouterActionResumeRun
				action.RunID = obs.RunID
				action.NodeID = nodeID
				action.RunflowNodeID = row
				return e.record(action)
			}
			if args.Restore && args.Reopen {
				return "", errors.New("restore and reopen cannot be combined")
			}
			for _, node := range obs.OpenNodes {
				if node.NodeID == nodeID && (node.Status == RunflowNodeRunning || node.Status == RunflowNodePending) && !args.Restore && !args.Reopen && sessionMode == "" {
					return `{"status":"already_active"}`, nil
				}
			}
			if args.Restore {
				if sessionMode != "" {
					return "", errors.New("restore cannot switch session")
				}
				for _, node := range obs.CancelledNodes {
					if node.NodeID == nodeID {
						action.Kind = RouterActionRestoreNode
						action.RunflowNodeID = node.RunflowNodeID
						return e.record(action)
					}
				}
				return "", fmt.Errorf("node %s is not cancelled", nodeID)
			}
			if args.Reopen {
				for _, node := range obs.CompletedNodes {
					if node.NodeID == nodeID {
						action.Kind = RouterActionRetryNode
						action.Reopen = true
						action.RunflowNodeID = node.RunflowNodeID
						return e.record(action)
					}
				}
				return "", fmt.Errorf("node %s is not a completed agent node", nodeID)
			}
			target, ok := supervisionFailedNode(obs, action)
			if !ok || target.Status == RunflowNodeSuccess {
				return "", fmt.Errorf("node %s cannot retry; use restore=true for cancelled or reopen=true for success", nodeID)
			}
			action.Kind = RouterActionRetryNode
			action.RunflowNodeID = target.RunflowNodeID
			return e.record(action)
		},
	}
}

func (e *routerToolEnv) cancelNodeTool(obs *SupervisionObservation) RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_cancel_node",
		Object:      RouterToolNode,
		Action:      "cancel_node",
		Destructive: true,
		Description: "取消本轮 Run 里一个不该继续的节点。已经开跑或排队的节点取消（保留 worktree 与会话，下游按跳过语义收敛）；" +
			"还没跑过的节点直接标记跳过（不启动 agent）。等待审批的 human_gate 节点不能取消（审批只能由人批准或驳回）。" +
			"最小够用原则：能停一个节点就别停整轮。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string", "minLength": 1, "description": "supervision.open_nodes[].node_id；还没跑过的节点也可点名（会被跳过）"},
			"reason":  map[string]any{"type": "string", "description": "可选；写进取消/跳过账本的原因"},
		}, []string{"node_id"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if obs == nil {
				return "", errNoSupervisionTurn("router_cancel_node")
			}
			nodeID := strings.TrimSpace(args.NodeID)
			if nodeID == "" {
				return "", fmt.Errorf("node_id required; open nodes: %s", supervisionOpenNodeList(obs))
			}
			var target *SupervisionNodeState
			for i := range obs.OpenNodes {
				if obs.OpenNodes[i].NodeID == nodeID {
					target = &obs.OpenNodes[i]
					break
				}
			}
			if target == nil {
				// 还没跑过的节点不在 open_nodes 里：走卡片闸门标记跳过。
				card, err := e.nodeAdminCard(nodeID)
				if err != nil {
					return "", err
				}
				if err := requireNodeAction(card, "cancel_node"); err != nil {
					return "", err
				}
				return e.record(RouterAction{
					Kind:   RouterActionSkipNode,
					NodeID: card.NodeID,
					Reason: strings.TrimSpace(args.Reason),
				})
			}
			return e.record(RouterAction{
				Kind:          RouterActionCancelNode,
				RunflowNodeID: target.RunflowNodeID,
				Reason:        target.NodeID,
				Body:          truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			})
		},
	}
}

func (e *routerToolEnv) pauseTaskTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_stop_runflow",
		Object:      RouterToolTask,
		Action:      "pause_task",
		Description: "停止当前 Runflow：打断在飞回合、冻结运行器，让任务停止继续派发；用户可在界面或 CLI 恢复或取消任务。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"reason": map[string]any{"type": "string", "description": "可选；写进时间线，说明为什么暂停"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			return e.record(RouterAction{
				Kind: RouterActionPauseTask,
				Body: truncateRouterText(strings.TrimSpace(args.Reason), supervisionSummaryLimit),
			})
		},
	}
}

// resumeRunTool / notifyUserTool / escalateTool 已折叠或移除：整轮唤醒并进
// router_resume_node（不给 node_id），notify_user 并进 router_message_user（severity），
// escalate 由 router_ask_user / router_message_user 覆盖（计划 24.4 删除项）。
