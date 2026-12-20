package kanban

import (
	"context"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 「结论没被核对过」那一档的出路（2026-12-17）。
//
// 现场：节点被结果转换器兜底成 done（internal/api/workflow_output.go 打 unverified），
// 完成契约在这条上不成立；而 Router 对它一个动作都没有 —— set_node_status 只收
// cancelled/unknown/fail，retry_node 只收失败节点。缺口只能停在「等用户确认」上，
// 而确认动作从来没有生产调用方，任务就一轮轮 park。这一档砍掉之后必须给 Router
// 一条真出路：读会话判清，干完了定论，没干完补做。

// unverifiedRunflowNode 造一行「跑成功了但结论没核对过」的顶层节点行。
func unverifiedRunflowNode(t *testing.T, svc *Service, store *TaskStore, root fs.RootInfo, run *Runflow, nodeID string, attempt int) RunflowNode {
	t.Helper()
	output := map[string]any{
		"outcome": "done", "unverified": true, "summary": "转换器兜底出来的结论",
		"changes": []string{"server/main.go"},
	}
	nr := insertRunflowNode(t, svc, store, root, RunflowNode{
		ID:      runflowNodeID(run.ID, nodeID, "", 0, attempt),
		RunID:   run.ID,
		NodeID:  nodeID,
		Attempt: attempt,
		Status:  RunflowNodeSuccess,
		Output:  output,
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
	for _, a := range briefNodeActions(node, RunflowNodeSuccess, true) {
		if a == "set_node_status" {
			found = true
		}
	}
	if !found {
		t.Fatalf("actions = %v, want set_node_status for an unverified success", briefNodeActions(node, RunflowNodeSuccess, true))
	}
	if actions := briefNodeActions(node, RunflowNodeSuccess, false); len(actions) != 1 || actions[0] != "resume_node" {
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
	// 校验层认它当定论目标，否则 router_reconcile_node 会被整轮驳回。
	action := RouterAction{Kind: RouterActionSetNodeStatus, NodeID: "agent-1",
		RunflowNodeID: obs.UnverifiedNodes[0].RunflowNodeID, Body: "会话里活干完了，产出确实落盘", Status: RunflowNodeSuccess}
	// 定 success 必须有转录证据（防「没读过会话就宣称干完」）。
	obs.UnverifiedNodes[0].Progress = &NodeProgressView{}
	brief := &SituationBrief{Supervision: obs}
	if err := validateSetNodeStatusAction(brief, obs, action); err != nil {
		t.Fatalf("validateSetNodeStatusAction: %v", err)
	}
}

// 核对成功：状态不动，unverified 清掉，真实产出保住，事件记下凭什么。
func TestSettlingUnverifiedNodeKeepsItsOutput(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-unverified-verify")
	nr := unverifiedRunflowNode(t, svc, store, root, run, "node-1", 1)

	if err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess,
		"会话里 12 次工具调用，改动确实落盘"); err != nil {
		t.Fatalf("SetNodeStatusForRouter: %v", err)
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
		`SELECT type FROM workflow_run_events WHERE node_run_id = ? ORDER BY seq DESC LIMIT 1`, nr.ID,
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

	// Router 定论后落到库里的那一行：状态不变，unverified 清掉。
	ctx := context.Background()
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{
		ID: "run-c-build-1", RunID: f.run.ID, NodeID: "build", Attempt: 1, Status: RunflowNodeSuccess,
		Output: map[string]any{"outcome": "done", "summary": "转换器兜底出来的结论",
			"verified_by": "会话里活干完了"},
	}), "UpsertRunflowNode")

	if item := completionItem(t, f.evaluate(t), "build-done"); !item.Pass {
		t.Fatalf("item = %+v, want it to pass once the conclusion is verified", item)
	}
}

// 活没干完不能靠「定成 success」蒙过去：状态已是 success，只能走补做。
func TestSettlingUnverifiedNodeRefusesNonConclusionStatus(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-unverified-refuse")
	nr := unverifiedRunflowNode(t, svc, store, root, run, "node-1", 1)
	err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeFail, "其实没干完")
	if err == nil || !strings.Contains(err.Error(), "router_resume_node") {
		t.Fatalf("err = %v, want a refusal pointing at retry", err)
	}
}

// 核对过的结论不再接受第二次「定论」，也不把产出重写一遍。
func TestSettlingVerifiedConclusionIsRefused(t *testing.T) {
	svc, root, store, task, run := nodeStatusHarness(t, "run-unverified-twice")
	nr := unverifiedRunflowNode(t, svc, store, root, run, "node-1", 1)
	if err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess,
		"会话里活干完了"); err != nil {
		t.Fatalf("first settle: %v", err)
	}
	err := svc.SetNodeStatusForRouter(context.Background(), task.RootID, task.ID, nr.ID, RunflowNodeSuccess, "再定论一次")
	if err == nil {
		t.Fatal("a second settle was accepted; the conclusion is already verified")
	}
}
