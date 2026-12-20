package kanban

import (
	"context"
	"fmt"
	"strings"
)

// WorkflowCommentSender delivers a queued user comment as a normal continuation
// turn in the exact session that was bound when the comment arrived. It must not
// append the workflow JSON-output contract: a user message is not a node result.
type WorkflowCommentSender interface {
	SendWorkflowComment(ctx context.Context, exec WorkflowNodeExecution, message string) error
}

func (s *Service) workflowCommentSender() WorkflowCommentSender {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.WorkflowCommentSenderPort
}

// reconcileWorkflowCommentsAfterRunflowNode implements D3's convergence rule.
//
//   - Several active Agent RunflowNodes: comments stay queued until exactly one
//     remains, then bind to it. They are never fanned out.
//   - One active node finishing successfully: comments bound to it are sent in
//     FIFO order to its session before the driver evaluates outgoing edges.
//   - No active node left: queued comments that were waiting for convergence are
//     blocked, never forwarded to a node that starts later.
//   - pending_phase comments (arrived with zero active nodes) are left alone;
//     starting that new phase is a separate package.
func (s *Service) reconcileWorkflowCommentsAfterRunflowNode(ctx context.Context, store *TaskStore, run *Runflow, runflowNode RunflowNode, status string) error {
	if store == nil || run == nil {
		return nil
	}
	defer s.lockRunflowSession("delivery:" + run.ID + ":" + runflowNode.NodeID)()
	rows, err := store.ListOpenWorkflowComments(ctx, run.TaskID)
	if err != nil || len(rows) == 0 {
		return err
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	active, err := store.ActiveWorkflowAgentRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	if isTerminalStatus(task.Status) {
		return blockCommentRows(ctx, store, run.TaskID, run.ID, "任务已经结束", rows)
	}

	finishingIsAgent := false
	if node, ok := workflowNodeByID(run.Graph, runflowNode.NodeID); ok && node.Kind == NodeKindAgent {
		finishingIsAgent = true
	}

	// Bind rows that were waiting for a unique active branch.
	switch {
	case len(active) == 1 && strings.TrimSpace(active[0].SessionKey) != "":
		for _, r := range rows {
			if r.RunflowNodeID == "" && r.Status == ContinueRequestQueued {
				if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestQueued, active[0].ID, active[0].SessionKey); err != nil {
					return err
				}
			}
		}
	case len(active) == 0 && status == RunflowNodeSuccess && finishingIsAgent && strings.TrimSpace(runflowNode.SessionKey) != "":
		// All branches converged on the node that just finished. This also covers
		// the small race where the comment arrived after Begin but before the
		// session binding was persisted.
		for _, r := range rows {
			if r.RunflowNodeID == "" && r.Status == ContinueRequestQueued {
				if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestQueued, runflowNode.ID, runflowNode.SessionKey); err != nil {
					return err
				}
			}
		}
	}

	// Re-read so bindings just written are visible and FIFO order is preserved.
	rows, err = store.ListOpenWorkflowComments(ctx, run.TaskID)
	if err != nil {
		return err
	}
	var toDeliver []workflowCommentRow
	var needsUser []workflowCommentRow
	for _, r := range rows {
		if r.RunflowNodeID == "" {
			continue // pending_phase or still waiting for a unique branch
		}
		if r.RunflowNodeID == runflowNode.ID {
			if status == RunflowNodeSuccess && strings.TrimSpace(runflowNode.SessionKey) != "" {
				toDeliver = append(toDeliver, r)
			} else {
				needsUser = append(needsUser, r)
			}
			continue
		}
		// 持久指令只由绑定的尝试处理；另一节点可能已成功，正等待独立恢复。
		if r.DeliveryID != "" {
			continue
		}
		if _, stillActive := containsRunflowNode(active, r.RunflowNodeID); !stillActive {
			// The bound node ended without this function seeing a deliverable
			// state (cancel/fail). Never move the comment to a later node, but
			// don't swallow it either: needs_user keeps it visible and a retry
			// of that node re-binds it.
			needsUser = append(needsUser, r)
		}
	}
	if len(needsUser) > 0 {
		if err := s.markCommentsNeedsUser(ctx, store, run, runflowNode.ID, status, needsUser); err != nil {
			return err
		}
	}
	if len(toDeliver) == 0 {
		return nil
	}

	sender := s.workflowCommentSender()
	if sender == nil {
		// No delivery capability: fail closed, keep every message visible, and
		// do not let later comments jump the queue.
		return blockCommentRows(ctx, store, run.TaskID, run.ID, "当前没有可用的投递通道", toDeliver)
	}
	node, _ := workflowNodeByID(run.Graph, runflowNode.NodeID)
	deliveryPath, deliveryBranch, wsErr := s.workflowCommentDeliveryWorkspace(ctx, task, runflowNode, run)
	if wsErr != nil {
		return deliveryFailure(ctx, store, run, runflowNode, toDeliver, -1, wsErr, deliveryNotSent)
	}
	for i, r := range toDeliver {
		if strings.TrimSpace(r.Body) == "" {
			// 空留言本身无法投递，但不能让它把队列后面所有消息一起饿死。
			// 只阻塞这一条，后续留言按 FIFO 继续。
			if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestBlocked, r.RunflowNodeID, r.SessionKey); err != nil {
				return err
			}
			continue
		}
		// 续聊回合是对物理工作区的写：必须与节点执行、自动合并共用 writer gate。
		// 独立树在 merge 后已被拆掉时，投递会回落到主 checkout（见 workspace 解析）。
		release, gateErr := s.AcquireNodeWriter(ctx, deliveryPath, deliveryBranch)
		if gateErr != nil {
			return deliveryFailure(ctx, store, run, runflowNode, toDeliver, i, gateErr, deliveryNotSent)
		}
		// 投递目标就是绑定时记下的那只会话。Router 点名回给某次尝试的会话时，
		// 回执报的是那个 session_key，实际也必须投到它 —— 一直用节点行当前绑的
		// 会话会让留言落在另一只会话上、回执说的却是第三只。绑定为空时才回到
		// 行上的会话。
		delivery := runflowNode
		if key := strings.TrimSpace(r.SessionKey); key != "" {
			delivery.SessionKey = key
		}
		exec := WorkflowNodeExecution{
			RootID:          task.RootID,
			RuntimeRootPath: deliveryPath,
			Task:            task,
			Run:             run,
			Node:            node,
			RunflowNode:     delivery,
			Prompt:          r.Body,
		}
		sendErr := store.sendBoundComment(ctx, exec, r, sender)
		release()
		if sendErr != nil {
			if r.DeliveryID != "" {
				return sendErr
			}
			return deliveryFailure(ctx, store, run, runflowNode, toDeliver, i, sendErr, deliveryUncertain)
		}
		if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestConsumed, r.RunflowNodeID, r.SessionKey); err != nil {
			return err
		}
	}
	return nil
}

