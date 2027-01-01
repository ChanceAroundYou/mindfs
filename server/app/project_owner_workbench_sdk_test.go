//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/internal/deploy"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
)

// The default checks real SDK admission through the production workspace-owner
// grant. Opt-in modes exercise browser history, scripted delivery, or a real
// model; only the ordinary worker execution port is substituted.
func TestOwnerWorkbenchSDKWorkspaceAdmission(t *testing.T) {
	originalCodexHome := os.Getenv("CODEX_HOME")
	if originalCodexHome == "" {
		originalCodexHome = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex app-server unavailable")
	}
	var requests atomic.Int32
	var phase atomic.Int32
	complete := os.Getenv("MINDFS_TEST_WORKBENCH_COMPLETE") == "1"
	delivery := complete || os.Getenv("MINDFS_TEST_WORKBENCH_DELIVERY") == "1"
	realModel := delivery && os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") == "1"
	supplement := os.Getenv("MINDFS_TEST_WORKBENCH_SUPPLEMENT") == "1"
	wantExecutions := 1
	if supplement {
		if !realModel || !complete {
			t.Fatal("supplement requires the real background workbench fixture")
		}
		wantExecutions = 2
	}
	script := &ownerWorkbenchResponses{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		raw, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(raw) {
			t.Errorf("invalid Responses request: %v", err)
			http.Error(w, "bad request", 400)
			return
		}
		var payload struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Error(err)
			return
		}
		available := make(map[string]bool)
		for _, tool := range payload.Tools {
			available[tool.Name] = true
		}
		if !complete || available["project_create_task"] {
			for _, name := range []string{"project_create_task", "project_review", "project_complete_task", "project_archive_task", "router_read_file", "router_readonly_shell"} {
				if !available[name] {
					t.Errorf("workspace owner tool %s missing from real SDK request", name)
				}
			}
		}
		requests.Add(1)
		item := `{"type":"message","id":"msg_fixture","role":"assistant","content":[{"type":"output_text","text":"合成历史答复"}]}`
		if complete && !realModel {
			item, err = script.next(r.Context(), raw, available)
			if err != nil {
				t.Error(err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		} else if phase.CompareAndSwap(1, 2) {
			args, _ := json.Marshal(map[string]any{"name": "合成乘法交付", "task_seq": 0, "goal": "计算 17 乘 23，将结论和独立验算写入 notes.md", "launch": "ordinary", "agent": "codex"})
			call, _ := json.Marshal(map[string]any{"type": "function_call", "name": "project_create_task", "id": "fc_workbench", "call_id": "call_workbench", "arguments": string(args)})
			item = string(call)
		} else if phase.Load() == 2 {
			if _, ok := workbenchOutput(raw, "call_workbench"); !ok {
				t.Error("missing matching call_workbench output")
				http.Error(w, "missing call output", http.StatusBadRequest)
				return
			}
			phase.Store(3)
			item = `{"type":"message","id":"msg_dispatched","role":"assistant","content":[{"type":"output_text","text":"已受理合成乘法交付。"}]}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`)
	}))
	defer provider.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("TEST_WORKBENCH_CODEX_KEY", "fixture")
	cfg := fmt.Sprintf("model_provider='fixture'\n[model_providers.fixture]\nname='fixture'\nwire_api='responses'\nenv_key='TEST_WORKBENCH_CODEX_KEY'\nbase_url='%s/v1'\n", provider.URL)
	if err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	f := newLCGrantFixture(t)
	agentConfig := agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli, Env: map[string]string{"HOME": home, "CODEX_HOME": home}}}}
	f.shared.pool = agent.NewPool(agentConfig)
	f.shared.writerGate = mindfs.NewWriterGate()
	defer f.shared.pool.CloseAll()
	f.shared.routerConfig = mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, Agent: "codex", Model: "gpt-6-luna", Effort: "high", TurnTimeout: 30 * time.Second}
	if realModel {
		f.shared.routerConfig.TurnTimeout = 150 * time.Second
	}
	ctx := prmNewCtx(t)
	mgr := newWorkspaceManager(ctx, f.shared)
	mgr.SetNodeIdentity(lcGrantNodeID, lcGrantNodeID)
	mgr.SetRole("controller")
	ws, err := mgr.Workspace(f.shared.auth.PrimaryUserID())
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Kanban.StopProjectDialogSupervisor()
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker := &ownerWorkbenchWorker{root: root.RootPath, app: ws, supplement: supplement}
	script.app, script.root = ws, root.ID
	if delivery {
		for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "synthetic baseline"}} {
			cmd := exec.Command("git", append([]string{"-C", root.RootPath}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("init synthetic git: %v %s", err, out)
			}
		}
		tree := exec.Command("git", "-C", root.RootPath, "ls-tree", "--name-only", "HEAD")
		treeOutput, err := tree.CombinedOutput()
		if err != nil || strings.TrimSpace(string(treeOutput)) != "" {
			t.Fatalf("synthetic baseline is not an empty repository: %s %v", treeOutput, err)
		}
		t.Log("synthetic baseline: git ls-tree --name-only HEAD is empty; notes.md absent")
		ws.Prober = agent.NewProber(&agentConfig, f.shared.pool, 0)
		if err := ws.Prefs.UpdateAgentCustomModels("codex", []string{"gpt-6-luna"}); err != nil {
			t.Fatal(err)
		}
		if realModel || complete {
			status := ws.Prober.ProbeOne(ctx, "codex")
			t.Logf("isolated reviewer catalog models=%+v", status.Models)
			if !ws.ProjectReviewerAvailable(mindfs.RouterSelection{Agent: "codex", Model: "gpt-6-luna", Effort: "high"}) {
				t.Fatal("isolated Codex catalog does not expose the reviewer model with high effort")
			}
			if os.Getenv("MINDFS_TEST_WORKBENCH_CATALOG") == "1" {
				return
			}
		}
		ws.Kanban.SetWorkflowNodeRunner(worker)
	}
	wireApprovalLedger(ws, mgr.NewHTTPHandler(ws, "workbench-test"))
	view, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || !view.Active || !view.Enabled {
		t.Fatalf("workspace admission: %+v %v", view, err)
	}
	if complete {
		worker.afterReply = &view.Main
		t.Log("background delivery fixture: release worker after persisted user reply")
	}
	ws.Kanban.StopProjectDialogSupervisor()
	count := 1
	if os.Getenv("MINDFS_TEST_WORKBENCH_HISTORY") == "1" || os.Getenv("MINDFS_TEST_WORKBENCH_BROWSER") == "1" || delivery {
		count = 31
	}
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		msg, queued, err := ws.Kanban.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: view.Main.Ref, OwnerID: view.Main.OwnerID, ContextKey: view.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: fmt.Sprintf("history-%d", i), Body: fmt.Sprintf("合成历史问题 %d", i)})
		if err != nil || !queued {
			t.Fatalf("post %d: %v %v", i, queued, err)
		}
		result, err := ws.Kanban.RunProjectDialogTurn(ctx, msg, 30*time.Second)
		if err != nil {
			t.Fatalf("real SDK turn %d: %v", i, err)
		}
		if result.Result.FinalText != "合成历史答复" {
			t.Fatalf("turn %d result %+v", i, result)
		}
		ids = append(ids, msg.ID)
	}
	page, err := ws.Kanban.WorkspaceChatPage(ctx, view.Main, 0)
	want := min(count, 30)
	if err != nil || len(page.Messages) != want || page.Messages[0].ID != ids[count-want] || page.Messages[0].Answer != "合成历史答复" || int(requests.Load()) < count {
		t.Fatalf("settled workspace history: %+v %v", page, err)
	}
	if count > 30 {
		if page.NextBefore == 0 {
			t.Fatal("missing history cursor")
		}
		older, err := ws.Kanban.WorkspaceChatPage(ctx, view.Main, page.NextBefore)
		if err != nil || len(older.Messages) != 1 || older.Messages[0].ID != ids[0] || older.Messages[0].Answer != "合成历史答复" || older.NextBefore != 0 {
			t.Fatalf("older history: %+v %v", older, err)
		}
	}
	if os.Getenv("MINDFS_TEST_WORKBENCH_BROWSER") == "1" || delivery {
		prefix := deploy.Prefix
		deploy.Prefix = "/mindfs"
		defer func() { deploy.Prefix = prefix }()
		staticPath := os.Getenv("MINDFS_TEST_WORKBENCH_DIST")
		if staticPath == "" {
			staticPath = "../../web/dist"
		}
		static, err := filepath.Abs(staticPath)
		if err != nil {
			t.Fatal(err)
		}
		mgr.SetHandlerDefaults(static, nil)
		httpRoutes, _ := mgr.httpRoutes("workbench-test")
		if err := httpRoutes.Initialize(mgr.PrimaryUserID()); err != nil {
			t.Fatal(err)
		}
		wsRoutes := api.NewScopedRouter(mgr, func(app *api.AppContext) http.Handler { return &api.WSHandler{AppContext: app} })
		mux := http.NewServeMux()
		mux.Handle("/ws", wsRoutes)
		mux.Handle("/", api.WithRawAccountPath(httpRoutes))
		server := httptest.NewServer(http.StripPrefix("/mindfs", mux))
		defer server.Close()
		args := []string{"../../e2e/owner_workbench_history.py", server.URL + "/mindfs/", root.ID, lcGrantNodeID}
		if delivery {
			if realModel {
				t.Setenv("CODEX_HOME", originalCodexHome)
				t.Log("model mode: real isolated synthetic project (existing Codex provider)")
				// Capture tool outcomes even if the browser times out before delivery.
				trace := &recoverySDK{RouterAgent: ws}
				ws.Kanban.SetRouterAgent(trace)
				defer func() {
					trace.mu.Lock()
					defer trace.mu.Unlock()
					for _, call := range trace.log {
						t.Logf("isolated SDK call %s", call)
					}
				}()
			} else if complete {
				script.mu.Lock()
				script.active = true
				script.mu.Unlock()
			} else {
				phase.Store(1)
			}
			worker.started = time.Now()
			ws.Kanban.StartProjectDialogSupervisor(ctx)
			if realModel {
				args = append(args, "real")
			} else if complete {
				args = append(args, "complete")
			} else {
				args = append(args, "dispatch")
			}
		}
		command := exec.CommandContext(ctx, "python3", args...)
		out, err := command.CombinedOutput()
		if err != nil {
			messages, readErr := ws.Kanban.ProjectDialogMessages(ctx, root.ID, view.Main.ProjectID, view.Main.ContextKey)
			t.Logf("failure message ledger read error=%v", readErr)
			for _, message := range messages {
				t.Logf("message seq=%d id=%s origin=%s state=%s", message.Sequence, message.ID, message.Origin, message.State)
			}
			if store, readErr := ws.Kanban.TaskStoreForRoot(root.ID); readErr == nil {
				tasks, taskErr := store.ListTasks(ctx, mindfs.ListTasksOptions{})
				t.Logf("failure tasks=%+v err=%v", tasks, taskErr)
				for _, task := range tasks {
					review, reviewErr := ws.Kanban.ProjectDeliveryReviewStatus(ctx, root.ID, task.ID, task.RunflowID)
					t.Logf("delivery review: %+v err=%v", review, reviewErr)
					events, eventErr := store.ListEvents(ctx, task.ID)
					t.Logf("task=%s events=%+v err=%v", task.ID, events, eventErr)
				}
			}
			t.Fatalf("Chromium history: %v\n%s", err, out)
		}
		t.Logf("Chromium history: %s", out)
		if delivery {
			deadline := time.Now().Add(30 * time.Second)
			for {
				worker.mu.Lock()
				done := len(worker.executions) == wantExecutions
				worker.mu.Unlock()
				if done || time.Now().After(deadline) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			worker.mu.Lock()
			if (!realModel && !complete && phase.Load() != 3) || len(worker.executions) != wantExecutions || len(worker.commits) != wantExecutions {
				worker.mu.Unlock()
				t.Fatalf("dispatch evidence phase=%d executions=%d commits=%d", phase.Load(), len(worker.executions), len(worker.commits))
			}
			execution := worker.executions[wantExecutions-1]
			commit := worker.commits[wantExecutions-1]
			t.Logf("browser start to worker commits=%v to verified browser history=%s commits=%v", worker.delivered, time.Since(worker.started), worker.commits)
			worker.mu.Unlock()
			idle, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := ws.Kanban.WaitRunflowIdle(idle, root.ID, execution.Task.ID); err != nil {
				t.Fatal(err)
			}
			store, err := ws.Kanban.TaskStoreForRoot(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			tasks, err := store.ListTasks(ctx, mindfs.ListTasksOptions{})
			if err != nil || len(tasks) != 1 || tasks[0].ID != execution.Task.ID || execution.RunflowNode.ExecutionGen < 0 || commit == "" {
				t.Fatalf("worker/task evidence task=%+v runnode=%+v commit=%s err=%v", tasks, execution.RunflowNode, commit, err)
			}
			t.Logf("one worker task=%s run=%s generation=%d commit=%s", execution.Task.ID, execution.RunflowNode.RunID, execution.RunflowNode.ExecutionGen, commit)
			if realModel || complete {
				if tasks[0].ArchivedAt == "" || tasks[0].Status != mindfs.StatusSuccess {
					t.Fatalf("task not completed and archived: %+v", tasks[0])
				}
				review, err := ws.Kanban.ProjectDeliveryReviewStatus(ctx, root.ID, execution.Task.ID, execution.RunflowNode.RunID)
				if err != nil || review.Status != "passed" {
					t.Fatalf("independent review: %+v %v", review, err)
				}
				page, err := ws.Kanban.WorkspaceChatPage(ctx, view.Main, 0)
				var feedback int
				var requestID, feedbackID string
				for _, row := range page.Messages {
					if row.Kind == "delivery" && strings.Contains(row.Answer, "391") {
						feedback++
						feedbackID = row.ID
					}
					if strings.Contains(row.Body, "请新建一张普通任务") {
						requestID = row.ID
					}
				}
				if err != nil || feedback != 1 || page.ReplyPending || requestID == "" {
					t.Fatalf("final feedback count=%d page=%+v err=%v", feedback, page, err)
				}
				assertOwnerWorkbenchLedger(t, ctx, store, ws.Kanban, view.Main, root.RootPath, execution.Task.ID, execution.RunflowNode.ID, execution.RunflowNode.ExecutionGen, execution.RunflowNode.RunID, execution.RunflowNode.SessionKey, commit, requestID, feedbackID, worker.commits[0], execution.Prompt)
				if complete && !realModel {
					script.mu.Lock()
					ownerPhase, reviewPhase := script.phase, script.reviewPhase
					verifiedCommit := script.verifiedCommit
					script.mu.Unlock()
					if ownerPhase != 9 || reviewPhase != 2 || verifiedCommit != commit {
						t.Fatalf("script incomplete: owner=%d review=%d verified_commit=%s worker_commit=%s", ownerPhase, reviewPhase, verifiedCommit, commit)
					}
					t.Logf("reviewer received verified_commit=%s", verifiedCommit)
				}
				events, err := store.ListEvents(ctx, execution.Task.ID)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("request=%s review_action=%s review_status=%s feedback=%s events=%+v", requestID, review.ActionID, review.Status, feedbackID, events)
			}
		}
	}
}
