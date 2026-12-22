package kanban

// briefNodeActions 是「这个状态下 Router 能对这个节点做什么」的唯一口径。
// 卡片、校验层与提示词都从这里取，避免三处各写一套。
//
// 从 router_brief_views.go 拆出（硬线 500，2026-12-17）：这一档要给 unverified
// 节点补上出路，动作表本身涨了十几行，留在原文件会把硬线顶破。
func briefNodeActions(node WorkflowNode, status, pendingReason string, unverified bool) []string {
	switch status {
	case RunflowNodePending:
		switch pendingReason {
		case RunflowNodePendingReasonRecoveryRequired:
			// recovery-pending 是临时态不是终点：Router 读过会话就该处置 —— 那一轮
			// 作废重排（resume_node，要带会话证据），或改档/换会话再跑。不再有
			// 「不带动作事实直接把节点定成结论」的写入（计划 24 章：强制写入 →
			// 基于执行事实修正）。
			return []string{"resume_node", "update_node", "set_node_session"}
		case RunflowNodePendingReasonAwaitingAnswer:
			// 审批卡只能由人批准/驳回，Router 代答是越权；agent 节点在等答复时
			// Router 可以代用户回话。
			if node.Kind == NodeKindHumanGate {
				return nil
			}
			return []string{"answer_ask", "cancel_node"}
		default:
			// 等审批/等外部事实的行留在卡片与问侧，Router 没有代动作；普通
			// pending（未启动）可取消，agent 节点还保留基线未跑节点的出路：
			// 恢复条件、跳过、改档。
			if workflowNodeAwaitingUser(pendingReason) {
				return nil
			}
			if node.Kind != NodeKindAgent {
				return []string{"cancel_node"}
			}
			return []string{"resume_node", "update_node", "cancel_node"}
		}
	case RunflowNodeRunning:
		// 在跑的节点：cancel_node 连进程一起收掉并落 cancelled；interrupt_node
		// 只停这一回合、节点留着；send_to_node 把 Router 自己的话送进它的会话。
		// 三档不同，别只留取消 —— 想停一条跑偏的 lane 不等于想判死它。
		if node.Kind == NodeKindHumanGate {
			return []string{"cancel_node"}
		}
		return []string{"cancel_node", "interrupt_node", "send_to_node", "update_node", "set_node_session"}
	case RunflowNodeFail:
		// 失败可能是误判（环境抖动、依赖没装），也可能是真失败：Router 读过会话后
		// 重排（resume_node）或改档换会话再跑。定结论只来自真实执行。
		return []string{"resume_node", "update_node", "set_node_session"}
	case RunflowNodeCancelled:
		// 取消掉的节点可以 restore 回待调度重跑；不再有「直接定成结论」的写入。
		return []string{"resume_node"}
	case RunflowNodeSuccess, RunflowNodeSkipped:
		if node.Kind == NodeKindAgent && !unverified {
			return []string{"resume_node"}
		}
		// 结论是转换器兜底出来的（unverified）：完成契约在这一项上不成立，而
		// Router 过去对此一个动作都没有 —— 只能把任务停在「等用户确认」上。
		// 现在给出一条正路：读会话判清后用 reconcile_node 核实结论（清 unverified）；
		// 活没干完就 resume_node 补做。
		if unverified {
			return []string{"reconcile_node"}
		}
		// 已收尾的节点不再接受动作（重跑成功节点要走新一轮，不是节点级动作）。
		return nil
	}
	// 还没跑过（投影与行都没有）：可以取消（=跳过）、可以唤醒、可以改档。
	if node.Kind != NodeKindAgent {
		return nil
	}
	return []string{"resume_node", "cancel_node", "update_node"}
}
