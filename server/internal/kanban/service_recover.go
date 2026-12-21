// WP-03 恢复（A3）：单节点重启只承诺原 Task 所属节点 + 本地 run + 原 session。

package kanban

import (
	"context"
	"slices"
	"strings"
)

// RecoveryPlan 是一次启动恢复的结论。
type RecoveryPlan struct {
	// ResumeSession 非空 = 可确定续跑原 session（可确定无重复时）。
	ResumeSession string
	// UnknownTaskIDs 是留言投递结果不可确定、需要用户处理的任务 id 列表。
	UnknownTaskIDs []string
	// ResumeRunflowNodeIDs 是启动对账后已安全重新排队、等待 driver 继续执行的
	// Workflow RunflowNode id（D8/D9）。这些行有证据表明外部副作用尚未发生
	// （未发送 / 未绑定会话），或会话探针确认可续接。
	ResumeRunflowNodeIDs []string
	// NeedsUser 为 true 时任务进 needs-user，不得自动重发 prompt、
	// 不得自动建 attempt。
	NeedsUser bool
}

// SessionStateProbe 查询原 session/turn 状态：
//   - found=true,  resumable=true  → 可确定无重复续跑原 session
//   - found=true,  resumable=false → 会话在但无法确定，unknown/needs-user
//   - found=false                   → 会话不可达，unknown/needs-user
type SessionStateProbe interface {
	Probe(sessionKey string) (found bool, resumable bool)
}

// pendingComment 是启动恢复要判定的单条未消费留言。
type pendingComment struct {
	MessageID, taskID, nodeID, sessionKey string
}

// RecoverOnStartup 从 message_queue 读尚未消费的留言，再查 adapter session/turn
// 状态。可确定时续跑原 session；否则把留言标 unknown/needs-user，保留原留言、
// 绑定与 transcript 证据，不重发 prompt、不自动建 attempt。
//
// 未绑定目标的留言不算未知：它本来就没投出去过，留在队列里等绑定即可，
// 这正是「重启不该把没发过的留言变成用户待办」的收口。
func RecoverOnStartup(ctx context.Context, store *TaskStore, probe SessionStateProbe) (RecoveryPlan, error) {
	rows, err := store.db.QueryContext(ctx, `
SELECT q.id, q.task_id, q.node_id, q.target_session_key
FROM message_queue q
WHERE q.root_id=? AND q.target_kind=? AND q.state=?
ORDER BY q.seq ASC`, store.root.ID, MessageTargetNode, string(MessageStateQueued))
	if err != nil {
		return RecoveryPlan{}, err
	}
	defer rows.Close()
	var pendings []pendingComment
	for rows.Next() {
		var p pendingComment
		if err := rows.Scan(&p.MessageID, &p.taskID, &p.nodeID, &p.sessionKey); err != nil {
			return RecoveryPlan{}, err
		}
		pendings = append(pendings, p)
	}
	if err := rows.Err(); err != nil {
		return RecoveryPlan{}, err
	}
	plan := RecoveryPlan{}
	for _, p := range pendings {
		if p.nodeID == "" || strings.TrimSpace(p.sessionKey) == "" {
			// 未绑定或还没定到会话：留言没发出去过，留在队列里，不算未知。
			continue
		}
		if probe == nil {
			// 没有探针时无法证明可续接 → unknown，不得自动续跑。
			plan.markUnknown(ctx, store, p)
			continue
		}
		found, resumable := probe.Probe(p.sessionKey)
		if found && resumable {
			// 可确定无重复 → 续跑原 session（Go 侧只记录结论，不真起 turn）。
			if plan.ResumeSession == "" {
				plan.ResumeSession = p.sessionKey
			}
			continue
		}
		plan.markUnknown(ctx, store, p)
	}
	return plan, nil
}

func (p *RecoveryPlan) markUnknown(ctx context.Context, store *TaskStore, item pendingComment) {
	if _, err := store.MessageQueue().SetMessageState(ctx, item.MessageID, MessageStateUnknown); err != nil {
		return
	}
	if !slices.Contains(p.UnknownTaskIDs, item.taskID) {
		p.UnknownTaskIDs = append(p.UnknownTaskIDs, item.taskID)
	}
	p.NeedsUser = true
}


// GetRunflowNode 取 RunflowNode 记录（供恢复/新 attempt 链路检查）。
// 身份解析 canonical 优先（runflow_nodes），WP-03 的 node_runs 影子行兜底。
func GetRunflowNode(ctx context.Context, store *TaskStore, runflowNodeID string) (RunflowNodeRecord, error) {
	rec, _, err := ResolveRunflowNode(ctx, store, runflowNodeID)
	return rec, err
}