// Existing comments predate message_queue. Only use their legacy body when no
// durable message exists; a mismatched binding must never fall back to sending.
func (s *TaskStore) sendBoundComment(ctx context.Context, exec WorkflowNodeExecution, r workflowCommentRow, sender WorkflowCommentSender) error {
	if r.DeliveryID == "" {
		return sender.SendWorkflowComment(ctx, exec, r.Body)
	}
	q := s.MessageQueue()
	target := MessageTarget{TaskID: exec.Task.ID, Kind: MessageTargetNode, RunflowID: exec.RunflowNode.RunID, NodeID: exec.Node.ID, SessionKey: exec.RunflowNode.SessionKey, BindingVersion: exec.RunflowNode.BindingVersion}
	head, err := q.NextPending(ctx, target)
	if err != nil {
		return err
	}
	if head == nil || head.ID != r.DeliveryID || head.RootID != exec.RootID {
		return ErrCommentBindingConflict
	}
	exec.DeliveryID = head.ID
	return sender.SendWorkflowComment(ctx, exec, head.Body)
}

// workflowCommentDeliveryWorkspace 选一个真实可用的 cwd 来续聊。
//
// 优先节点自己的独立树（失败/阻塞保留现场时还在），其次任务主树，最后项目根。
// 独立节点成功后 merge 会拆掉自己的树，此时必须回落到主 checkout —— 继续把
// 已删除的路径传给 agent 只会得到 chdir 错，或者更糟：在别处静默执行。
func (s *Service) workflowCommentDeliveryWorkspace(ctx context.Context, task Task, runflowNode RunflowNode, run *Runflow) (string, string, error) {
	branch := func(values ...string) string {
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if p := strings.TrimSpace(runflowNode.WorktreePath); p != "" && worktreeDirUsable(p) {
		return p, branch(runflowNode.WorktreeBranch, task.WorktreeBranch, run.IntegrationBranch), nil
	}
	if p := strings.TrimSpace(task.WorktreePath); p != "" && worktreeDirUsable(p) {
		return p, branch(task.WorktreeBranch, run.IntegrationBranch), nil
	}
	if s.Roots != nil {
		root, err := s.Roots.GetRoot(task.RootID)
		if err != nil {
			return "", "", err
		}
		p := strings.TrimSpace(root.RootPath)
		if p == "" || !worktreeDirUsable(p) {
			return "", "", fmt.Errorf("项目根目录不可用（%q），无法投递留言", p)
		}
		return p, branch(task.WorktreeBranch, run.IntegrationBranch), nil
	}
	return "", "", fmt.Errorf("找不到可用的工作目录投递留言（node run %s）", runflowNode.ID)
}

// 投递失败分两类，恢复语义完全不同：
//   - deliveryNotSent：发送还没发生（工作区/写锁不可用），没有任何副作用，
//     整批标 needs_user，重试节点就能原样带走；
//   - deliveryUncertain：Send 返回了错误，留言可能已经到达 Agent。绝不自动重发，
//     这一条记 delivery_failed；它后面的留言一条都没发过，同样标 needs_user。
type deliveryFailurePhase int

const (
	deliveryNotSent deliveryFailurePhase = iota
	deliveryUncertain
)

// deliveryFailure 把没投递出去的留言落在可恢复状态，绝不跳过后面的消息。
func deliveryFailure(ctx context.Context, store *TaskStore, run *Runflow, runflowNode RunflowNode, toDeliver []workflowCommentRow, at int, cause error, phase deliveryFailurePhase) error {
	start := at
	if start < 0 {
		start = 0
	}
	if start > len(toDeliver) {
		start = len(toDeliver)
	}
	if phase == deliveryUncertain && at >= 0 && at < len(toDeliver) {
		r := toDeliver[at]
		_ = store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestDeliveryFailed, r.RunflowNodeID, r.SessionKey)
		pending := len(toDeliver) - at - 1
		body := "留言投递结果未知：" + cause.Error() + "。这条不会自动重发"
		if pending > 0 {
			body += fmt.Sprintf("；后面 %d 条留言仍在等待，重试节点会把它们带过去", pending)
		} else {
			body += "。"
		}
		_, _ = store.AppendTaskActivity(ctx, TaskActivity{
			ID:     "wf:" + runflowNode.ID + ":comment:" + r.CommentID + ":delivery_failed",
			TaskID: run.TaskID,
			Type:   ActivityTypeAttention,
			Author: "system",
			Role:   "system",
			// 留言没送达 = 这一轮对话断在半路，需要人重新发：标 error，出卡片。
			Severity:      ActivitySeverityError,
			Class:         ActivityClassNeedsYou,
			Body:          body,
			RunID:         run.ID,
			RunflowNodeID: runflowNode.ID,
		})
		start = at + 1
	}
	pending := toDeliver[start:]
	for _, rest := range pending {
		if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, rest.CommentID, ContinueRequestNeedsUser, rest.RunflowNodeID, rest.SessionKey); err != nil {
			return err
		}
	}
	if phase == deliveryNotSent && len(pending) > 0 {
		_, _ = store.AppendTaskActivity(ctx, TaskActivity{
			ID:     "wf:" + runflowNode.ID + ":comments-not-delivered",
			TaskID: run.TaskID,
			Type:   ActivityTypeAttention,
			Author: "system",
			Role:   "system",
			// 一条都没发出去：没有副作用，重试节点即可恢复。
			Severity:      ActivitySeverityError,
			Class:         ActivityClassNeedsYou,
			Body:          fmt.Sprintf("%d 条留言没有投递（%s）。重试节点会把它们一起带过去。", len(pending), cause.Error()),
			RunID:         run.ID,
			RunflowNodeID: runflowNode.ID,
		})
	}
	return nil
}

