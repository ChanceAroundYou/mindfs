//go:build !windows

package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

type readMetricPath string

const (
	readMetricBatch readMetricPath = "project_tasks(progress=true)"
	readMetricCards readMetricPath = "per-card project_tasks(task=...)"
)

type readMetricCall struct {
	name    string
	args    string
	output  string
	elapsed time.Duration
}

type readMetricSDK struct {
	mindfs.RouterAgent
	path  readMetricPath
	tasks []string
	mu    sync.Mutex
	calls []readMetricCall
	facts map[string]string
}

func (a *readMetricSDK) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	for i := range req.Tools {
		tool := &req.Tools[i]
		original := tool.Handler
		name := tool.Name
		tool.Handler = func(callCtx context.Context, args json.RawMessage) (string, error) {
			started := time.Now()
			out, err := original(callCtx, args)
			a.mu.Lock()
			a.calls = append(a.calls, readMetricCall{name: name, args: string(args), output: out, elapsed: time.Since(started)})
			a.mu.Unlock()
			return out, err
		}
	}
	sequence := "Call project_tasks once with {\"progress\":true}, then call project_inspect with {\"view\":\"review\",\"task\":\"" + a.tasks[0] + "\"}."
	if a.path == readMetricCards {
		var calls []string
		for _, id := range a.tasks {
			calls = append(calls, "project_tasks with {\"task\":\""+id+"\"}")
		}
		sequence = "Call " + strings.Join(calls, ", ") + " in that order, then call project_inspect with {\"view\":\"review\",\"task\":\"" + a.tasks[0] + "\"}."
	}
	req.DeveloperInstructions += "\nComparison input version synthetic-project-v1. Use the actual bound production tools and perform this exact read sequence: " + sequence + " Then report each card's status and review state, and the first card's detailed review verdict. Do not write, dispatch, or call unrelated tools."
	return a.RouterAgent.RunRouterTurn(ctx, req)
}

type readMetricHistoryAgent struct{ mindfs.RouterAgent }

func (readMetricHistoryAgent) RunRouterTurn(context.Context, mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	return mindfs.RouterAgentResult{FinalText: "合成历史答复"}, nil
}

