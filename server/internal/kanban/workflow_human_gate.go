package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// workflowGateSyncWait bounds the approval request's wait for the driver. The
// decision is already durable before this wait; a downstream agent turn can
// take minutes, so an HTTP/WS caller must not stay blocked on it. Progress
// still reaches clients through the normal task broadcasts.
const workflowGateSyncWait = 5 * time.Second

// ResolveWorkflowHumanGate applies the explicit approve/reject decision (D4) and,
// on approval, immediately drives the downstream graph.
//
// A normal comment never reaches this method. Repeating the same decision is
// idempotent; the opposite decision is rejected by the store. Rejection ends the
// run as cancelled and blocks every undelivered comment instead of forwarding it
// to a later node.
func (s *Service) ResolveWorkflowHumanGate(ctx context.Context, rootID, taskID, nodeID, decision, commentID, note string) (RunflowNode, error) {
	return s.ResolveWorkflowHumanGateAs(ctx, rootID, taskID, nodeID, decision, commentID, note, "")
}

// ResolveWorkflowHumanGateAs 是 ResolveWorkflowHumanGate 的审计加宽版：
// actor 非空时落进节点 output 的 decided_by（外部 CLI 传 cli:<user>）。
// 它不改变状态语义，只是把「谁批的」留成证据。
func (s *Service) ResolveWorkflowHumanGateAs(ctx context.Context, rootID, taskID, nodeID, decision, commentID, note, actor string) (RunflowNode, error) {
	if s == nil {
		return RunflowNode{}, errors.New("kanban service not configured")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return RunflowNode{}, err
	}
	taskID = strings.TrimSpace(taskID)
	nodeID = strings.TrimSpace(nodeID)
	run, err := store.RunflowForTask(ctx, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	node, ok := run.Graph.node(nodeID)
	if !ok {
		return RunflowNode{}, fmt.Errorf("workflow node %q not found in run %s", nodeID, run.ID)
	}
	if node.Kind != NodeKindHumanGate {
		return RunflowNode{}, fmt.Errorf("workflow node %q is %s, not human_gate", nodeID, node.Kind)
	}
	runflowNode, err := store.RunflowNodeByKey(ctx, run.ID, nodeID, "", 0)
	if err != nil {
		return RunflowNode{}, err
	}
	if runflowNode.Status != RunflowNodePending || !workflowNodeAwaitingUser(runflowNode.PendingReason) {
		// Let the store produce the precise idempotent/decided error.
		updated, derr := s.decideExistingHumanGate(ctx, store, run, runflowNode, decision, commentID)
		if derr == nil {
			// 同决定重放：把仍开放的统一审批待办一并收口（例如上一次收口失败），
			// 用户只会看到一次生效的回答。
			s.settleWorkflowGatePendingAsk(ctx, store, run, updated, actor)
		}
		return updated, derr
	}
	// An undecided gate on an already-finished task must not resurrect the run.
	// A decision that was recorded before completion still follows the
	// idempotent path above, so history remains readable.
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return RunflowNode{}, err
	}
	if isTerminalStatus(task.Status) {
		return RunflowNode{}, fmt.Errorf("%w: task is terminal (%s)", ErrRunflowNodeNotActionable, task.Status)
	}
	updated, changed, err := store.DecideWorkflowHumanGate(ctx, run, runflowNode, decision, commentID, actor)
	if err != nil {
		return RunflowNode{}, err
	}
	if !changed {
		s.settleWorkflowGatePendingAsk(ctx, store, run, updated, actor)
		return updated, nil
	}
	// gate 已决议：把它的开放统一审批待办按同一决定收口，待办投影当场消失。
	s.settleWorkflowGatePendingAsk(ctx, store, run, updated, actor)
	s.broadcastTask(ctx, store, run.TaskID)
	if updated.Status == RunflowNodeCancelled {
		if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusCancelled, true); err != nil {
			return updated, err
		}
		// 这条路不走 setTaskStatus，卡片得在这里补：驳回的人不该只看到
		// 卡片变成「已处理」，却不知道任务已经停了。
		s.notifyCard(ctx, CardNotice{
			ID: "notice-" + run.TaskID + "-cancelled-gate", Kind: CardKindNotice,
			RootID: task.RootID, TaskID: task.ID, TaskTitle: taskTitle(task), TaskNumber: task.TaskNumber,
			Status: StatusCancelled, Summary: strings.TrimSpace(note),
		})
		s.settleWorkflowReply(ctx, store, run)
		if err := store.BlockWorkflowCommentQueue(ctx, run.TaskID); err != nil {
			return updated, err
		}
		s.broadcastTask(ctx, store, run.TaskID)
		return updated, nil
	}
	s.resumeWorkflowReply(ctx, store, run.TaskID)
	// 审批附言：先作为排队用户留言落库（用户在时间线里立刻能看到），等这一轮
	// 收尾后由 driver 交给下一轮（route 模式下就是 Router）。必须是「先排队再
	// 唤醒」：这一轮可能在本请求返回前就结算，结算钩子才是唯一的投递点。
	// 驳回没有「下一轮」，附言不排队。
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		activitySvc, err := s.ActivityServiceForRoot(rootID)
		if err != nil {
			log.Printf("[kanban/human-gate] note queue skipped task=%s err=%v", run.TaskID, err)
		} else {
			// 附言走任务对话留言：真值是 message_queue 的一行，不再落活动占位行。
			// commentID 是调用方给的稳定 id，用它做幂等键；没给就每次新投递。
			clientMessageID := strings.TrimSpace(commentID)
			if clientMessageID == "" {
				clientMessageID = "gate-note:" + newID("cmsg")
			} else {
				clientMessageID = "gate-note:" + clientMessageID
			}
			if _, _, err := activitySvc.PostTaskMessage(ctx, TaskMessageInput{
				RootID:          rootID,
				TaskID:          run.TaskID,
				Body:            trimmed,
				ClientMessageID: clientMessageID,
				Source:          "workflow-gate:" + runflowNode.ID,
			}); err != nil {
				log.Printf("[kanban/human-gate] note queue failed task=%s err=%v", run.TaskID, err)
			}
		}
	}
	if err := s.WakeRunflow(ctx, rootID, run.TaskID, "human_gate_approved"); err != nil {
		return updated, err
	}
	// approve 的调用方拿到的 RunflowNode 必须已经反映下游推进结果（HTTP/WS 响应
	// 与旧同步语义一致）。实际推进仍由 per-task driver 单飞执行。
	//
	// 但等待必须有界：审批本身已落库并唤醒 driver，下游若是一个几分钟的 Agent
	// 回合，请求不能替它等完。超时只表示响应里暂时看不到下游结果，不是失败。
	waitCtx, cancel := context.WithTimeout(ctx, workflowGateSyncWait)
	defer cancel()
	if err := s.WaitRunflowIdle(waitCtx, rootID, run.TaskID); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return updated, err
		}
	}
	return updated, nil
}

// decideExistingHumanGate keeps duplicate-call semantics in one place: a repeat
// of the already-recorded decision is a no-op, anything else is an error.
func (s *Service) decideExistingHumanGate(ctx context.Context, store *TaskStore, run *Runflow, runflowNode RunflowNode, decision, commentID string) (RunflowNode, error) {
	desired := RunflowNodeSuccess
	if strings.TrimSpace(decision) == "reject" {
		desired = RunflowNodeCancelled
	}
	if runflowNode.Status == desired {
		return runflowNode, nil
	}
	if runflowNode.Status == RunflowNodeSuccess || runflowNode.Status == RunflowNodeCancelled {
		return RunflowNode{}, ErrWorkflowHumanGateAlreadyDecided
	}
	return RunflowNode{}, ErrWorkflowHumanGateNotWaiting
}

func (s *Service) broadcastTask(ctx context.Context, store *TaskStore, taskID string) {
	if s.Runner == nil {
		return
	}
	if detail, err := store.GetDetail(ctx, taskID); err == nil {
		s.Runner.TaskUpdated(detail.Task.RootID, detail)
	}
}
