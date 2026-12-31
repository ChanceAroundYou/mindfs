package mindfs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 「结论没被核对过」那一档的出路（2026-12-17；计划 24 章收敛到 reconcile_node）。
//
// 现场：节点被结果转换器兜底成 done（internal/api/workflow_output.go 打 unverified），
// 完成契约在这条上不成立；而 Router 过去对它的出路是 set_node_status 直接定论 ——
// 那条「不带动作事实强制写入」的路径已随计划 24 章删除。现在唯一的核实入口是
// router_reconcile_node：读会话判清后对显式目标核实结论（清 unverified、留
// verified_by），活没干完则 resume_node 补做。

// nodeStatusHarness / nodeStatusNow 原在 workflow_node_status_set_test.go，
// 该文件随 set_node_status 退役删除；两个夹具被本文件与 workflow_node_control_test.go
// 共用，迁到这里。
func nodeStatusHarness(t *testing.T, runID string) (*Service, fs.RootInfo, *TaskStore, Task, *Runflow) {
	t.Helper()
	svc, root, store, task, run := newRuntimeHarness(t, agentGraph("node-1"), runID)
	return svc, root, store, task, run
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

// unverifiedRunflowNode 造一行「跑成功了但结论没核对过」的顶层节点行。
func unverifiedRunflowNode(t *testing.T, svc *Service, store *TaskStore, root fs.RootInfo, run *Runflow, nodeID string, attempt int) RunflowNode {
	t.Helper()
	output := map[string]any{
		"outcome": "done", "unverified": true, "summary": "转换器兜底出来的结论",
		"changes": []string{"server/main.go"},
	}
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID:     runflowNodeID(run.ID, nodeID, "", 0),
		RunID:  run.ID,
		NodeID: nodeID,
		Status: RunflowNodeSuccess,
		Output: output,
	})
	row, err := store.RunflowNodeByID(context.Background(), nr.ID)
	if err != nil {
		t.Fatalf("read back node run: %v", err)
	}
	unverified, _ := row.Output["unverified"].(bool)
	if !unverified {
		t.Fatalf("output = %+v, want the unverified marker persisted", row.Output)
	}
	return row
}

// Router 必须看得见这一档，并且对它有一个能执行的动作。
func TestUnverifiedNodeIsOfferedTheSettlingVerb(t *testing.T) {
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent}
	found := false
	for _, a := range briefNodeActions(node, RunflowNodeSuccess, "", true) {
		if a == "reconcile_node" {
			found = true
		}
	}
	if !found {
		t.Fatalf("actions = %v, want reconcile_node for an unverified success", briefNodeActions(node, RunflowNodeSuccess, "", true))
	}
	if actions := briefNodeActions(node, RunflowNodeSuccess, "", false); len(actions) != 1 || actions[0] != "resume_node" {
		t.Fatalf("actions = %v, a verified success only allows explicit reopen", actions)
	}
}

// 观测里单独成类：它不是失败节点（节点确实跑完了），并进 FailedNodes 会让
// 「可重试」和「没核对过」混成一件事。
func TestUnverifiedNodesAreTheirOwnBucket(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending"})
	unverifiedRunflowNode(t, f.svc, f.store, f.root, run, "agent-1", 1)
	task, err := f.store.GetTask(context.Background(), "task-1")
	must(t, err, "GetTask")
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})

	obs := f.svc.supervisionObservation(context.Background(), f.store, task, run, time.Now().UTC())
	if obs == nil {
		t.Fatal("observation nil")
	}
	if len(obs.UnverifiedNodes) != 1 || obs.UnverifiedNodes[0].NodeID != "agent-1" {
		t.Fatalf("unverified_nodes = %+v", obs.UnverifiedNodes)
	}
	for _, n := range obs.FailedNodes {
		if n.NodeID == "agent-1" {
			t.Fatal("an unverified node must not be presented as a failed node")
		}
	}
	// 校验层认它当核实目标，否则 router_reconcile_node 会被整轮驳回。
	action := RouterAction{Kind: RouterActionReconcileNodeState, NodeID: "agent-1",
		Body: "会话里活干完了，产出确实落盘"}
	// 核实必须有转录证据（防「没读过会话就宣称干完」）。
	obs.UnverifiedNodes[0].Progress = &NodeProgressView{}
	brief := &SituationBrief{Supervision: obs}
	if err := validateReconcileAction(brief, obs, action); err != nil {
		t.Fatalf("validateReconcileAction: %v", err)
	}
}

