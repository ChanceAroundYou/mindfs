package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// 状态收敛的针对性护栏：退役词表被拒绝、pending_reason 只是诊断、
// 成功任务不留可调度的节点、历史迁移按既定映射收敛。

func TestRetiredTaskStateVocabulary(t *testing.T) {
	for _, retired := range []string{"paused", "waiting_user", "fail", "failed", "queued"} {
		if taskStatusAllowed(retired) {
			t.Errorf("taskStatusAllowed(%q) = true, want false", retired)
		}
	}
	for _, live := range []string{StatusPending, StatusRunning, StatusSuccess, StatusCancelled} {
		if !taskStatusAllowed(live) {
			t.Errorf("taskStatusAllowed(%q) = false, want true", live)
		}
	}
	ctx := context.Background()
	store, _, _, _ := newWorkflowCommentFixture(t, "wf-retired-task-state", "wf-retired-task-run",
		WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent}}})
	task, err := store.GetTask(ctx, "wf-retired-task-state")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	for _, retired := range []string{"paused", "waiting_user", "fail"} {
		if err := store.UpdateTaskStatus(ctx, task.ID, retired, false); !errors.Is(err, ErrTaskStatusRetired) {
			t.Errorf("UpdateTaskStatus(%q) err=%v, want ErrTaskStatusRetired", retired, err)
		}
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusRunning, false); err != nil {
		t.Errorf("UpdateTaskStatus(running): %v", err)
	}
}

func TestRetiredNodeStateVocabulary(t *testing.T) {
	for _, retired := range []string{"queued", "waiting_user", "unknown"} {
		if workflowNodeStatusValid(retired) {
			t.Errorf("workflowNodeStatusValid(%q) = true, want false", retired)
		}
	}
	for _, live := range []string{
		RunflowNodePending, RunflowNodeRunning, RunflowNodeSuccess,
		RunflowNodeFail, RunflowNodeSkipped, RunflowNodeCancelled,
	} {
		if !workflowNodeStatusValid(live) {
			t.Errorf("workflowNodeStatusValid(%q) = false, want true", live)
		}
	}
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-retired-node-state", "wf-retired-node-run",
		WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent}}})
	for _, retired := range []string{"queued", "waiting_user", "unknown"} {
		_, _, err := store.CommitWorkflowNodeTransition(ctx, run, WorkflowNodeTransition{
			RunflowNode: RunflowNode{
				ID: runflowNodeID(run.ID, "a", "", 0), RunID: run.ID, NodeID: "a",
				Status: retired,
			},
			EventType: WorkflowEventNodeStatusSet,
		})
		if err == nil {
			t.Errorf("CommitWorkflowNodeTransition(%q) err=nil, want rejection", retired)
		}
	}
}

// TestPendingReasonDoesNotGateScheduling 钉住「pending_reason 只是诊断」：
// 调度器只认事实（依赖、park 标记），不按 pending_reason 跑第二套状态机。
// 带诊断原因但没有 park 标记的 pending 仍可被启动；带 park 标记的才排除。
func TestPendingReasonDoesNotGateScheduling(t *testing.T) {
	run := &Runflow{
		ID: "run-sched",
		Graph: WorkflowDefinition{
			Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent}, {ID: "b", Kind: NodeKindAgent}},
			Edges: []WorkflowEdge{{From: "a", To: "b"}},
		},
		NodeStates:  map[string]string{"a": RunflowNodePending, "b": RunflowNodePending},
		NodeOutputs: map[string]map[string]any{},
	}
	ready, _, err := EngineReadyNodes(run)
	if err != nil || len(ready) != 1 || ready[0] != "a" {
		t.Fatalf("plain pending ready=%v err=%v, want [a]", ready, err)
	}
	run.NodeOutputs["a"] = parkRunflowOutput(map[string]any{}, RunflowNodePendingReasonAwaitingAnswer)
	ready, _, err = EngineReadyNodes(run)
	if err != nil || len(ready) != 0 {
		t.Fatalf("parked pending ready=%v err=%v, want none", ready, err)
	}
	run.NodeOutputs["a"] = map[string]any{}
	ready, _, err = EngineReadyNodes(run)
	if err != nil || len(ready) != 1 || ready[0] != "a" {
		t.Fatalf("ready=%v err=%v, want [a] (pending_reason is diagnostic only)", ready, err)
	}
}

