package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// NodeStateCorrection 记录一个节点的投影：Changed 里是写进去的，Skipped 里带着没校正的理由。
type NodeStateCorrection struct {
	NodeID string `json:"node_id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// NodeStateReconcile 是一次投影校正的结果。
type NodeStateReconcile struct {
	RunID   string                `json:"run_id"`
	Changed []NodeStateCorrection `json:"changed"`
	Skipped []NodeStateCorrection `json:"skipped"`
	// Verified 是被核实的 unverified 结论：状态不动（一直是 success/skipped），
	// 只清掉 output 里的 unverified 并留下凭什么。
	Verified []NodeStateCorrection `json:"verified,omitempty"`
}

var ErrNodeStateReconcileNoRun = errors.New("no workflow run for this task")

// ReconcileNodeStateForRouter 把这一轮 Run 的节点投影校正回 RunflowNode 行事实；
// 显式目标落在「已收尾但结论没被核对过」（unverified）的节点上时，顺带核实它 ——
// 清掉 unverified、留下 verified_by，完成契约在这一项上才算成立。
//
// 投影只在节点收尾时写，attempt 开始不写它（BeginRunflowNode 之后只抬任务状态），
// 所以节点在跑的那段时间投影停在上一次结论上（#59：投影 pending、行 running）。
// 它只写 node_states_json 与 unverified 的证据资格：不重跑节点、不唤醒 driver、
// 不改任务状态；改变执行仍然只能走 cancel / retry / restore。
//
// 两类投影不校正，都带理由回报：没有行（没依据），以及投影已被 markRunflowSuperseded
// 冻成 cancelled（行还停在上一轮，校回去等于让被取代的 Run 复活）。
//
// 核实只发生在显式目标上：blanket 校正是对账，核实必须是看着会话做出的决定
// （证据口径由校验层把住，这里只落库留痕）。
func (s *Service) ReconcileNodeStateForRouter(ctx context.Context, rootID, taskID, nodeID, reason string) (NodeStateReconcile, error) {
	return s.reconcileNodeProjection(ctx, rootID, taskID, nodeID, reason, nil)
}

func (s *Service) reconcileNodeProjection(ctx context.Context, rootID, taskID, nodeID, reason string, expected *RunflowNode) (NodeStateReconcile, error) {
	store, _, err := s.loadForMove(ctx, rootID, taskID)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	run, ok, err := s.runflowForTask(ctx, store, taskID)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	if !ok || run == nil {
		return NodeStateReconcile{}, ErrNodeStateReconcileNoRun
	}
	nodeID = strings.TrimSpace(nodeID)
	reason = strings.TrimSpace(reason)
	runflowNodes, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return NodeStateReconcile{}, err
	}
	latest := latestRunflowNodeStatus(runflowNodes)
	out := NodeStateReconcile{RunID: run.ID}
	if expected != nil {
		nr := workflowLatestTopLevelRunflowNodes(runflowNodes)[nodeID]
		if expected.RunID != run.ID || nr.ID != expected.ID || nr.ExecutionGen != expected.ExecutionGen || nr.Status != expected.Status || nr.BindingVersion != expected.BindingVersion || nr.SessionKey != expected.SessionKey {
			return NodeStateReconcile{}, ErrProjectActionSubmitConflict
		}
	} else if nodeID != "" {
		if nr, found := latestRunflowNodeRow(runflowNodes, nodeID); found {
			settled := nr.Status == RunflowNodeSuccess || nr.Status == RunflowNodeSkipped
			if unverified, _ := nr.Output["unverified"].(bool); settled && unverified {
				verified, err := store.ConfirmRunflowNodeVerified(ctx, nr, reason)
				if err != nil {
					return NodeStateReconcile{}, err
				}
				if verified {
					out.Verified = append(out.Verified, NodeStateCorrection{
						NodeID: nodeID, From: "unverified", To: "verified", Reason: reason,
					})
				}
			}
		}
	}
	targets := make([]string, 0, len(run.Graph.Nodes))
	for _, node := range run.Graph.Nodes {
		if nodeID != "" && node.ID != nodeID {
			continue
		}
		targets = append(targets, node.ID)
	}
	if nodeID != "" && len(targets) == 0 {
		return NodeStateReconcile{}, fmt.Errorf("node %q is not in run %s", nodeID, run.ID)
	}
	for _, id := range targets {
		rowStatus := strings.TrimSpace(latest[id])
		from := strings.TrimSpace(run.NodeStates[id])
		if rowStatus == "" {
			out.Skipped = append(out.Skipped, NodeStateCorrection{NodeID: id, From: from,
				Reason: "no node run row: there is no execution fact to align to"})
			continue
		}
		if from == RunflowNodeCancelled {
			out.Skipped = append(out.Skipped, NodeStateCorrection{NodeID: id, From: from, To: rowStatus,
				Reason: "the run projection was frozen by supersede; aligning it back would resurrect a replaced run"})
			continue
		}
		if from == rowStatus {
			continue
		}
		out.Changed = append(out.Changed, NodeStateCorrection{NodeID: id, From: from, To: rowStatus,
			Reason: "aligned to the latest node run attempt"})
	}
	if len(out.Changed) == 0 && len(out.Verified) == 0 {
		return out, nil
	}
	if len(out.Changed) > 0 {
		if err := s.saveReconciledStates(ctx, store, run, out.Changed); err != nil {
			return NodeStateReconcile{}, err
		}
	}
	// 校正/核实都要留痕：谁改的、改了哪几个节点、为什么。
	if _, taskErr := store.GetTask(ctx, taskID); taskErr == nil {
		payload := map[string]any{
			"run_id": run.ID, "reason": strings.TrimSpace(reason),
		}
		if len(out.Changed) > 0 {
			payload["changed"] = reconcileAuditList(out.Changed)
		}
		if len(out.Verified) > 0 {
			payload["verified"] = reconcileAuditList(out.Verified)
		}
		_ = store.AddEvent(ctx, TaskEvent{
			ID: newID("event"), TaskID: taskID, Type: "workflow_node_state_reconciled",
			Payload:   eventPayload(payload),
			CreatedAt: time.Now().UTC(),
		})
	}
	return out, nil
}

// latestRunflowNodeRow 取某个顶层节点的唯一行（与 latestRunflowNodeStatus 同口径：
// 跳过 loop 行）。核实 unverified 要改行本身，不只要状态。
func latestRunflowNodeRow(runflowNodes []RunflowNode, nodeID string) (RunflowNode, bool) {
	for _, runflowNode := range runflowNodes {
		if runflowNode.LoopPath != "" || runflowNode.NodeID != nodeID {
			continue
		}
		return runflowNode, true
	}
	return RunflowNode{}, false
}

func reconcileAuditList(changes []NodeStateCorrection) []string {
	out := make([]string, 0, len(changes))
	for _, change := range changes {
		out = append(out, change.NodeID+":"+change.From+"->"+change.To)
	}
	return out
}

// saveReconciledStates replays only its own keys on a revision race, the same
// way the finish-time writer does; it never overwrites another writer's fields.
func (s *Service) saveReconciledStates(ctx context.Context, store *TaskStore, run *Runflow, changes []NodeStateCorrection) error {
	const attempts = 5
	for i := 0; i < attempts; i++ {
		if run.NodeStates == nil {
			run.NodeStates = map[string]string{}
		}
		for _, change := range changes {
			run.NodeStates[change.NodeID] = change.To
		}
		if err := store.SaveRunflow(ctx, run); err == nil {
			return nil
		} else if !errors.Is(err, ErrRunConflict) {
			return err
		}
		fresh, loadErr := store.RunflowByID(ctx, run.ID)
		if loadErr != nil {
			return loadErr
		}
		*run = *fresh
	}
	return fmt.Errorf("%w: node state reconcile lost %d revision races", ErrRunConflict, attempts)
}
