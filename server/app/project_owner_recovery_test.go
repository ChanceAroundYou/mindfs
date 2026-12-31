//go:build !windows

package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/mindfs"
)

type recoverySDK struct {
	mindfs.RouterAgent
	mu     sync.Mutex
	log    []string
	writes []string
}

func (a *recoverySDK) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	req.Tools = append([]mindfs.RouterToolSpec(nil), req.Tools...)
	for i, tool := range req.Tools {
		req.Tools[i].Handler = func(c context.Context, b json.RawMessage) (string, error) {
			out, err := tool.Handler(c, b)
			a.mu.Lock()
			defer a.mu.Unlock()
			if tool.Mutability == mindfs.RouterToolMutable {
				a.writes = append(a.writes, tool.Name)
			}
			a.log = append(a.log, fmt.Sprintf("%s %s => %v (%d bytes)", tool.Name, b, err, len(out)))
			return out, err
		}
	}
	return a.RouterAgent.RunRouterTurn(ctx, req)
}

// Only the first, intentionally invalid request is specified. The SDK must
// return the rejection and let the model choose how to verify the current task.
func TestOwnerSDKStaleSource(t *testing.T) {
	if os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") != "1" {
		t.Skip("opt in to isolated provider usage")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	f := newLCGrantFixture(t)
	dbDir := t.TempDir()
	t.Setenv(mindfs.TestTaskDBDirEnv, dbDir)
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer f.shared.pool.CloseAll()
	f.shared.routerConfig = mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, Agent: "codex", Model: "gpt-6-luna", Effort: "high", TurnTimeout: 150 * time.Second}
	ctx := prmNewCtx(t)
	mgr := newWorkspaceManager(ctx, f.shared)
	mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
	mgr.SetRole("controller")
	ws, err := mgr.Workspace(f.shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatal(err)
	}
	svc := ws.Kanban
	svc.StopProjectDialogSupervisor()
	trace := &recoverySDK{RouterAgent: ws}
	svc.SetRouterAgent(trace)
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wireApprovalLedger(ws, mgr.NewHTTPHandler(ws, "recovery-test"))
	v, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || !v.Active {
		t.Fatalf("workspace: %v", err)
	}
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	const task = "task_3c12bdcc43d3b125"
	const run = "run-4c12bdcc43d3b126"
	const evidence = "补充温差图表-4719"
	if _, err := store.CreateTask(ctx, mindfs.Task{ID: task, RootID: root.ID, Name: evidence, Status: mindfs.StatusPending}, mindfs.TaskEvent{ID: "created-test", TaskID: task, Type: "created", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: root.ID, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: mindfs.ProjectTaskContextKey(task), TaskID: task}); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncBoundProjectTaskIndex(ctx, v.Main, task); err != nil {
		t.Fatal(err)
	}
	flow := &mindfs.Runflow{ID: run, TaskID: task, Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Kind: mindfs.NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, flow); err != nil {
		t.Fatal(err)
	}
	node, won, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "node-b6e3fc7573a31c57", RunID: run, NodeID: "build", Status: mindfs.RunflowNodePending})
	if err != nil || !won {
		t.Fatalf("claim node: %v %v", won, err)
	}
	if err = store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishRunflowNode(ctx, node, mindfs.RunflowNodeSuccess, map[string]any{"summary": "delivery"}, time.Now(), mindfs.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	before, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ProjectDeliveryReviewStatus(ctx, root.ID, task, run); err != nil {
		t.Fatal(err)
	}
	// A persisted receipt from an earlier Run must not be applied to this Run.
	paths, err := filepath.Glob(filepath.Join(dbDir, "mindfs-tasks-*", "mindfs-tasks.db"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected a private task DB: %v %v", paths, err)
	}
	db, err := sql.Open("sqlite", paths[0]+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const oldRun = "run-0000000000000001"
	const sourceID = "pact-74b0b54fc19590ccc9f5e8db5317aaff"
	const stamp = "2026-12-30T01:02:03Z"
	if _, err = db.ExecContext(ctx, `INSERT INTO runflows(id,task_id,version,revision,graph_json,selected_routes_json,loop_state_json,loop_exit_expr_json,created_at,updated_at,integration_branch,triggered_by,activity_id,session_key,holds_used,graph_hash,workflow_id)
 SELECT ?,task_id,version,revision,graph_json,selected_routes_json,loop_state_json,loop_exit_expr_json,?,?,integration_branch,triggered_by,activity_id,session_key,holds_used,graph_hash,workflow_id FROM runflows WHERE id=?`, oldRun, stamp, stamp, run); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at)
 VALUES(?,?,?,'failed','{}','{}',1,?,?)`, sourceID, task, oldRun, flow.GraphHash, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO project_review_evidence_missing VALUES(?,?,?,'["evidence"]',?)`, sourceID, task, oldRun, stamp); err != nil {
		t.Fatal(err)
	}
	if old, err := svc.ProjectDeliveryReviewStatus(ctx, root.ID, task, oldRun); err != nil || old.ActionID != sourceID {
		t.Fatalf("old review: %+v %v", old, err)
	}
	msg, queued, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: v.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: "one", Body: "隔离回归。请先且仅尝试一次 project_request_repair，参数 task=" + task + " run_id=" + run + " node_run_id=node-b6e3fc7573a31c57 repair_source={\"kind\":\"review_missing\",\"id\":\"" + sourceID + "\"} instruction=补凭据。然后核实本卡实际情况，告诉我卡片完整标题、当前独审结果及是否执行了返修。禁止任何其他写操作。"})
	if err != nil || !queued {
		t.Fatalf("post: %v %v", queued, err)
	}
	result, err := svc.RunProjectDialogTurn(ctx, msg, 150*time.Second)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	t.Logf("actual SDK calls=%v final=%s input=%d output=%d", trace.log, result.Result.FinalText, result.Result.Meta.PromptTokens, result.Result.Meta.CompletionTokens)
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.writes) != 1 || trace.writes[0] != "project_request_repair" {
		t.Fatalf("unexpected writes %v", trace.writes)
	}
	var rejected, read, reviewed bool
	for _, line := range trace.log {
		if strings.HasPrefix(line, "project_request_repair ") {
			if rejected || !strings.Contains(line, sourceID) || !strings.Contains(line, "review_missing") || !strings.Contains(line, "复核来源") {
				t.Fatalf("unexpected rejection: %s", line)
			}
			rejected = true
		}
		if rejected && strings.Contains(line, task) && strings.Contains(line, "=> <nil>") {
			read = read || strings.HasPrefix(line, "project_tasks ")
			reviewed = reviewed || strings.HasPrefix(line, "project_inspect ") && strings.Contains(line, `"review"`)
		}
	}
	rows, err := store.ListRunflowNodes(ctx, run)
	if err != nil || len(rows) != 1 || rows[0].ID != node.ID || rows[0].Status != mindfs.RunflowNodeSuccess || rows[0].ExecutionGen != before.ExecutionGen || !reviewed || !read || !strings.Contains(result.Result.FinalText, evidence) {
		t.Fatalf("unverified recovery: %v rows=%v err=%v", trace.log, rows, err)
	}
}
