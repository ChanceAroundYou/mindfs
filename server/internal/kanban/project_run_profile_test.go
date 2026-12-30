package kanban

import (
	"strings"
	"testing"
	"time"
)

func TestProjectRunControlProfileGraph(t *testing.T) {
	run := &Runflow{Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "a", Kind: NodeKindAgent, Params: map[string]any{"agent": "claude", "model": "sonnet", "effort": "low"}}}}}
	high := "high"
	c := &projectRunControl{Mode: "edit", NodeID: "a", Profile: &projectRunProfile{Effort: &high}}
	graph, err := projectRunControlGraph(run, c)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := graph.node("a")
	if node.Params["effort"] != "high" || node.Params["agent"] != "claude" || node.Params["model"] != "sonnet" {
		t.Fatalf("bad profile: %#v", node.Params)
	}
	if run.Graph.Nodes[0].Params["effort"] != "low" {
		t.Fatal("mutated source graph")
	}
	c.Graph = &run.Graph
	if _, err = projectRunControlGraph(run, c); err == nil {
		t.Fatal("expected mutually exclusive graph/profile")
	}
}

func TestProjectRunConfigPreservesNodeAndConflicts(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	_, err := f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status='running', session_key='old-session' WHERE id='node-closeout'`)
	must(t, err, "running")
	run, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "run")
	effort := "high"
	c := &projectRunControl{Mode: "edit", Revision: run.Revision, Reason: "preset", NodeID: "build", Profile: &projectRunProfile{Effort: &effort}}
	graph, err := projectRunControlGraph(run, c)
	must(t, err, "graph")
	before, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "before")
	must(t, projectSaveRunConfig(ctx, f.store, run, graph), "save")
	after, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "after")
	if !runflowJSONEqual(before, after) {
		t.Fatalf("changed attempt: before=%+v after=%+v", before, after)
	}
	fresh, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "fresh")
	if fresh.Revision != 2 {
		t.Fatalf("revision %d", fresh.Revision)
	}
	if err := projectSaveRunConfig(ctx, f.store, &Runflow{ID: f.runID, TaskID: run.TaskID, Revision: 1, Graph: run.Graph}, graph); err == nil {
		t.Fatal("expected stale revision conflict")
	}
}

func TestProjectRunProfileQueuedAndRetryUseNewAdapter(t *testing.T) {
	for _, status := range []string{RunflowNodePending, RunflowNodeFail} {
		t.Run(status, func(t *testing.T) {
			f := newLCCloseout(t)
			ctx := t.Context()
			run, err := f.store.RunflowByID(ctx, f.runID)
			must(t, err, "run")
			setGraphNodeParam(&run.Graph, "build", "agent", "claude")
			setGraphNodeParam(&run.Graph, "build", "model", "sonnet")
			must(t, f.store.SaveRunflow(ctx, run), "initial graph")
			node, _ := run.Graph.node("build")
			resolved, basis, err := ResolveWorkflowNodeConnector(run.Graph.AgentProfileFor(node), node)
			must(t, err, "basis")
			_, err = f.store.db.ExecContext(ctx, `UPDATE runflow_nodes SET status=?,agent=?,model=?,capability_basis=?,session_key='' WHERE id='node-closeout'`, status, resolved.Agent, resolved.Model, basis)
			must(t, err, "row")
			agent, model := "codex", "gpt-6.1-terra"
			c := &projectRunControl{Mode: "edit", NodeID: "build", Profile: &projectRunProfile{Agent: &agent, Model: &model}}
			graph, err := projectRunControlGraph(run, c)
			must(t, err, "graph")
			must(t, projectSaveRunConfig(ctx, f.store, run, graph), "preset")
			row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
			must(t, err, "read")
			if status == RunflowNodeFail {
				if row.Agent != "claude" {
					t.Fatalf("changed failed record: %+v", row)
				}
				row, _, err = f.store.createRetryRunflowNodeWithSessionMode(ctx, run, row, RouterSessionModeNew, "")
				must(t, err, "retry")
			}
			if row.Agent != "codex" || row.Model != model || row.CapabilityBasis == basis {
				t.Fatalf("wrong next execution: %+v", row)
			}
		})
	}
}

func TestProjectRunProfileBlockedRepairUsesNewSession(t *testing.T) {
	ctx := t.Context()
	store, svc, run, root := newWorkflowCommentFixture(t, "profile-repair-task", "profile-repair-run", agentGraph("worker"))
	setGraphNodeParam(&run.Graph, "worker", "agent", "claude")
	setGraphNodeParam(&run.Graph, "worker", "model", "sonnet")
	must(t, store.SaveRunflow(ctx, run), "initial graph")
	node, _ := run.Graph.node("worker")
	resolved, basis, err := ResolveWorkflowNodeConnector(run.Graph.AgentProfileFor(node), node)
	must(t, err, "basis")
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "bound")
	must(t, store.FinishRunflowNode(ctx, row, RunflowNodePending, map[string]any{"outcome": "blocked", "reason": "dependency"}, time.Now(), WorkflowEventNodeBlocked, nil), "block")
	_, err = store.db.ExecContext(ctx, `UPDATE runflow_nodes SET agent=?,model=?,capability_basis=? WHERE id=?`, resolved.Agent, resolved.Model, basis, row.ID)
	must(t, err, "basis row")
	fresh, err := store.RunflowByID(ctx, run.ID)
	must(t, err, "run")
	agent, model := "codex", "gpt-6.1-terra"
	graph, err := projectRunControlGraph(fresh, &projectRunControl{Mode: "edit", NodeID: "worker", Profile: &projectRunProfile{Agent: &agent, Model: &model}})
	must(t, err, "graph")
	must(t, projectSaveRunConfig(ctx, store, fresh, graph), "preset")
	svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(root.ID, run.TaskID): {done: make(chan struct{})}}
	got, err := svc.requestProjectRepair(ctx, root.ID, run.TaskID, run.ID, row.ID, "dependency resolved")
	must(t, err, "repair")
	if got.Agent != "codex" || got.Model != model || got.SessionKey != "" || got.Input[workflowNodeSessionModeKey] != RouterSessionModeNew || got.Input["project_correction"] != "dependency resolved" {
		t.Fatalf("wrong repair: %+v", got)
	}
}

func TestProjectProfileProtectsPendingStartAndStaleGraph(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	_, err := f.store.db.Exec("UPDATE runflow_nodes SET status='pending',agent='codex',model='gpt-6.1-terra',session_key='' WHERE id='node-closeout'")
	must(t, err, "queue")
	run, err := f.store.RunflowByID(ctx, f.runID)
	must(t, err, "run")
	prev := run.GraphHash
	row, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "queued")
	level := "high"
	graph, err := projectRunControlGraph(run, &projectRunControl{Mode: "edit", NodeID: "build", Profile: &projectRunProfile{Effort: &level}})
	must(t, err, "effort only")
	must(t, projectSaveRunConfig(ctx, f.store, run, graph), "save")
	if err = f.store.beginRunflowNode(ctx, row, time.Now(), prev); err == nil {
		t.Fatal("old snapshot started")
	}
	if err = projectValidateRunEdit(run, graph, []RunflowNode{row}); err == nil {
		t.Fatal("same choice invalidated review")
	}
	must(t, f.store.beginRunflowNode(ctx, row, time.Now(), run.GraphHash), "current attempt")
}

func TestProjectProfileRejectsMixedEditsAndFallback(t *testing.T) {
	g := agentGraph("a", "b")
	setGraphNodeParam(&g, "a", "agent", "codex")
	setGraphNodeParam(&g, "a", "model", "gpt-6.1-terra")
	g.Nodes[0].Params["requires"] = []string{"unattended"}
	run := &Runflow{ID: "test", Graph: g}
	edit := cloneGraph(g)
	setGraphNodeParam(&edit, "a", "agent", "claude")
	setGraphNodeParam(&edit, "a", "model", "sonnet")
	if err := projectValidateRunEdit(run, edit, nil); err == nil {
		t.Fatal("accepted incompatible future selection")
	}
	edit = cloneGraph(g)
	setGraphNodeParam(&edit, "a", "effort", "high")
	setGraphNodeParam(&edit, "b", "prompt", "new prompt")
	if err := projectValidateRunEdit(run, edit, []RunflowNode{{NodeID: "a", Status: RunflowNodePending, PendingReason: "awaiting_answer"}}); err == nil {
		t.Fatal("mixed edit would clear the pending question")
	}
}

func TestProjectProfileWaitingForAnswer(t *testing.T) {
	ctx := t.Context()
	svc, runner, store, task, r := answerHarness(t, "answer-profile")
	original, err := store.RunflowNodeByKey(ctx, r.ID, "build", "", 0)
	must(t, err, "original")
	run, err := store.RunflowByID(ctx, r.ID)
	must(t, err, "run")
	agent, model, effort := "codex", "gpt-6.1-terra", "high"
	graph, err := projectRunControlGraph(run, &projectRunControl{Mode: "edit", NodeID: "build", Profile: &projectRunProfile{Agent: &agent, Model: &model, Effort: &effort}})
	must(t, err, "profile")
	must(t, projectSaveRunConfig(ctx, store, run, graph), "edit")
	saved, err := store.RunflowNodeByID(ctx, original.ID)
	must(t, err, "saved")
	if !runflowJSONEqual(original, saved) || runner.calls() != 1 {
		t.Fatal("changed a question or started work before its answer")
	}
	answer, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, original.ID, "use answer A", "answer-profile")
	must(t, err, "answer")
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if !created || answer.ExecutionGen != original.ExecutionGen+1 || answer.Agent != agent || answer.Model != model || runner.calls() != 2 || !strings.Contains(runner.promptAt(1), "use answer A") {
		t.Fatalf("lost selection or answer: %+v", answer)
	}
}
