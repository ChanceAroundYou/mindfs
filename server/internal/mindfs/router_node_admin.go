package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// 节点参数修改档：update_node（原 set_node_model）与 set_node_session 共用
// 「卡片闸门 + collect-then-apply」这条通路。工具层只记录动作与参数；
// validateNodeAdminAction 在落库前按 brief 重新取卡片、重新要求同一动作仍可用。
// router_skip_node 已并进 router_cancel_node：还没跑过的节点点名取消即标记跳过
//（cancelNodeTool 的卡片闸门兜底分支），不再单独设工具。

func (e *routerToolEnv) nodeAdminCard(nodeID string) (RouterBriefNode, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return RouterBriefNode{}, fmt.Errorf("node_id required")
	}
	if e.brief == nil || e.brief.LatestRun == nil || len(e.brief.LatestRun.Nodes) == 0 {
		return RouterBriefNode{}, fmt.Errorf("node admin actions require the current run")
	}
	for _, card := range e.brief.LatestRun.Nodes {
		if card.NodeID == nodeID {
			return card, nil
		}
	}
	return RouterBriefNode{}, fmt.Errorf("node %s is not in the current run; candidates: %s", nodeID, briefNodeIDs(e.brief))
}

// briefNodeIDs 报当前 Run 里可用于改档的节点，最多列 12 个。
// 卡片被截断时末尾补一句「另有 N 个未展示」，否则模型会以为节点就这几个。
func briefNodeIDs(brief *SituationBrief) string {
	ids := make([]string, 0, 12)
	for _, card := range brief.LatestRun.Nodes {
		if len(ids) == 12 {
			break
		}
		ids = append(ids, card.NodeID)
	}
	if brief.LatestRun.NodeCardsTruncated > 0 {
		ids = append(ids, fmt.Sprintf("…（另有 %d 个节点未展示）", brief.LatestRun.NodeCardsTruncated))
	}
	return strings.Join(ids, ", ")
}

// requireNodeAction 把「卡片上有没有这个动作」变成一句人能看懂的话。
// 状态不同，出路不同，报错要把两条都说清楚，模型才不会在错误的状态上反复试。
func requireNodeAction(card RouterBriefNode, action string) error {
	for _, candidate := range card.Actions {
		if candidate == action {
			return nil
		}
	}
	switch card.Status {
	case RunflowNodeRunning, RunflowNodePending:
		return fmt.Errorf("节点 %s 正在运行或停在等待（%s），运行中不切换；先 router_cancel_node，或等这一回合结束", card.NodeID, card.Status)
	case RunflowNodeSuccess, RunflowNodeSkipped, RunflowNodeCancelled:
		return fmt.Errorf("节点 %s 已收尾（%s），不再接受 %s", card.NodeID, card.Status, action)
	}
	return fmt.Errorf("节点 %s（%s）当前不支持 %s；可用动作：%v", card.NodeID, card.Status, action, card.Actions)
}

