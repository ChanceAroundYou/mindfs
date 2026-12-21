package kanban

import "strings"

// effectiveNodeStatus 定一个节点的有效状态：**RunflowNode 行优先，投影兜底**。
//
// 投影（node_states_json）只在 Run 级转换时写（cancel / human gate / runflow
// patch），每次 attempt 开始与结束都不更新它，所以它会漂移：任务 #59 的
// run-26260fac51aee14b 投影停在 pending，行已经是 running。旧口径投影优先，
// 于是 Router 把在跑的节点看成 pending，并按 pending 算动作表。
//
// 投影仍然有用：notify 一类节点没有 RunflowNode 行，只有投影记着它们的收尾。
func effectiveNodeStatus(nodeID string, projection map[string]string, rowStatus string) string {
	if s := strings.TrimSpace(rowStatus); s != "" {
		return s
	}
	if s := strings.TrimSpace(projection[nodeID]); s != "" {
		return s
	}
	return RunflowNodePending
}

// briefCountSummary folds one node's status into node_summary: total always
// counts the node, buckets only statuses briefRunBucket recognizes. pendingReason
// 只用于把「停在等待上」的 pending 行分进诊断桶，不改变行本身的状态。
func briefCountSummary(summary map[string]int, status, pendingReason string) {
	summary["total"]++
	if bucket := briefRunBucket(status, pendingReason); bucket != "" {
		summary[bucket]++
	}
}