func TestProjectOwnerReadMetricsSameInput(t *testing.T) {
	if os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") != "1" {
		t.Skip("set MINDFS_TEST_PROJECT_CODEX_REAL=1 for the isolated Codex comparison")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	const nCards = 3
	const nHistory = 31
	paths := []readMetricPath{readMetricBatch, readMetricCards}
	var measurements []string
	var traces []*readMetricSDK
	for _, path := range paths {
		f := newLCGrantFixture(t)
		dbDir := t.TempDir()
		t.Setenv(mindfs.TestTaskDBDirEnv, dbDir)
		f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
		f.shared.routerConfig = mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, Agent: "codex", Model: "gpt-6-luna", Effort: "high", TurnTimeout: 180 * time.Second}
		ctx, cancel := context.WithTimeout(prmNewCtx(t), 4*time.Minute)
		mgr := newWorkspaceManager(ctx, f.shared)
		mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
		mgr.SetRole("controller")
		ws, err := mgr.Workspace(f.shared.auth.PrimaryUserID())
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		defer f.shared.pool.CloseAll()
		defer ws.Kanban.StopProjectDialogSupervisor()
		ws.Kanban.StopProjectDialogSupervisor()
		root, err := ws.Dirs.Upsert(t.TempDir())
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		view, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
		if err != nil || !view.Active || !view.Enabled {
			cancel()
			t.Fatalf("workspace admission: %+v %v", view, err)
		}
		store, err := ws.Kanban.TaskStoreForRoot(root.ID)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		taskIDs := make([]string, 0, nCards)
		for i := 0; i < nCards; i++ {
			id := fmt.Sprintf("task_20261231%08x", i+1)
			runID := fmt.Sprintf("run_20261231%08x", i+1)
			nodeID := fmt.Sprintf("node_20261231%08x", i+1)
			taskIDs = append(taskIDs, id)
			if _, err := store.CreateTask(ctx, mindfs.Task{ID: id, RootID: root.ID, Name: fmt.Sprintf("合成交付卡 %d：核对 17 × 23", i+1), Status: mindfs.StatusPending}, mindfs.TaskEvent{ID: "metric-created-" + id, TaskID: id, Type: "created", CreatedAt: time.Date(2026, 12, 31, 10, 0, i, 0, time.UTC)}); err != nil {
				cancel()
				t.Fatal(err)
			}
			if _, err := store.AddEventOnce(ctx, mindfs.TaskEvent{ID: "metric-delivery-" + id, TaskID: id, Type: "delivery", Payload: `{"summary":"合成交付已提交，等待负责人复核"}`, CreatedAt: time.Date(2026, 12, 31, 10, 1, i, 0, time.UTC)}); err != nil {
				cancel()
				t.Fatal(err)
			}
			if _, err := ws.Kanban.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID, ContextKey: mindfs.ProjectTaskContextKey(id), TaskID: id}); err != nil {
				cancel()
				t.Fatal(err)
			}
			if err := ws.Kanban.SyncBoundProjectTaskIndex(ctx, view.Main, id); err != nil {
				cancel()
				t.Fatal(err)
			}
			run := &mindfs.Runflow{ID: runID, TaskID: id, Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Kind: mindfs.NodeKindAgent}}}}
			if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
				cancel()
				t.Fatal(err)
			}
			node, won, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: nodeID, RunID: runID, NodeID: "build", Status: mindfs.RunflowNodePending})
			if err != nil || !won {
				cancel()
				t.Fatalf("claim synthetic node: won=%v err=%v", won, err)
			}
			if err := store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
				cancel()
				t.Fatal(err)
			}
			if err := store.FinishRunflowNode(ctx, node, mindfs.RunflowNodeSuccess, map[string]any{"summary": "合成交付和验算式已提交"}, time.Now(), mindfs.WorkflowEventNodeSucceeded, nil); err != nil {
				cancel()
				t.Fatal(err)
			}
			if _, err := ws.Kanban.ProjectDeliveryReviewStatus(ctx, root.ID, id, runID); err != nil {
				cancel()
				t.Fatal(err)
			}
			current, err := store.RunflowByID(ctx, runID)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			dbHash := sha256.Sum256([]byte(root.RootPath))
			dbPath := filepath.Join(dbDir, "mindfs-tasks-"+hex.EncodeToString(dbHash[:8]), "mindfs-tasks.db")
			testDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			_, err = testDB.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,findings_json,error,updated_at) VALUES(?,?,?,'passed',?,'{}',?,?,'["合成交付与验算式已独立核验"]','',?)`, "metric-review-"+id, id, runID, `{"Agent":"codex","Model":"gpt-6-luna"}`, current.Revision, current.GraphHash, time.Now().UTC().Format(time.RFC3339Nano))
			_ = testDB.Close()
			if err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		// Seed identical settled synthetic history in each isolated root.
		ws.Kanban.SetRouterAgent(readMetricHistoryAgent{RouterAgent: ws})
		for i := 0; i < nHistory; i++ {
			old, accepted, err := ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID, ContextKey: view.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: fmt.Sprintf("history-%02d", i), Body: fmt.Sprintf("合成历史问题 %02d：请保留旧版本记录。", i)})
			if err != nil || !accepted {
				cancel()
				t.Fatalf("seed history %d: accepted=%v err=%v", i, accepted, err)
			}
			if _, err := ws.Kanban.RunProjectDialogTurn(ctx, old, 5*time.Second); err != nil {
				cancel()
				t.Fatalf("settle synthetic history %d: %v", i, err)
			}
		}
		trace := &readMetricSDK{RouterAgent: ws, path: path, tasks: taskIDs}
		ws.Kanban.SetRouterAgent(trace)
		msg, queued, err := ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID, ContextKey: view.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: "same-input-v1", Body: "核对三张合成卡的交付与复核状态，说明第一张的详细复核结论和下一步。只报告可核实事实，不要写入或派发。"})
		if err != nil || !queued {
			cancel()
			t.Fatalf("post comparison input: queued=%v err=%v", queued, err)
		}
		started := time.Now()
		result, runErr := ws.Kanban.RunProjectDialogTurn(ctx, msg, 220*time.Second)
		wall := time.Since(started)
		cancel()
		if runErr != nil {
			t.Fatalf("real SDK %s: %v", path, runErr)
		}
		trace.mu.Lock()
		calls := append([]readMetricCall(nil), trace.calls...)
		trace.mu.Unlock()
		wantTaskCalls := 1
		if path == readMetricCards {
			wantTaskCalls = nCards
		}
		if len(calls) != wantTaskCalls+1 {
			t.Fatalf("%s SDK tool trace has %d calls, want %d: %+v", path, len(calls), wantTaskCalls+1, calls)
		}
		for i, call := range calls {
			if i < wantTaskCalls && call.name != "project_tasks" || i == wantTaskCalls && (call.name != "project_inspect" || !strings.Contains(call.args, `"view":"review"`) || !strings.Contains(call.args, taskIDs[0])) {
				t.Fatalf("%s SDK tool sequence mismatch: %+v", path, calls)
			}
		}
		facts := map[string]string{}
		targetNext := ""
		var totalIn, totalOut int
		var toolElapsed time.Duration
		for _, call := range calls {
			totalIn += len(call.args)
			totalOut += len(call.output)
			toolElapsed += call.elapsed
			if call.name == "project_tasks" {
				var payload struct {
					Items []struct {
						TaskID   string         `json:"task_id"`
						Status   string         `json:"status"`
						Progress map[string]any `json:"progress"`
					} `json:"items"`
				}
				if err := json.Unmarshal([]byte(call.output), &payload); err != nil {
					t.Fatalf("decode project_tasks result: %v: %s", err, call.output)
				}
				for _, item := range payload.Items {
					review, _ := item.Progress["review"].(map[string]any)
					facts[item.TaskID] = fmt.Sprintf("%s|%v|%v|%v", item.Status, item.Progress["run_state"], review["state"], item.Progress["next_action"])
					if item.TaskID == taskIDs[0] {
						targetNext, _ = item.Progress["next_action"].(string)
					}
				}
			}
		}
		if len(facts) != nCards || !strings.Contains(calls[len(calls)-1].output, `"status":"passed"`) {
			t.Fatalf("%s missing task or nonempty review facts: facts=%v review=%s", path, facts, calls[len(calls)-1].output)
		}
		if !result.Result.Meta.UsageReported {
			t.Fatalf("Codex SDK did not report token usage for %s", path)
		}
		for i := range taskIDs {
			cardNumber := fmt.Sprintf("卡 %d", i+1)
			tableNumber := fmt.Sprintf("| %d |", i+1)
			cardName := fmt.Sprintf("合成交付卡 %d", i+1)
			if !strings.Contains(result.Result.FinalText, cardNumber) && !strings.Contains(result.Result.FinalText, tableNumber) && !strings.Contains(result.Result.FinalText, cardName) && !strings.Contains(result.Result.FinalText, taskIDs[i]) {
				t.Fatalf("%s model final omitted card %d: %s", path, i+1, result.Result.FinalText)
			}
		}
		if !strings.Contains(result.Result.FinalText, "passed") && !strings.Contains(result.Result.FinalText, "通过") {
			t.Fatalf("%s model final omitted the passed review judgment: %s", path, result.Result.FinalText)
		}
		if targetNext == "" {
			t.Fatalf("%s task tool result has no next_action: %+v", path, facts)
		}
		if targetNext == "inspect_owner_evidence" && (!strings.Contains(result.Result.FinalText, "证据") || strings.Contains(result.Result.FinalText, "已完成")) {
			t.Fatalf("%s model final conflicts with next_action=%s: %s", path, targetNext, result.Result.FinalText)
		}
		line := fmt.Sprintf("input_version=synthetic-project-v1 settled_history_turns=%d path=%s actual_sdk_tool_calls=%d args_bytes=%d output_bytes=%d tool_elapsed=%s sdk_turns=1 provider_http_requests=unavailable model_input_tokens=%d model_output_tokens=%d sdk_wall=%s final=%q", nHistory, path, len(calls), totalIn, totalOut, toolElapsed, result.Result.Meta.PromptTokens, result.Result.Meta.CompletionTokens, wall, result.Result.FinalText)
		t.Log(line)
		trace.tasks = taskIDs
		trace.calls = calls
		trace.facts = facts
		traces = append(traces, trace)
		measurements = append(measurements, line)
	}
	for _, id := range traces[0].tasks {
		if traces[0].facts[id] != traces[1].facts[id] {
			t.Fatalf("input version synthetic-project-v1 differs for %s: batch=%q per-card=%q", id, traces[0].facts[id], traces[1].facts[id])
		}
	}
	t.Logf("same synthetic 3-card delivered state, passed review records, %d settled history turns, and user request; distinct isolated roots; status/run/review facts match; comparison: %s", nHistory, strings.Join(measurements, " | "))
}