// TestSuccessTaskRequiresSettledNodes 钉住完成一致性：成功任务不得留下
// running 或「还没跑」的普通 pending；停在诊断上的 pending 是冻结证据，放行。
func TestSuccessTaskRequiresSettledNodes(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "wf-settled", "wf-settled-run",
		WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent}}})
	plain := RunflowNode{
		ID: runflowNodeID(run.ID, "a", "", 0), RunID: run.ID, NodeID: "a",
		Status: RunflowNodePending,
	}
	if _, won, err := store.ClaimRunflowNode(ctx, plain); err != nil || !won {
		t.Fatalf("claim plain: won=%v err=%v", won, err)
	}
	if err := svc.guardSuccessNodeConsistency(ctx, store, run.ID, StatusSuccess); err == nil {
		t.Fatal("guard accepted plain pending node, want rejection")
	}
	if err := store.BeginRunflowNode(ctx, plain, time.Now().UTC()); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	if err := svc.guardSuccessNodeConsistency(ctx, store, run.ID, StatusSuccess); err == nil {
		t.Fatal("guard accepted running node, want rejection")
	}
	// 停在诊断上的 pending（等待回答 + park 标记）：冻结证据，放行。
	parked := parkRunflowOutput(map[string]any{}, RunflowNodePendingReasonAwaitingAnswer)
	parkedJSON, err := json.Marshal(parked)
	if err != nil {
		t.Fatalf("marshal parked: %v", err)
	}
	if _, err := store.db.Exec(
		`UPDATE runflow_nodes SET status=?, pending_reason=?, output_json=? WHERE id=?`,
		RunflowNodePending, RunflowNodePendingReasonAwaitingAnswer, string(parkedJSON), plain.ID,
	); err != nil {
		t.Fatalf("park row: %v", err)
	}
	if err := svc.guardSuccessNodeConsistency(ctx, store, run.ID, StatusSuccess); err != nil {
		t.Fatalf("guard rejected parked pending: %v", err)
	}
	// 终态节点一律放行。
	for _, terminal := range []string{RunflowNodeSuccess, RunflowNodeFail, RunflowNodeSkipped, RunflowNodeCancelled} {
		if _, err := store.db.Exec(`UPDATE runflow_nodes SET status=?, pending_reason='' WHERE id=?`, terminal, plain.ID); err != nil {
			t.Fatalf("set %s: %v", terminal, err)
		}
		if err := svc.guardSuccessNodeConsistency(ctx, store, run.ID, StatusSuccess); err != nil {
			t.Fatalf("guard rejected terminal %s: %v", terminal, err)
		}
	}
	// 非 success 目标不做这条守卫。
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status=? WHERE id=?`, RunflowNodeRunning, plain.ID); err != nil {
		t.Fatalf("set running: %v", err)
	}
	if err := svc.guardSuccessNodeConsistency(ctx, store, run.ID, StatusCancelled); err != nil {
		t.Fatalf("non-success target should not be guarded: %v", err)
	}
}

// TestStateMigrationMapsLegacyStates 钉住历史迁移的既定映射：
// fail → cancelled（保留原因）；paused/waiting_user/queued → pending；
// 节点 queued/waiting_user → pending（原因尽力从输出推断）；unknown → pending + recovery_required；
// 投影里的退役值同步重映射。
func TestStateMigrationMapsLegacyStates(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "wf-mig", "wf-mig-run",
		WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent}}})
	task, err := store.GetTask(ctx, "wf-mig")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	// 三条历史节点行：queued / waiting_user(带 prompt) / unknown。
	rows := []RunflowNode{
		{ID: runflowNodeID(run.ID, "mig-queued", "", 0), RunID: run.ID, NodeID: "mig-queued", Status: RunflowNodePending},
		{ID: runflowNodeID(run.ID, "mig-waiting", "", 0), RunID: run.ID, NodeID: "mig-waiting", Status: RunflowNodePending},
		{ID: runflowNodeID(run.ID, "mig-unknown", "", 0), RunID: run.ID, NodeID: "mig-unknown", Status: RunflowNodePending},
	}
	for _, row := range rows {
		if _, won, err := store.ClaimRunflowNode(ctx, row); err != nil || !won {
			t.Fatalf("claim %s: won=%v err=%v", row.NodeID, won, err)
		}
	}
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status='queued' WHERE id=?`, rows[0].ID); err != nil {
		t.Fatalf("legacy queued: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status='waiting_user', output_json=? WHERE id=?`,
		`{"prompt":"确认可以上线"}`, rows[1].ID); err != nil {
		t.Fatalf("legacy waiting_user: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status='unknown' WHERE id=?`, rows[2].ID); err != nil {
		t.Fatalf("legacy unknown: %v", err)
	}
	// 历史任务状态：fail（带原因）与 paused。
	if _, err := store.db.Exec(`UPDATE tasks SET status='fail', result_summary=? WHERE id=?`, "legacy fail reason", task.ID); err != nil {
		t.Fatalf("legacy fail task: %v", err)
	}
	if err := store.migrateTaskNodeStates(); err != nil {
		t.Fatalf("migrateTaskNodeStates: %v", err)
	}
	for _, want := range []struct {
		id     string
		status string
		reason string
	}{
		{rows[0].ID, RunflowNodePending, ""},
		{rows[1].ID, RunflowNodePending, RunflowNodePendingReasonAwaitingApproval},
		{rows[2].ID, RunflowNodePending, RunflowNodePendingReasonRecoveryRequired},
	} {
		var status, reason string
		if err := store.db.QueryRow(`SELECT status, pending_reason FROM runflow_nodes WHERE id=?`, want.id).
			Scan(&status, &reason); err != nil {
			t.Fatalf("reload %s: %v", want.id, err)
		}
		if status != want.status || reason != want.reason {
			t.Errorf("node %s = (%q,%q), want (%q,%q)", want.id, status, reason, want.status, want.reason)
		}
	}
	var taskStatus, lastError string
	if err := store.db.QueryRow(`SELECT status, last_error FROM tasks WHERE id=?`, task.ID).
		Scan(&taskStatus, &lastError); err != nil {
		t.Fatalf("reload task: %v", err)
	}
	if taskStatus != StatusCancelled {
		t.Errorf("task status = %q, want cancelled", taskStatus)
	}
	if lastError != "legacy fail reason" {
		t.Errorf("task last_error = %q, want legacy reason preserved", lastError)
	}
	// 投影重映射：写入退役投影值后再迁移一次，必须全部归入 pending。
	states := map[string]string{"mig-queued": "queued", "mig-waiting": "waiting_user", "mig-unknown": "unknown"}
	statesJSON, err := json.Marshal(states)
	if err != nil {
		t.Fatalf("marshal states: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE runflows SET node_states_json=? WHERE id=?`, string(statesJSON), run.ID); err != nil {
		t.Fatalf("seed projection: %v", err)
	}
	if err := store.migrateTaskNodeStates(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var projectionJSON string
	if err := store.db.QueryRow(`SELECT node_states_json FROM runflows WHERE id=?`, run.ID).Scan(&projectionJSON); err != nil {
		t.Fatalf("reload projection: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(projectionJSON), &got); err != nil {
		t.Fatalf("unmarshal projection: %v", err)
	}
	for nodeID, status := range got {
		if status != RunflowNodePending {
			t.Errorf("projection %s = %q, want pending", nodeID, status)
		}
	}
	// 第二次迁移是幂等的：行与任务都保持收敛后的值。
	if err := store.migrateTaskNodeStates(); err != nil {
		t.Fatalf("third migrate: %v", err)
	}
}
