package kanban

import "strings"

// 「这个节点还会不会自己动」在本仓库有三套判断，历史上混用过两次，写清楚免得
// 下次再串：
//
//   - workflowNodeStateTerminal（service_user_turn.go）：这一行真的结束了没有。
//     recovery-pending **不算** —— 被新留言取代时必须冻结成 cancelled，否则
//     绑定守卫会拒绝下一条留言。
//   - EngineReadyNodes / workflowLoopIterationTerminal：还能不能重放。
//     recovery-pending 算结束（park 标记停住），绝不重发一个结果不明的回合。
//   - workflowNodeStateSettled / workflowNodeRowSettled（这里）：还会不会在
//     没人操作的情况下变化。recovery-pending 算已收尾 —— 行已经不在跑，留着
//     只会把 Router 永久挡在门外（#86 现场：停住行 + 空投影 → 永不释放）。
//
// recovery-pending 的语义是「副作用不明」，所以它既不能重放（第二套），也不能
// 当成终态写进投影（第一套），但它确实不需要任何人再等它动（第三套）。

func workflowNodeStateSettled(state string) bool {
	switch state {
	case RunflowNodeSuccess, RunflowNodeSkipped, RunflowNodeFail, RunflowNodeCancelled:
		return true
	default:
		return false
	}
}

// workflowNodeRowSettled 按行判断「还会不会自己动」：终态行已收尾；recovery-pending
// 行被 park 标记停住，引擎不会自己动它（与旧 unknown 同口径：行已经不在跑，
// 一直算 open 只会把 Router 永久挡在门外），也算已收尾——除非留下的是「独立树
// 没合完」的证据（workflowMergeErrorBlocksRelease 另行挡门）。
func workflowNodeRowSettled(row RunflowNode) bool {
	if workflowNodeStateSettled(row.Status) {
		return true
	}
	return row.Status == RunflowNodePending && row.PendingReason == RunflowNodePendingReasonRecoveryRequired
}

// runflowHasOpenNodes 报告 Run 里是否还有「不需要新操作也可能变化」的节点。
//
// 只看投影会漏掉 #86 那种半写状态：NodeStates 只在节点终态时写，进程重启把
// running 行标成 unknown 时投影还是空的 —— 「一个节点都没写」被当成「刚建的
// Run」，于是永远有活动执行。所以按**每个顶层节点的唯一行**判断，
// 行是比投影更接近现场的证据：
//
//   - 最新行是 running/pending（非 parked）→ 未收尾。行优先保证重试安全：
//     就地重排不产生新行，重试排队时投影还写着上一次的 fail，而这一轮马上就要动。
//   - 最新行是 recovery-pending，但留下的是「独立树没合完」的证据 → 仍未收尾
//     （见 workflowMergeErrorBlocksRelease）：分支可能只合了一半，新开一轮会在
//     状态不明的主树上继续写。
//   - 其余终态 → 已收尾，以行为准（投影即使停在 running 也只是没写完的旧值）。
//   - 没有行、投影里有 → 以投影为准（循环退出、合并收尾都只写投影）。
//   - 两边都没有 → 未收尾（刚建出来、driver 还没 claim 的 Run）。
func runflowHasOpenNodes(run *Runflow, rows []RunflowNode) bool {
	if run == nil || len(run.Graph.Nodes) == 0 {
		return false
	}
	latest := workflowLatestTopLevelRunflowNodes(rows)
	for _, node := range run.Graph.Nodes {
		if row, ok := latest[node.ID]; ok {
			if !workflowNodeRowSettled(row) || workflowMergeErrorBlocksRelease(row) {
				return true
			}
			continue
		}
		if state, ok := run.NodeStates[node.ID]; ok {
			if !workflowNodeStateSettled(state) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

// workflowLatestTopLevelRunflowNodes 按节点取唯一顶层行（唯一 Node 模型下每个
// 节点至多一行）。Loop 内部行有自己的迭代进度、收尾写在外层 Loop 的投影上，
// 不参与 Run 级闸门。
func workflowLatestTopLevelRunflowNodes(rows []RunflowNode) map[string]RunflowNode {
	out := make(map[string]RunflowNode, len(rows))
	for _, row := range rows {
		if row.LoopPath != "" {
			continue
		}
		if _, ok := out[row.NodeID]; ok {
			continue
		}
		out[row.NodeID] = row
	}
	return out
}

// workflowMergeErrorBlocksRelease 区分两种停住的 pending（用户裁定 2026-11-20，
// 状态收敛后 unknown 退休、由 pending+诊断原因承载）：
//
//   - 重启产出（`startup_ambiguous_side_effect`）：回合可能还没发出、也可能跑完
//     了，但工作区没有半截的合并状态 —— 算已收尾，放行新一轮（#86）。
//   - 合并产出：独立 worktree 的续合并失败，分支可能只合了一半。新开一轮会让
//     节点在状态不明的主树上继续写，必须继续挡闸门，等人处理。
//
// 判别不用事件账本：MergeRunflowNode 的续合并路径停住行前一定在 output 落
// `worktree_error`（park 标记只追加键、不抹旧键），而重启停住的 output 只有
// reason+park。所以「pending + 有 WorktreeID + output 里有 worktree_error」就是
// 合并产出。
func workflowMergeErrorBlocksRelease(row RunflowNode) bool {
	if row.Status != RunflowNodePending || strings.TrimSpace(row.WorktreeID) == "" {
		return false
	}
	if row.PendingReason != RunflowNodePendingReasonRecoveryRequired &&
		!workflowNodeAwaitingUser(row.PendingReason) {
		return false
	}
	_, mergeErr := row.Output["worktree_error"].(string)
	return mergeErr
}
