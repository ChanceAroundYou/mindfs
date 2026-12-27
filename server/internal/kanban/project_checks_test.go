package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectChecksApprovedWorkerReport(t *testing.T) {
	f := lcNewWakeRouteFixture(t)
	ctx := context.Background()
	id := lcCutoverTaskID
	binding := f.bindTask(id, 1)
	lcControlToProject(t, f, id)
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git: %v %s", e, out)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	report := filepath.Join(dir, "report.xml")
	xml := `<testsuites><testsuite><testcase name="ok"/><testcase name="bad"><failure>no</failure></testcase><testcase name="skip"><skipped/></testcase></testsuite></testsuites>`
	if err := os.WriteFile(report, []byte(xml), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "report.xml")
	git("commit", "-m", "report")
	if err := f.e.store.setWorktreeRefs(ctx, id, f.root, dir, true); err != nil {
		t.Fatal(err)
	}
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{ID: "tests", Kind: NodeKindAgent, Params: map[string]any{"project_check_report": "report.xml"}}}}
	run := &Runflow{ID: "check-run", TaskID: id, Version: "wf:v1", Revision: 1, Graph: graph, GraphHash: WorkflowGraphHash(graph)}
	if err := f.e.store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	node := RunflowNode{ID: "check-node", RunID: run.ID, NodeID: "tests", Status: RunflowNodeSuccess, SessionKey: "worker-check", WorktreePath: dir}
	if err := f.e.store.UpsertRunflowNode(ctx, node); err != nil {
		t.Fatal(err)
	}

	project := binding.ProjectID
	var err error
	if _, err = f.svc.ObserveProjectCheck(ctx, f.root, project, id, run.ID, "tests"); err == nil {
		t.Fatal("unapproved workflow accepted")
	}
	if _, err = f.e.store.db.ExecContext(ctx, `INSERT INTO project_authorized_actions(project_id,node_id,root_id,root_instance,revision,action_id,scope,recorded_at) VALUES(?,?,?,?,?,?,?,?)`, binding.Ref.ProjectID, binding.Ref.NodeID, binding.Ref.RootID, binding.Ref.RootInstance, binding.Ref.Revision, "check-action", projectActionScopeStartWorkflow, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = f.e.store.db.ExecContext(ctx, `INSERT INTO router_launch_effects(decision_id,seq,kind,started,run_id,created_at,started_at) VALUES(?,0,?,1,?,?,?)`, "check-action", string(RouterActionRunWorkflow), run.ID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	state, err := f.e.store.ProjectCutover().ResolveTask(ctx, f.root, id)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := json.Marshal(projectCutoverExecutionEvidence{Version: cutoverExecutionEvidenceVersion, EffectID: "effect", Side: string(ProjectCutoverSideProject), Entrypoint: cutoverExecutionEntryProject, Kind: string(RouterActionRunWorkflow), ActionID: "check-action", TaskID: id, RunID: run.ID, GraphDigest: run.GraphHash})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.store.db.ExecContext(ctx, `INSERT INTO project_task_cutover_claims(root_id,task_id,effect_id,side,state,generation,binding_revision,binding_hash,evidence_json,run_id,created_at,updated_at) VALUES(?,?,?,'project','resolved',?,?,?,?,?,?,?)`, f.root, id, "effect", state.Generation, binding.Revision, "fixture", string(evidence), run.ID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	hookDir := t.TempDir()
	marker := filepath.Join(hookDir, "executed")
	hook := filepath.Join(hookDir, "fsmonitor")
	if err = os.WriteFile(hook, []byte("#!/bin/sh\nprintf executed > "+marker+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	git("config", "core.fsmonitor", hook)
	got, err := f.svc.ObserveProjectCheck(ctx, f.root, project, id, run.ID, "tests")
	if err != nil {
		t.Fatal(err)
	}
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatalf("configured fsmonitor executed during inspection: %v", e)
	}
	if got.Source != "worker_report" || got.Result != "reported_fail" || got.Tests != 3 || got.Failures != 1 || got.Skipped != 1 || got.ReportSHA256 == "" || !strings.Contains(got.Output, "testcase") {
		t.Fatalf("result=%+v", got)
	}
	got, err = f.svc.ProjectCheckStatus(ctx, f.root, project, id, run.ID, "tests")
	if err != nil || got.Stale {
		t.Fatalf("stored=%+v err=%v", got, err)
	}
	// Even when Git does not report an altered generated artifact, the stored
	// content digest must invalidate its observation.
	git("update-index", "--assume-unchanged", "report.xml")
	if err = os.WriteFile(report, []byte(`<testsuite><testcase name="changed"/></testsuite>`), 0600); err != nil {
		t.Fatal(err)
	}
	clean, e := CaptureProjectDeliveryBaseline(ctx, dir)
	if e != nil || clean.Dirty {
		t.Fatalf("test requires Git-clean altered report: %+v %v", clean, e)
	}
	got, err = f.svc.ProjectCheckStatus(ctx, f.root, project, id, run.ID, "tests")
	if err != nil || !got.Stale {
		t.Fatalf("dirty report accepted: %+v %v", got, err)
	}
	if _, err = f.svc.ObserveProjectCheck(ctx, f.root, "other-project", id, run.ID, "tests"); err == nil {
		t.Fatal("foreign project accepted")
	}
	graph.Nodes[0].Params["project_check_report"] = "../escape.xml"
	raw, err := json.Marshal(graph)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.store.db.ExecContext(ctx, `UPDATE runflows SET graph_json=?,graph_hash=? WHERE id=?`, string(raw), WorkflowGraphHash(graph), run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.ObserveProjectCheck(ctx, f.root, project, id, run.ID, "tests"); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("unapproved graph change accepted: %v", err)
	}
	// Simulate approval of this unsafe declaration too, so the path guard is
	// tested independently of graph-digest mismatch.
	var ev projectCutoverExecutionEvidence
	if err = json.Unmarshal(evidence, &ev); err != nil {
		t.Fatal(err)
	}
	ev.GraphDigest = WorkflowGraphHash(graph)
	evidence, err = json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.store.db.ExecContext(ctx, `UPDATE project_task_cutover_claims SET evidence_json=? WHERE root_id=? AND task_id=? AND effect_id=?`, string(evidence), f.root, id, "effect"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.ObserveProjectCheck(ctx, f.root, project, id, run.ID, "tests"); err == nil {
		t.Fatal("report outside workspace accepted")
	}

}

func TestProjectCheckJUnitValidation(t *testing.T) {
	for _, raw := range []string{`<bad><testcase/></bad>`, `<testsuite/>`, `<!DOCTYPE testsuite><testsuite><testcase/></testsuite>`, `<testsuite><testcase>`, `<testsuite><testcase/></testsuite><testsuite><testcase/></testsuite>`, `<testsuites><testcase/></testsuites>`} {
		if _, _, _, _, err := projectCheckJUnit([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	n, f, e, s, err := projectCheckJUnit([]byte(`<testsuite><testcase/><testcase><error/></testcase><testcase><skipped/></testcase></testsuite>`))
	if err != nil || n != 3 || f != 0 || e != 1 || s != 1 {
		t.Fatalf("counts=%d,%d,%d,%d err=%v", n, f, e, s, err)
	}
}