// markCommentsNeedsUser 把「绑定节点已结束、留言没送达」的行标成 needs_user，
// 并出一张 needs_you 卡片。
//
// 不能用 blocked：blocked 没有任何后续路径，用户看不到卡也不会知道留言没送达；
// needs_user 会被下一次重试重新绑到新尝试（见 rebindNeedsUserCommentsToAttempt），
// 节点成功后再走正常投递。
func (s *Service) markCommentsNeedsUser(ctx context.Context, store *TaskStore, run *Runflow, runflowNodeID, status string, rows []workflowCommentRow) error {
	for _, r := range rows {
		if err := store.SetWorkflowCommentStatus(ctx, run.TaskID, r.CommentID, ContinueRequestNeedsUser, r.RunflowNodeID, r.SessionKey); err != nil {
			return err
		}
	}
	body := fmt.Sprintf("节点 %s 已结束（%s），%d 条留言没有送达；重试该节点会把它们一起带过去。", runflowNodeID, status, len(rows))
	_, err := store.AppendTaskActivity(ctx, TaskActivity{
		ID:            "wf:" + runflowNodeID + ":comments-needs-user",
		TaskID:        run.TaskID,
		Type:          ActivityTypeAttention,
		Author:        "system",
		Role:          "system",
		Severity:      ActivitySeverityError,
		Class:         ActivityClassNeedsYou,
		Body:          body,
		RunID:         run.ID,
		RunflowNodeID: runflowNodeID,
	})
	return err
}