// update_node 是「节点执行档修改」档（原 router_set_node_model，目标工具面
// 24.3 改名）：给还没跑过的节点换模型。改的是节点自己的档，不是会话。
func (e *routerToolEnv) setNodeModelTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_update_node",
		Object:      RouterToolNode,
		Action:      "set_node_model",
		Description: "给当前 Run 里的节点改执行档（模型）。改档前先 router_inspect_node 确认节点允许 update_node。",
		Class:       RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id": map[string]any{"type": "string", "minLength": 1, "description": "要改档的节点 id"},
			"model": map[string]any{
				"type":        "string",
				"minLength":   1,
				"description": "provider 或 harness 默认模型（如 sonnet / gpt-5.5）；模型目录之外会被拒绝",
			},
			"reason": map[string]any{"type": "string", "description": "可选；写进改档账本的原因"},
		}, []string{"node_id", "model"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID string `json:"node_id"`
				Model  string `json:"model"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			model := strings.TrimSpace(args.Model)
			if model == "" {
				return "", fmt.Errorf("update_node model required")
			}
			if len(model) > 64 {
				return "", fmt.Errorf("update_node model name too long (%d > 64)", len(model))
			}
			card, err := e.nodeAdminCard(args.NodeID)
			if err != nil {
				return "", err
			}
			if err := validateRouterNodeModelChange(e.brief, card.NodeID, model); err != nil {
				return "", err
			}
			if err := requireNodeAction(card, "update_node"); err != nil {
				return "", err
			}
			return e.record(RouterAction{
				Kind:   RouterActionSetNodeModel,
				NodeID: card.NodeID,
				Model:  model,
				Reason: strings.TrimSpace(args.Reason),
			})
		},
	}
}

// setNodeSessionTool 是「会话绑定/搬迁」档，两种用法二选一（目标工具面把原来的
// repoint_node_session 并进这里）：
//   - 绑定改档：给 node_id + session_key，把一个已有、且属于本任务的会话绑定到
//     失败/结果未定节点的最新一次尝试上；
//   - 搬目录：给 session_key + target_path（留空 = 项目主 checkout），先关该会话
//     的 agent pool 再切工作目录与转录，正在回复时会被拒绝。
//
// 分支判据是 target_path 是否给出（指针，空串也算给出）：只给 session_key 而不
// 给 target_path 不会误入搬目录 —— 绑定改档缺 node_id 会被如实拒绝。
//
// 校验与取消/恢复同构：collect-then-apply，这里只记录动作与参数，节点闸门在
// apply 阶段按同一份 card actions 再查一次（validateNodeAdminAction）。
// 搬目录分支不查节点卡片：它按 session_key 操作，与节点投影无关。
func (e *routerToolEnv) setNodeSessionTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_set_node_session",
		Object: RouterToolNode,
		Action: "set_node_session",
		Description: "两种用法二选一。会话管理：给 node_id + operation（默认 bind；unbind 解绑；" +
			"new_session 创建并绑定新会话；restore_history 恢复指定历史会话）。bind/restore_history 另需同任务已有的 session_key；" +
			"正在运行的节点会先做有界中断，再前移 binding_version，旧会话的迟到结果会被拒绝。" +
			"搬目录：给 session_key + target_path（留空表示项目主 checkout），会关闭该会话当前 agent pool" +
			"并切换工作目录/转录，正在回复时会被拒绝；此时不要给 node_id。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"node_id":     map[string]any{"type": "string", "description": "会话管理时必填；搬目录分支不给"},
			"session_key": map[string]any{"type": "string", "minLength": 1, "description": "bind/restore_history/repoint 的目标会话"},
			"operation":   map[string]any{"type": "string", "enum": []string{SessionOpBind, SessionOpUnbind, SessionOpNew, SessionOpRestore}, "description": "默认 bind"},
			"target_path": map[string]any{"type": "string", "description": "搬目录用；留空表示项目主 checkout。给了这个字段就进搬目录分支"},
			"reason":      map[string]any{"type": "string", "description": "可选；写进账本的原因"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID     string  `json:"node_id"`
				SessionKey string  `json:"session_key"`
				Operation  string  `json:"operation"`
				TargetPath *string `json:"target_path"`
				Reason     string  `json:"reason"`
			}
			if len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
			}
			nodeID := strings.TrimSpace(args.NodeID)
			sessionKey := strings.TrimSpace(args.SessionKey)
			operation, err := normalizeNodeSessionOperation(args.Operation)
			if err != nil {
				return "", err
			}
			if args.TargetPath != nil {
				if operation != SessionOpBind {
					return "", fmt.Errorf("operation 只用于节点会话管理，不能与 target_path 同时给")
				}
				if sessionKey == "" {
					return "", fmt.Errorf("session_key required")
				}
			} else if operation == SessionOpBind || operation == SessionOpRestore {
				if sessionKey == "" {
					return "", fmt.Errorf("session_key required")
				}
			}
			if args.TargetPath != nil {
				// 搬目录分支（原 repoint_node_session）：target_path 可空 = 项目
				// 主 checkout。root 取自 brief，不作为工具参数暴露给模型；apply
				// 阶段用任务上的 RootID（重放时更权威）。存在/绝对/目录校验统一
				// 放在 usecase.RepointSession（决策重放后文件系统状态会变）。
				if e.sessionRepointer == nil {
					return "", fmt.Errorf("set_node_session 搬目录: 端口未配置")
				}
				if e.brief == nil {
					return "", fmt.Errorf("set_node_session: 本回合没有任务简报")
				}
				if nodeID != "" {
					return "", fmt.Errorf("node_id 与 target_path 不能同时给：改绑定只给 node_id，搬目录只给 session_key + target_path")
				}
				if strings.TrimSpace(e.brief.Task.RootID) == "" {
					return "", fmt.Errorf("set_node_session: 当前任务 root 为空")
				}
				return e.record(RouterAction{
					Kind:       RouterActionRepointSession,
					SessionKey: sessionKey,
					TargetPath: strings.TrimSpace(*args.TargetPath),
					Reason:     strings.TrimSpace(args.Reason),
				})
			}
			if nodeID == "" {
				return "", fmt.Errorf("node_id required")
			}
			if e.brief == nil {
				return "", fmt.Errorf("set_node_session: 本回合没有任务简报")
			}
			card, err := e.nodeAdminCard(nodeID)
			if err != nil {
				return "", err
			}
			if err := requireNodeAction(card, string(RouterActionSetNodeSession)); err != nil {
				return "", err
			}
			return e.record(RouterAction{
				Kind:             RouterActionSetNodeSession,
				NodeID:           card.NodeID,
				BoundSessionKey:  sessionKey,
				SessionOperation: operation,
				Reason:           strings.TrimSpace(args.Reason),
			})
		},
	}
}
