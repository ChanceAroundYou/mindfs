package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// answerTarget 是「用户这句话该回给哪个停住的节点」的解析结果。工具在当轮把它
// 落成 RouterAction.RunflowNodeID，apply 阶段只认这个 ID —— 回合之间状态可能变化，
// 到时候再挑一次会挑到别的节点，或挑到一个已经不在等答复的节点。
type answerTarget struct {
	RunflowNode RunflowNode
	Node        WorkflowNode
}

// answerTool 是「答复回填停住的 Agent 节点」的写入口。
//
// 和 send_to_node 的分工：send_to_node 把留言排进**正在执行**节点的下一轮；这个工具是
// 给**已经停下**（waiting_user）的节点补一次带答复的重跑。两者都要求「恰好一个
// 目标」，否则宁可报错让模型问用户，也不扇出。
func (e *routerToolEnv) answerTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_answer_ask",
		Object:      RouterToolNode,
		Action:      "answer_ask",
		Description: "回答一条待处理 Ask：给 ask_id，并在 answers 里按 q_0/q_1 填选项或文本；也兼容把答复交给停在 waiting_user 的节点（body + node_id + session_mode）。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"ask_id": map[string]any{"type": "string", "description": "待处理 Ask 的 ID（来自现场 pending_asks）"},
			"answers": map[string]any{
				"type":                 "object",
				"description":          "问题 ID → 答案：字符串、字符串数组，或 {selected, free_text}",
				"additionalProperties": map[string]any{},
			},
			"body":         map[string]any{"type": "string", "minLength": 1, "description": "兼容阻塞节点的答复文本，或单题 Ask 的简写答案"},
			"node_id":      map[string]any{"type": "string", "description": "可选；阻塞节点答复的候选节点 ID"},
			"session_mode": map[string]any{"type": "string", "enum": []string{RouterSessionModeNew, RouterSessionModeContinue}},
			"session_key":  map[string]any{"type": "string", "description": "可选；continue 时指定同一节点的历史会话，必须属于本 Run 且已停止生成"},
			"reason":       map[string]any{"type": "string"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				AskID       string          `json:"ask_id"`
				Answers     json.RawMessage `json:"answers"`
				Body        string          `json:"body"`
				NodeID      string          `json:"node_id"`
				SessionMode string          `json:"session_mode"`
				SessionKey  string          `json:"session_key"`
				Reason      string          `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if askID := strings.TrimSpace(args.AskID); askID != "" {
				return e.recordAnswerAsk(ctx, askID, args.Answers, strings.TrimSpace(args.Body), args.Reason)
			}
			body := strings.TrimSpace(args.Body)
			if body == "" {
				return "", errors.New("body required")
			}
			sessionMode := strings.TrimSpace(args.SessionMode)
			if sessionMode != RouterSessionModeNew && sessionMode != RouterSessionModeContinue {
				return "", fmt.Errorf("session_mode must be %q or %q", RouterSessionModeNew, RouterSessionModeContinue)
			}
			sessionKey := strings.TrimSpace(args.SessionKey)
			if sessionKey != "" && sessionMode != RouterSessionModeContinue {
				return "", errors.New("session_key requires session_mode=continue")
			}
			// 事件回合的 brief 现在挂 event_run，目标解析在这里是可用的（原来
			// 「事件 brief 没有活动节点清单」的理由随 event_run 一起失效）。模型
			// 点名了节点就按点名解析：解析不出来照实报错，绝不悄悄倒进唯一候选
			// —— 那会把答复回给模型没点名的节点，且多候选时点名的 node_id 被丢掉
			// 后 apply 只剩「请点名」的错误。没点名时维持原样：候选判定交给
			// apply 层按当时真实的行来定，这里不猜。
			if named := strings.TrimSpace(args.NodeID); named == "" && isRuntimeEventBrief(e.brief) {
				return e.record(RouterAction{
					Kind:            RouterActionAnswerWaiting,
					Body:            body,
					Reason:          truncateRouterText(args.Reason, 500),
					SessionMode:     sessionMode,
					BoundSessionKey: sessionKey,
				})
			}
			target, err := e.resolveAnswerTarget(strings.TrimSpace(args.NodeID))
			if err != nil {
				return "", err
			}
			return e.record(RouterAction{
				Kind:            RouterActionAnswerWaiting,
				Body:            body,
				RunflowNodeID:   target.RunflowNode.ID,
				Reason:          truncateRouterText(args.Reason, 500),
				SessionMode:     sessionMode,
				BoundSessionKey: sessionKey,
			})
		},
	}
}

// resolveAnswerTarget 把「用户这句话该回给谁」判成唯一目标，判不出来就给出
// 可操作的拒绝理由（模型会把它转述给用户）。
//
// 历史行会永久停在 waiting_user，所以候选按节点折叠到**最新尝试**：绑定旧行
// 会让服务把每条新答复都当成上一次的重放（#152，2026-12-06）。
func (e *routerToolEnv) resolveAnswerTarget(nodeID string) (answerTarget, error) {
	runBrief := routerBriefActionRun(e.brief)
	if e == nil || e.store == nil || e.brief == nil || runBrief == nil {
		return answerTarget{}, fmt.Errorf("无法答复：当前没有进行中的工作流运行")
	}
	ctx := context.Background()
	run, err := e.store.RunflowByID(ctx, runBrief.ID)
	if err != nil || run == nil {
		return answerTarget{}, fmt.Errorf("无法答复：读取当前工作流运行失败")
	}
	runs, err := e.store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return answerTarget{}, fmt.Errorf("无法答复：读取节点状态失败")
	}
	// latest 按节点折叠：只保留该节点 attempt 最大的等待行。
	latest := make(map[string]RunflowNode)
	order := make([]string, 0, len(run.Graph.Nodes))
	gate := false
	for _, nr := range runs {
		node, ok := workflowNodeByID(run.Graph, nr.NodeID)
		if !ok {
			continue
		}
		switch {
		// 运行中的节点不是答复候选，也不参与候选计数。
		case node.Kind == NodeKindAgent && nr.Status == RunflowNodeRunning:
			continue
		case nr.Status != RunflowNodePending || !workflowNodeAwaitingUser(nr.PendingReason):
			continue
		// 投影只当否决票：被新留言取代的 Run 冻成 cancelled 而不动行，行仍停在
		// 等待上，只有投影能挡住旧 Run 复活。「现在停没停」由下面的最新行
		// 判定 —— 投影会落后一行（#59），不能拿它当候选资格。
		case run.NodeStates[nr.NodeID] == RunflowNodeCancelled:
			continue
		case node.Kind == NodeKindHumanGate:
			gate = true
		case node.Kind == NodeKindAgent && nr.LoopPath == "":
			if _, ok := latest[nr.NodeID]; !ok {
				latest[nr.NodeID] = nr
			}
		}
	}
	// 候选还要过「这个节点的最新一行确实在等人」：唯一节点模型下一个节点一行，
	// 行状态即现况；running 的行不该被答复。
	for nodeID := range latest {
		if current, ok := latestRunflowNodeOf(runs, nodeID); ok && (current.Status != RunflowNodePending || !workflowNodeAwaitingUser(current.PendingReason)) {
			delete(latest, nodeID)
		}
	}
	// order 按图顺序重排：候选集在上面的过滤里会变，边折叠边记会留下已被剔除的节点。
	order = order[:0]
	for _, node := range run.Graph.Nodes {
		if _, ok := latest[node.ID]; ok {
			order = append(order, node.ID)
		}
	}
	// 别的 lane 在跑不再挡答复：三条并行 lane 里「一条在跑、两条等答复」是常态，
	// 全局 running>0 一律拒等于让 Router 只能等全部停稳才能回话，回不去。
	// 目标节点自己在 running 时上面那条 case 已经把它排除出候选了，不会答复到
	// 一个正在跑的节点上。
	// 审批那道否决只拦「拿普通留言当批准」，所以只在**没点名**时生效：候选集上面
	// 只收 Agent 节点，点名的目标永远不可能是门禁，此时全局 gate 只会因为**另一条
	// lane** 有待批的门禁，把一个点名等答复的 Agent 节点一起挡掉。目标本身是门禁
	// 的情形由 apply 层按目标判（workflow_node_answer.go），这里不需要重复。
	if gate && nodeID == "" {
		return answerTarget{}, fmt.Errorf("无法答复：当前工作流正在等待你审批，普通留言不能替代批准/驳回")
	}
	if len(latest) == 0 {
		return answerTarget{}, fmt.Errorf("无法答复：当前没有停住等待你答复的 Agent 节点")
	}
	if nodeID == "" {
		if len(latest) > 1 {
			return answerTarget{}, fmt.Errorf("无法答复：有 %d 个停住的 Agent 节点（%s），请在 node_id 指明回给哪一个", len(latest), strings.Join(order, "、"))
		}
		for _, nr := range latest {
			return e.answerTargetOf(run, nr), nil
		}
	}
	for _, id := range order {
		nr := latest[id]
		if nr.NodeID == nodeID || nr.ID == nodeID {
			return e.answerTargetOf(run, nr), nil
		}
	}
	// 显式给的是历史尝试 ID 时，按它所属的节点绑定该节点的最新尝试；模型从
	// 旧简报里抄来的 ID 不该让答复落到陈旧行上。
	for _, nr := range runs {
		if nr.ID == nodeID {
			if current, ok := latest[nr.NodeID]; ok {
				return e.answerTargetOf(run, current), nil
			}
			break
		}
	}
	return answerTarget{}, fmt.Errorf("无法答复：节点 %s 不在停住的候选里（%s）", nodeID, strings.Join(order, "、"))
}

func (e *routerToolEnv) answerTargetOf(run *Runflow, nr RunflowNode) answerTarget {
	node, _ := workflowNodeByID(run.Graph, nr.NodeID)
	return answerTarget{RunflowNode: nr, Node: node}
}

func runflowNodeIDs(runs []RunflowNode) []string {
	out := make([]string, 0, len(runs))
	for _, nr := range runs {
		out = append(out, nr.NodeID)
	}
	return out
}
