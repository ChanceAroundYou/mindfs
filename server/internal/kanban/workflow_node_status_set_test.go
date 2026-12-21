package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
)

// unknown 不该是终点。这一组钉住「Router 读清会话之后把临时状态定成真实结论」的
// 出路，以及它不能越过的边界。
//
// 现场：pc-wsl #23 的 repair 节点被启动对账标成 unknown，会话里活其实干完了，
// Router 只能反复说「工具不可用」，既不能定论也不能让下游继续。

func nodeStatusHarness(t *testing.T, runID string) (*Service, fs.RootInfo, *TaskStore, Task, *Runflow) {
	t.Helper()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("node-1"), runID)
	return svc, root, store, task, run
}

func setNodeStatusTo(t *testing.T, store *TaskStore, nr RunflowNode, status string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status = ? WHERE id = ?`, status, nr.ID); err != nil {
		t.Fatalf("seed status: %v", err)
	}
	nr.Status = status
	return status
}

func TestSetNodeStatusResolvesUnknownToSuccess(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-status-success")
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodePending,
		PendingReason: RunflowNodePendingReasonRecoveryRequired,
	})
	setNodeStatusTo(t, store, nr, RunflowNodePending)

	if err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess, "会话里 237 次工具调用、修复已落盘"); err != nil {
		t.Fatalf("SetNodeStatusForRouter: %v", err)
	}
	got := nodeStatusNow(t, store, nr.ID)
	if got != RunflowNodeSuccess {
		t.Fatalf("status = %s, want %s", got, RunflowNodeSuccess)
	}
}

func TestSetNodeStatusRejectsLiveNodes(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-status-live")
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodeRunning,
	})
	err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess, "活干完了")
	if !errors.Is(err, ErrRunflowNodeNotActionable) {
		t.Fatalf("err = %v, want ErrRunflowNodeNotActionable for a running node", err)
	}
	if got := nodeStatusNow(t, store, nr.ID); got != RunflowNodeRunning {
		t.Fatalf("status changed to %s; a running node must not be rewritten", got)
	}
}

func TestSetNodeStatusRejectsEmptyReason(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-status-noreason")
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodePending,
	})
	err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess, "   ")
	if err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("err = %v, want a reason requirement", err)
	}
}

func TestSetNodeStatusRejectsUnsettableTarget(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-status-badtarget")
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodePending,
	})
	// running 不是能「设定」的状态：它由 driver 在真的拉起 attempt 时写。
	if err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeRunning, "还在跑"); err == nil {
		t.Fatal("setting a node to running was accepted")
	}
}

func TestSetNodeStatusRecordsFromToAndReason(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-status-audit")
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID: runflowNodeID(run.ID, "node-1", "", 0), RunID: run.ID,
		NodeID: "node-1", Status: RunflowNodeCancelled,
	})
	setNodeStatusTo(t, store, nr, RunflowNodeCancelled)

	if err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSkipped, "这一轮的活由别的节点做了"); err != nil {
		t.Fatalf("SetNodeStatusForRouter: %v", err)
	}
	ctx := context.Background()
	var eventType, payload string
	if err := store.db.QueryRowContext(ctx,
		`SELECT type, payload_json FROM runflow_events WHERE node_run_id = ? ORDER BY seq DESC LIMIT 1`, nr.ID,
	).Scan(&eventType, &payload); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if eventType != WorkflowEventNodeStatusSet {
		t.Fatalf("event type = %s, want %s", eventType, WorkflowEventNodeStatusSet)
	}
	// 「谁把状态改成什么、凭什么」必须留在事件里，否则这条改动不可核。
	for _, want := range []string{RunflowNodeCancelled, RunflowNodeSkipped, "别的节点做了"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("payload %q missing %q", payload, want)
		}
	}
}

func nodeStatusNow(t *testing.T, store *TaskStore, runflowNodeID string) string {
	t.Helper()
	var status string
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT status FROM runflow_nodes WHERE id = ?`, runflowNodeID).Scan(&status); err != nil {
		t.Fatalf("query status: %v", err)
	}
	return status
}

// 校验层：定成 success 是最重的一步（等于宣称活干完了、下游可以继续），必须有据。
// retry_node 对 unknown 要求转录证据是为了防重复启动；定状态不开新尝试，所以那道
// 闸不适用于 queued/fail/skipped，只压在 success 上。
func TestSetNodeStatusSuccessRequiresTranscriptEvidence(t *testing.T) {
	obs := &SupervisionObservation{
		UnknownNodes: []SupervisionNodeState{{NodeID: "repair", RunflowNodeID: "nr-1"}},
	}
	base := RouterAction{Kind: RouterActionSetNodeStatus, NodeID: "repair", RunflowNodeID: "nr-1",
		Body: "会话里活干完了", Status: RunflowNodeSuccess}

	if err := validateSetNodeStatusAction(&SituationBrief{}, obs, base); err == nil {
		t.Fatal("success without transcript evidence was accepted")
	}
	// brief 带了 progress 就算有证据。
	withProgress := &SituationBrief{Supervision: &SupervisionObservation{
		UnknownNodes: []SupervisionNodeState{{NodeID: "repair", RunflowNodeID: "nr-1", Progress: &NodeProgressView{}}},
	}}
	if err := validateSetNodeStatusAction(withProgress, obs, base); err != nil {
		t.Fatalf("success with brief progress rejected: %v", err)
	}
	// 定成 queued 不需要同一种证据：那是「重排一次」，不是宣称结论。
	queued := base
	queued.Status = RunflowNodePending
	if err := validateSetNodeStatusAction(&SituationBrief{}, obs, queued); err != nil {
		t.Fatalf("queued without transcript evidence rejected: %v", err)
	}
}

func TestSetNodeStatusRejectsTargetsOutsideResolvableList(t *testing.T) {
	obs := &SupervisionObservation{
		OpenNodes: []SupervisionNodeState{{NodeID: "build", RunflowNodeID: "nr-0"}},
	}
	action := RouterAction{Kind: RouterActionSetNodeStatus, NodeID: "build", Body: "活干完了", Status: RunflowNodeSuccess}
	if err := validateSetNodeStatusAction(&SituationBrief{}, obs, action); err == nil {
		t.Fatal("a node that is not cancelled/unknown/fail was accepted as a set_node_status target")
	}
}

func TestBriefOffersSetNodeStatusOnlyForResolvableStatuses(t *testing.T) {
	node := WorkflowNode{ID: "repair", Kind: NodeKindAgent}
	for _, tc := range []struct {
		status, reason string
		want           bool
	}{
		{RunflowNodePending, "", false},                                      // 还没跑：没有结论可定
		{RunflowNodePending, RunflowNodePendingReasonRecoveryRequired, true}, // recovery-pending 要定真实结论
		{RunflowNodeCancelled, "", true},
		{RunflowNodeFail, "", true},
		{RunflowNodeSuccess, "", false},
		{RunflowNodeRunning, "", false},
	} {
		found := false
		for _, a := range briefNodeActions(node, tc.status, tc.reason, false) {
			if a == "set_node_status" {
				found = true
			}
		}
		if found != tc.want {
			t.Fatalf("status %s reason %q: set_node_status offered=%v, want %v", tc.status, tc.reason, found, tc.want)
		}
	}
}
