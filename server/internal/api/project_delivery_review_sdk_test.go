package api

import (
	"context"
	"crypto/sha256"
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

	"mindfs/server/internal/agent"
	"mindfs/server/internal/kanban"
)

// Runs the real Codex SDK against a loopback Responses fixture. The fixture
// requests the real task-scoped read tool before returning a review verdict.
func TestProjectDeliveryReviewCodexSDK(t *testing.T) {
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex not installed")
	}
	app, rootID, _ := newWindowTestApp(t)
	root, err := app.GetRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root.RootPath}, args...)...)
		if out, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git: %v %s", e, out)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	if err = os.WriteFile(filepath.Join(root.RootPath, ".gitignore"), []byte(".mindfs/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root.RootPath, "result.txt"), []byte("sdk-review-evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".gitignore", "result.txt")
	git("commit", "-m", "delivery")
	app.AccountDir = t.TempDir()
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Command: codex, Protocol: agent.ProtocolCodexSDK, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}}})
	defer app.Agents.CloseAll()
	svc := kanban.NewService(app)
	app.Kanban = svc
	svc.SetRouterAgent(app)
	svc.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeOff})
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	task := kanban.Task{ID: "sdk-review-task", RootID: rootID, Name: "SDK review", Status: kanban.StatusPending}
	if _, err = store.CreateTask(ctx, task, kanban.TaskEvent{ID: "sdk-created", TaskID: task.ID, Type: "task_created", Payload: `{"input":"Check result.txt"}`}); err != nil {
		t.Fatal(err)
	}
	run := &kanban.Runflow{ID: "sdk-review-run", TaskID: task.ID, Version: "wf:v1", Revision: 1, Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "build", Kind: kanban.NodeKindAgent}}}}
	if err = store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Tools []struct{ Name string }
			Model string
		}
		if err := json.Unmarshal(body, &request); err != nil || request.Model != "gpt-6.3-luna" || len(request.Tools) != 1 || request.Tools[0].Name != "router_read_file" || strings.Contains(string(body), root.RootPath) {
			t.Errorf("unexpected model/tools: %s", body)
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		item := `{"type":"function_call","name":"router_read_file","id":"fc_1","arguments":"{\"path\":\"result.txt\"}","call_id":"call_a"}`
		if n == 2 {
			if !strings.Contains(string(body), "sdk-review-evidence") {
				t.Error("actual file content did not reach model")
			}
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"{\"verdict\":\"pass\",\"findings\":[\"result.txt contains sdk-review-evidence\"],\"missing\":[]}"}]}`
		}
		if n > 2 {
			t.Error("unexpected extra model turn")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`)
	}))
	defer mock.Close()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	config := fmt.Sprintf("model_provider='llmux'\n[model_providers.llmux]\nname='fixture'\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='%s/v1'\n", mock.URL)
	if err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := kanban.CaptureProjectDeliveryBaseline(ctx, root.RootPath)
	if err != nil {
		t.Fatal(err)
	}
	wrong := base
	wrong.Commit = "wrong"
	if err = svc.StartProjectDeliveryReview(ctx, rootID, task.ID, run.ID, "mismatched-action", kanban.RouterSelection{Agent: "codex", Model: "gpt-6.3-luna", Effort: "low"}, wrong); err == nil || calls.Load() != 0 {
		t.Fatalf("unapproved commit started: %v calls=%d", err, calls.Load())
	}
	if err = svc.StartProjectDeliveryReview(ctx, rootID, task.ID, run.ID, "approved-sdk-action", kanban.RouterSelection{Agent: "codex", Model: "gpt-6.3-luna", Effort: "low"}, base); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(35 * time.Second)
	var status kanban.ProjectDeliveryReview
	for time.Now().Before(deadline) {
		status, err = svc.ProjectDeliveryReviewStatus(ctx, rootID, task.ID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if status.Status != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status.Status != "passed" {
		t.Fatalf("SDK review did not pass: %+v", status)
	}
	if calls.Load() != 2 || status.Baseline != base || status.Selection.Model != "gpt-6.3-luna" || len(status.Findings) == 0 {
		t.Fatalf("receipt=%+v provider calls=%d", status, calls.Load())
	}
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("approved-sdk-action"))
	key := fmt.Sprintf("project-review-%x", digest[:16])
	sess, err := manager.GetMeta(ctx, key)
	if err != nil || sess.TaskID != task.ID || sess.Key != key || sess.Model != "gpt-6.3-luna" || sess.WorkDir != "" {
		t.Fatalf("review session=%+v err=%v", sess, err)
	}

}
