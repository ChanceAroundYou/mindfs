package kanban

import "testing"

func TestRunflowProjectionMigration(t *testing.T) {
	s, _, r := briefFixture(t)
	startWorkflowAgentNode(t, s, r.ID, "fix", "sess-1")
	for _, q := range []string{`ALTER TABLE runflows ADD COLUMN node_states_json TEXT DEFAULT '{}'`, `ALTER TABLE runflows ADD COLUMN node_outputs_json TEXT DEFAULT '{}'`} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE runflows SET node_states_json='{"fix":"pending","loop":"success","stop":"cancelled"}',node_outputs_json='broken' WHERE id=?`, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.migrateRunflowProjections(); err == nil {
		t.Fatal("invalid JSON silently dropped")
	}
	if _, err := s.db.Exec(`UPDATE runflows SET node_outputs_json='{"loop":{"iteration":5}}' WHERE id=?`, r.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.migrateRunflowProjections(); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RunflowByID(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeStates["loop"] != "success" || got.NodeStates["stop"] != "cancelled" || got.NodeStates["fix"] != "running" || got.NodeOutputs["loop"]["iteration"] != float64(5) {
		t.Fatalf("%v %v", got.NodeStates, got.NodeOutputs)
	}
	n, err := s.RunflowNodeByKey(t.Context(), r.ID, "fix", "", 0)
	if err != nil || n.SessionKey != "sess-1" {
		t.Fatalf("session lost: %v %v", n, err)
	}
}