// 核对成功：状态不动，unverified 清掉，真实产出保住，事件记下凭什么。
func TestSettlingUnverifiedNodeKeepsItsOutput(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-unverified-verify")
	nr := unverifiedRunflowNode(t, svc, store, root, run, "node-1", 1)

	report, err := svc.ReconcileNodeStateForRouter(context.Background(), task.RootID, task.ID, "node-1",
		"会话里 12 次工具调用，改动确实落盘")
	if err != nil {
		t.Fatalf("ReconcileNodeStateForRouter: %v", err)
	}
	if len(report.Verified) != 1 || report.Verified[0].NodeID != "node-1" {
		t.Fatalf("verified = %+v, want node-1 reported as verified", report.Verified)
	}
	ctx := context.Background()
	row, err := store.RunflowNodeByID(ctx, nr.ID)
	if err != nil {
		t.Fatalf("read back node run: %v", err)
	}
	if row.Status != RunflowNodeSuccess {
		t.Fatalf("status = %s, want it unchanged (the node did finish)", row.Status)
	}
	if unverified, _ := row.Output["unverified"].(bool); unverified {
		t.Fatalf("output = %+v, unverified must be cleared after the Router settled it", row.Output)
	}
	// 核对不是重写产出：节点干了什么必须还在，否则证据反而丢了。
	if got := runflowNodeText(row, "summary"); !strings.Contains(got, "转换器兜底") {
		t.Fatalf("summary = %q, the node's real output was overwritten", got)
	}
	if !strings.Contains(runflowNodeText(row, "verified_by"), "落盘") {
		t.Fatalf("verified_by = %q, want the reason the Router settled on", runflowNodeText(row, "verified_by"))
	}
	var eventType string
	if err := store.db.QueryRowContext(ctx,
		`SELECT type FROM runflow_events WHERE node_run_id = ? ORDER BY seq DESC LIMIT 1`, nr.ID,
	).Scan(&eventType); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if eventType != WorkflowEventNodeVerified {
		t.Fatalf("event type = %s, want %s", eventType, WorkflowEventNodeVerified)
	}
}

// 核对之后完成契约必须放行 —— 这条把「出路」和「缺口」两端接上：同一行节点，
// unverified 在的时候不通过，清掉之后通过，且通过的只有证据资格这一点差别。
func TestSettlingUnverifiedNodeUnblocksTheCompletionContract(t *testing.T) {
	f := newCompletionFixture(t, nodeDoneContract())
	f.addAttempt(t, "build", RunflowNodeSuccess, map[string]any{
		"outcome": "done", "unverified": true, "summary": "转换器兜底出来的结论",
	}, "")

	blocked := completionItem(t, f.evaluate(t), "build-done")
	if blocked.Pass {
		t.Fatalf("item = %+v, an unverified conclusion must not pass", blocked)
	}

	// Router 核实后落到库里的那一行：状态不变，unverified 清掉。
	ctx := context.Background()
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{
		ID: fmt.Sprintf("%s-build", f.run.ID), RunID: f.run.ID, NodeID: "build", Status: RunflowNodeSuccess,
		Output: map[string]any{"outcome": "done", "summary": "转换器兜底出来的结论",
			"verified_by": "会话里活干完了"},
	}), "UpsertRunflowNode")

	if item := completionItem(t, f.evaluate(t), "build-done"); !item.Pass {
		t.Fatalf("item = %+v, want it to pass once the conclusion is verified", item)
	}
}

// 核实不能凭空：校验层要求理由说出会话里到底怎么样，且要有转录证据
// （brief 注入过进度或本回合读过转录），否则整条动作被驳回。
func TestReconcileOnUnverifiedNodeRequiresEvidence(t *testing.T) {
	obs := &SupervisionObservation{RunID: "run-unverified-gate",
		UnverifiedNodes: []SupervisionNodeState{{NodeID: "node-1"}}}
	brief := &SituationBrief{Supervision: obs}
	action := RouterAction{Kind: RouterActionReconcileNodeState, NodeID: "node-1", Body: "其实没干完"}
	err := validateReconcileAction(brief, obs, action)
	if err == nil || !strings.Contains(err.Error(), "transcript evidence") {
		t.Fatalf("err = %v, want a refusal demanding transcript evidence", err)
	}
	if err := validateReconcileAction(brief, obs,
		RouterAction{Kind: RouterActionReconcileNodeState, NodeID: "node-1"}); err == nil ||
		!strings.Contains(err.Error(), "reason") {
		t.Fatalf("err = %v, want a refusal demanding the reason", err)
	}
	// 读过会话之后同一条动作放行。
	obs.UnverifiedNodes[0].Progress = &NodeProgressView{}
	if err := validateReconcileAction(brief, obs, action); err != nil {
		t.Fatalf("with transcript evidence: %v", err)
	}
}

// 核对过的结论不再接受第二次「定论」：幂等空操作，产出与首次理由都不动。
func TestSettlingVerifiedConclusionIsRefused(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-unverified-twice")
	nr := unverifiedRunflowNode(t, svc, store, root, run, "node-1", 1)
	report, err := svc.ReconcileNodeStateForRouter(context.Background(), task.RootID, task.ID, "node-1",
		"会话里活干完了")
	if err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	if len(report.Verified) != 1 {
		t.Fatalf("verified = %+v, want the first call to verify", report.Verified)
	}
	second, err := svc.ReconcileNodeStateForRouter(context.Background(), task.RootID, task.ID, "node-1", "再定论一次")
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if len(second.Verified) != 0 {
		t.Fatalf("verified = %+v, a verified conclusion must not be re-verified", second.Verified)
	}
	row, err := store.RunflowNodeByID(context.Background(), nr.ID)
	if err != nil {
		t.Fatalf("read back node run: %v", err)
	}
	if got := runflowNodeText(row, "verified_by"); !strings.Contains(got, "会话里活干完了") {
		t.Fatalf("verified_by = %q, want the first reason unchanged", got)
	}
}
