package kanban

import (
	"strings"
	"testing"
)

// Regression (task #59, 2026-12-18): run-26260fac51aee14b carried
// node_states_json={"start":"pending"} while runflow_nodes had
// start::0:2 running. NodeStates is only written on Run-level transitions
// (cancel / human gate / runflow patch), never per attempt, so it drifts.
// The brief read NodeStates first, which meant Router saw a running node as
// pending and computed its action whitelist from that.
func TestBriefNodeCardPrefersRunflowNodeOverStaleProjection(t *testing.T) {
	store, svc, run := briefFixture(t)
	startWorkflowAgentNode(t, store, run.ID, "fix", "sess-1")
	if err := store.SaveRunflow(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	brief := buildDeliveryBrief(t, store, svc, StatusRunning)

	card := briefNodeCard(t, brief, "fix")
	if card.Status != RunflowNodeRunning {
		t.Fatalf("node card status = %q, want running: the projection is stale", card.Status)
	}
	if got := brief.LatestRun.NodeSummary[RunflowNodeRunning]; got != 1 {
		t.Fatalf("node_summary.running = %d, want 1", got)
	}
	if got := brief.LatestRun.NodeSummary[RunflowNodePending]; got != 0 {
		t.Fatalf("node_summary.pending = %d, want 0: a running node is not pending", got)
	}
	// 动作白名单跟着行走：按投影算出来的是「还没跑过」那一档（skip_node /
	// set_node_model），按行算出来的是在跑那一档。Router 能看见的出路必须是后者。
	want := strings.Join([]string{"cancel_node", "interrupt_node", "send_to_node", "update_node", "set_node_session"}, ",")
	if got := strings.Join(card.Actions, ","); got != want {
		t.Fatalf("card actions = %s, want %s: the whitelist must follow the run row", got, want)
	}
}

// 投影仍是兜底证据：#86 的恢复补写只落在投影上，没有行可优先，丢掉它就又看不见了。
func TestBriefNodeCardShowsPendingRowWithoutSession(t *testing.T) {
	store, svc, run := briefFixture(t)
	upsertBriefAttempt(t, store, run.ID, "fix", 1, RunflowNodePending, "")
	brief := buildDeliveryBrief(t, store, svc, StatusRunning)

	if card := briefNodeCard(t, brief, "fix"); card.Status != RunflowNodePending {
		t.Fatalf("node card status = %q, want unknown: with no run row the projection is the only evidence", card.Status)
	}
	if got := brief.LatestRun.NodeSummary[RunflowNodePending]; got != 1 {
		t.Fatalf("node_summary.unknown = %d, want 1", got)
	}
}

func briefNodeCard(t *testing.T, brief *SituationBrief, nodeID string) RouterBriefNode {
	t.Helper()
	if brief.LatestRun == nil {
		t.Fatal("brief.latest_run is nil")
	}
	for _, card := range brief.LatestRun.Nodes {
		if card.NodeID == nodeID {
			return card
		}
	}
	t.Fatalf("node %q missing from brief.latest_run.nodes", nodeID)
	return RouterBriefNode{}
}
