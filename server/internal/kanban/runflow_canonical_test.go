package kanban

import (
	"context"
	"testing"
	"time"
)

func TestRunflowCanonicalRead(t *testing.T) {
	s, _, run := briefFixture(t)
	startWorkflowAgentNode(t, s, run.ID, "fix", "sess-1")
	if err := s.SaveRunflow(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunflowByID(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeStates["fix"] != RunflowNodeRunning {
		t.Fatalf("stale state: %v", got.NodeStates)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('runflows') WHERE name IN ('node_states_json','node_outputs_json')`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("redundant columns=%d err=%v", count, err)
	}
}

// Fixture rows supply execution metadata for graph-seeded facts. Production uses CAS only.
func (s *TaskStore) UpsertRunflowNode(ctx context.Context, n RunflowNode) error {
	input, err := marshalWorkflowJSON(n.Input)
	if err != nil {
		return err
	}
	output, err := marshalWorkflowJSON(n.Output)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	started, finished := "", ""
	if !n.StartedAt.IsZero() {
		started = n.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	if !n.FinishedAt.IsZero() {
		finished = n.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO runflow_nodes(id,run_id,node_id,loop_path,iteration,agent,model,capability_basis,session_key,binding_version,execution_gen,status,pending_reason,input_json,output_json,started_at,finished_at,worktree_id,worktree_path,worktree_branch,not_before,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,node_id,loop_path,iteration) DO UPDATE SET id=excluded.id,agent=excluded.agent,model=excluded.model,capability_basis=excluded.capability_basis,session_key=excluded.session_key,status=excluded.status,pending_reason=excluded.pending_reason,input_json=excluded.input_json,output_json=excluded.output_json,started_at=excluded.started_at,finished_at=excluded.finished_at,worktree_id=excluded.worktree_id,worktree_path=excluded.worktree_path,worktree_branch=excluded.worktree_branch,not_before=excluded.not_before,updated_at=excluded.updated_at`, n.ID, n.RunID, n.NodeID, n.LoopPath, n.Iteration, n.Agent, n.Model, n.CapabilityBasis, n.SessionKey, n.BindingVersion, n.ExecutionGen, n.Status, n.PendingReason, input, output, started, finished, n.WorktreeID, n.WorktreePath, n.WorktreeBranch, n.NotBefore, now, now)
	return err
}