// rebindNeedsUserCommentsToAttempt 在重试节点真正拿到会话后，把待处理留言
// 绑到新尝试上，让本轮成功结束时按正常 FIFO 投递。
func (s *Service) rebindNeedsUserCommentsToAttempt(ctx context.Context, store *TaskStore, taskID string, runflowNode RunflowNode, sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	_, err := store.RebindNeedsUserComments(ctx, taskID, runflowNode.RunID, runflowNode.NodeID, runflowNode.ID, sessionKey)
	return err
}

// attachCommentsToStartedAttempt 在节点真正拿到会话后做两件事：
//   - 空闲阶段（pending_phase）发布的留言挂到这次尝试上；
//   - 上一次失败/取消留下的 needs_user 留言重新挂到这次重试上。
//
// 两件事都以「节点已有会话」为前提，避免把留言绑到还没启动的节点。
func (s *Service) attachCommentsToStartedAttempt(ctx context.Context, store *TaskStore, taskID string, runflowNode RunflowNode, sessionKey string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	if _, err := store.BindPendingPhaseComments(ctx, taskID, runflowNode.RunID, runflowNode.ID, sessionKey); err != nil {
		return err
	}
	return s.rebindNeedsUserCommentsToAttempt(ctx, store, taskID, runflowNode, sessionKey)
}

func blockCommentRows(ctx context.Context, store *TaskStore, taskID, runID, reason string, rows []workflowCommentRow) error {
	for _, r := range rows {
		if err := store.SetWorkflowCommentStatus(ctx, taskID, r.CommentID, ContinueRequestBlocked, r.RunflowNodeID, r.SessionKey); err != nil {
			return err
		}
		// blocked 没有后续投递路径；不落一张可见卡片，用户只会看到留言凭空消失。
		// ID 以留言为身份，重复 reconcile 不会重复出卡。
		_, _ = store.AppendTaskActivity(ctx, TaskActivity{
			ID:            "wf:comment:" + r.CommentID + ":blocked",
			TaskID:        taskID,
			Type:          ActivityTypeAttention,
			Author:        "system",
			Role:          "system",
			Severity:      ActivitySeverityError,
			Class:         ActivityClassNeedsYou,
			Body:          "留言未送达：" + reason + "。请重新发送，或等任务回到可投递状态后重试。",
			RunID:         runID,
			RunflowNodeID: r.RunflowNodeID,
		})
	}
	return nil
}
