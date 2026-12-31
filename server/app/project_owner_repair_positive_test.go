//go:build !windows

package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/mindfs"
)

// TestOwnerSDKFirstRepairWithoutExplicitSource uses a real project SDK turn
// against a synthetic task and an isolated workflow runner. The first repair
// is a legal user-directed continuation, so the SDK must omit repair_source.
func TestOwnerSDKFirstRepairWithoutExplicitSource(t *testing.T) {
	if os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") != "1" {
		t.Skip("set MINDFS_TEST_PROJECT_CODEX_REAL=1 to run the real project SDK sample")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	f := newLCGrantFixture(t)
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer f.shared.pool.CloseAll()
	f.shared.routerConfig = mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, Agent: "codex", Model: "gpt-6-luna", Effort: "high", TurnTimeout: 180 * time.Second}
	ctx, cancel := context.WithTimeout(prmNewCtx(t), 4*time.Minute)
	defer cancel()
	mgr := newWorkspaceManager(ctx, f.shared)
	mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
	mgr.SetRole("controller")
	ws, err := mgr.Workspace(f.shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Kanban.StopProjectDialogSupervisor()
	ws.Kanban.StopProjectDialogSupervisor()
	ws.Kanban.SetWriterGate(mindfs.NewWriterGate())
	trace := &recoverySDK{RouterAgent: ws}
	ws.Kanban.SetRouterAgent(trace)
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Repair Fixture", "-c", "user.email=repair@example.invalid", "commit", "--allow-empty", "-m", "synthetic baseline"}} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root.RootPath}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("init synthetic git root: %v %s", err, out)
		}
	}
	wireApprovalLedger(ws, mgr.NewHTTPHandler(ws, "repair-positive-test"))
	view, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || !view.Active || !view.Enabled {
		t.Fatalf("workspace admission: %+v %v", view, err)
	}
	store, err := ws.Kanban.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	const taskID = "task_synthetic_first_repair"
	const runID = "run_synthetic_first_repair"
	const nodeID = "node_synthetic_first_repair"
	const taskName = "合成乘法交付 17 乘 23"
	if _, err := store.CreateTask(ctx, mindfs.Task{ID: taskID, RootID: root.ID, Name: taskName, Status: mindfs.StatusPending},
		mindfs.TaskEvent{ID: "created-synthetic-repair", TaskID: taskID, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Kanban.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{
		RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID,
		ContextKey: mindfs.ProjectTaskContextKey(taskID), TaskID: taskID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ws.Kanban.SyncBoundProjectTaskIndex(ctx, view.Main, taskID); err != nil {
		t.Fatal(err)
	}
	run := &mindfs.Runflow{ID: runID, TaskID: taskID, Revision: 1,
		Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Kind: mindfs.NodeKindAgent,
			Params: map[string]any{"prompt": "对 17 × 23 补充分步验算并写入 notes.md"}}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	node, won, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: nodeID, RunID: runID, NodeID: "build", Status: mindfs.RunflowNodePending})
	if err != nil || !won {
		t.Fatalf("claim synthetic node: won=%v err=%v", won, err)
	}
	if err := store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, node, mindfs.RunflowNodeSuccess,
		map[string]any{"summary": "合成初始结果；验算可再补充"}, time.Now(), mindfs.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	before, err := store.RunflowNodeByID(ctx, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	worker := &ownerWorkbenchWorker{root: root.RootPath}
	ws.Kanban.SetWorkflowNodeRunner(worker)
	msg, queued, err := ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{
		RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID, ContextKey: view.Main.ContextKey,
		Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser,
		ClientMessageID: "synthetic-first-repair",
		Body:            fmt.Sprintf("这是隔离合成任务 %s。其当前节点已完成，但分步验算不够清楚。请仅调用一次 project_request_repair，task_id=%s run_id=%s node_run_id=%s，instruction=补上完整分步验算。此为首次合法返修，不要提供 repair_source。随后核对实际执行结果与回执，只汇报已核实事实；不要调用其他写工具。", taskName, taskID, runID, nodeID),
	})
	if err != nil || !queued {
		t.Fatalf("post synthetic request: queued=%v err=%v", queued, err)
	}
	result, err := ws.Kanban.RunProjectDialogTurn(ctx, msg, 180*time.Second)
	trace.mu.Lock()
	traceLog := append([]string(nil), trace.log...)
	writeCalls := append([]string(nil), trace.writes...)
	trace.mu.Unlock()
	t.Logf("real SDK calls=%v final=%s input=%d output=%d", traceLog, result.Result.FinalText, result.Result.Meta.PromptTokens, result.Result.Meta.CompletionTokens)
	if err != nil {
		t.Fatal(err)
	}
	if len(writeCalls) != 1 || writeCalls[0] != "project_request_repair" {
		t.Fatalf("expected one repair write, got %v", writeCalls)
	}
	var repairCall bool
	for _, line := range traceLog {
		if strings.HasPrefix(line, "project_request_repair ") {
			if repairCall || strings.Contains(line, "repair_source") || !strings.Contains(line, taskID) || !strings.Contains(line, runID) || !strings.Contains(line, nodeID) || !strings.Contains(line, "=> <nil>") {
				t.Fatalf("repair was not an accepted first call without source: %s", line)
			}
			repairCall = true
		}
	}
	if !repairCall {
		t.Fatalf("missing project_request_repair call: %v", traceLog)
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, 60*time.Second)
	defer waitCancel()
	if err := ws.Kanban.WaitRunflowIdle(waitCtx, root.ID, taskID); err != nil {
		t.Fatalf("wait for isolated repair runner: %v", err)
	}
	after, err := store.RunflowNodeByID(ctx, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	worker.mu.Lock()
	workerExecutions, commits := len(worker.executions), append([]string(nil), worker.commits...)
	worker.mu.Unlock()
	if after.ExecutionGen != before.ExecutionGen+1 || after.Status != mindfs.RunflowNodeSuccess || workerExecutions != 1 || len(commits) != 1 {
		t.Fatalf("repair execution not settled: before=%+v after=%+v runner_calls=%d commits=%v", before, after, workerExecutions, commits)
	}
	records, err := ws.Kanban.ProjectToolHistory(ctx, result.Context, ws.RuntimeUserID(), []string{msg.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var receipt bool
	for _, record := range records {
		if record.Name == "project_request_repair" && record.Status == "complete" {
			receipt = true
		}
	}
	if !receipt {
		t.Fatalf("missing completed repair receipt: %+v", records)
	}
	t.Logf("accepted source-free repair: task=%s run=%s node=%s generation=%d->%d receipt=complete commit=%s", taskID, runID, nodeID, before.ExecutionGen, after.ExecutionGen, commits[0])
}
