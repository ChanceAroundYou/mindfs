package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/mindfs"
)

// Runs the Codex app-server against a loopback Responses fixture. The fixture
// requests the real task-scoped read tool before returning a review verdict.
func TestProjectDeliveryReviewCodexSDK(t *testing.T) {
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex not installed")
	}
	const valid = `{"verdict":"pass","findings":["result.txt contains sdk-review-evidence"],"missing":[],"evidence_missing":[],"defect":null}`
	for _, tc := range []struct{ name, output, wantErr string }{
		{"valid", valid, ""},
		{"rejected", `{"verdict":"fail","findings":["mismatch"],"missing":[],"evidence_missing":[],"defect":null}`, "review did not pass"},
		{"uncertain", `{"verdict":"uncertain","findings":[],"missing":["coverage"],"evidence_missing":[],"defect":null}`, "review did not pass"},
		{"delayed-tool", valid, ""},
		{"cancel", valid, "context canceled"},
		{"broken-tail", valid, "unexpected EOF"},
		{"delayed-invalid", valid, "unexpected event after router stream ended"},
		{"terminal-only", valid, ""},
		{"terminal-absent", "", "expected one JSON object"},
		{"terminal-extra", "prefix " + valid, "expected one JSON object"},
		{"terminal-multiple", valid + valid, "expected one JSON object"},
		{"terminal-missing", `{"verdict":"pass","findings":["ok"]}`, "missing"},
		{"terminal-empty", "", "expected one JSON object"},
		{"commentary", valid, "expected one JSON object"},
		{"split-items", valid, "multiple"},
		{"truncated", valid, "unexpected EOF"},
		{"object", `{"verdict":"pass","findings":[{"path":"result.txt"}],"missing":[]}`, "findings must be a string array"},
		{"scalar", `{"verdict":"pass","findings":"ok","missing":[]}`, "findings must be a string array"},
		{"mixed", `{"verdict":"pass","findings":["ok",{"path":"result.txt"}],"missing":[]}`, "findings must be a string array"},
		{"missing-field", `{"verdict":"pass","findings":["ok"]}`, "missing"},
		{"pass-with-evidence-gap", `{"verdict":"pass","findings":["ok"],"missing":[],"evidence_missing":["report"]}`, "pass with missing evidence"},
		{"gap", `{"verdict":"pass","findings":["ok"],"missing":["unverified"]}`, "pass with missing evidence"},
		{"duplicate", `{"verdict":"fail","verdict":"pass","findings":["ok"],"missing":[]}`, "duplicate field"},
		{"partial", valid, "not fully read"},
		{"unread-dependency", valid, "dep.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testProjectReviewWire(t, codex, tc.name, tc.output, tc.wantErr)
		})
	}
}

func testProjectReviewWire(t *testing.T, codex, scenario, output, wantErr string) {
	var records reviewLog
	prev := log.Writer()
	log.SetOutput(&records)
	defer log.SetOutput(prev)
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
	files := []string{"result.txt"}
	if scenario == "unread-dependency" {
		if err := os.WriteFile(filepath.Join(root.RootPath, "dep.txt"), []byte("required"), 0600); err != nil {
			t.Fatal(err)
		}
		files = append(files, "dep.txt")
	}
	git(append([]string{"add", ".gitignore"}, files...)...)
	git("commit", "-m", "delivery")
	app.AccountDir = t.TempDir()
	app.Agents = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Command: codex, Protocol: agent.ProtocolCodexSDK, Env: map[string]string{"LLMUX_API_KEY": "fixture"}}}})
	defer app.Agents.CloseAll()
	svc := mindfs.NewService(app)
	app.Kanban = svc
	svc.SetRouterAgent(app)
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeOff})
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	defer func() { svc.RouterServiceForRoot(rootID).Close() }()
	ctx := context.Background()
	task := mindfs.Task{ID: "sdk-review-task", RootID: rootID, Name: "SDK review", Status: mindfs.StatusPending}
	if _, err = store.CreateTask(ctx, task, mindfs.TaskEvent{ID: "sdk-created", TaskID: task.ID, Type: "task_created", Payload: `{"input":"Check result.txt"}`}); err != nil {
		t.Fatal(err)
	}
	run := &mindfs.Runflow{ID: "sdk-review-run", TaskID: task.ID, Version: "wf:v1", Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "build", Kind: mindfs.NodeKindAgent}}}}
	if err = store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	selection := mindfs.RouterSelection{Agent: "codex", Model: "gpt-6.3-luna", Effort: "low"}
	if strings.HasPrefix(scenario, "terminal-") {
		selection.Model, selection.Effort = "gpt-6-luna", "high"
	}
	wantRequests := int32(2)
	if scenario == "delayed-tool" {
		wantRequests = 4
	}
	digest := sha256.Sum256([]byte("approved-sdk-action"))
	key := fmt.Sprintf("project-review-%x", digest[:16])
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var request struct {
			Tools     []struct{ Name string }
			Model     string
			Stream    bool
			Reasoning struct{ Effort string }
			Input     []struct {
				Role    string
				Content json.RawMessage
			}
			Text struct {
				Format struct {
					Type   string
					Strict bool
					Schema any
				}
			}
		}
		if err := json.Unmarshal(body, &request); err != nil || r.URL.Path != "/v1/responses" || !request.Stream || request.Model != selection.Model || request.Reasoning.Effort != selection.Effort || len(request.Tools) != 1 || request.Tools[0].Name != "router_read_file" || strings.Contains(string(body), root.RootPath) {
			t.Errorf("unexpected provider request: model=%s effort=%s tools=%v err=%v", request.Model, request.Reasoning.Effort, request.Tools, err)
			w.WriteHeader(400)
			return
		}
		var developer, user bool
		for _, msg := range request.Input {
			content := string(msg.Content)
			developer = developer || msg.Role == "developer" && strings.Contains(content, "字符串数组")
			user = user || msg.Role == "user" && strings.Contains(content, "Check result.txt")
		}
		if !developer || !user {
			t.Errorf("incomplete prompt: developer=%t user=%t", developer, user)
		}
		n := calls.Add(1)
		var schema any
		if err := json.Unmarshal([]byte(`{"type":"object","additionalProperties":false,"required":["verdict","findings","missing","evidence_missing","defect"],"properties":{
            "defect":{"anyOf":[{"type":"object","additionalProperties":false,"required":["requirement","path","actual","reason"],"properties":{"requirement":{"type":"string"},"path":{"type":"string"},"actual":{"type":"string"},"reason":{"type":"string"}}},{"type":"null"}]},
			"verdict":{"type":"string","enum":["pass","fail","uncertain"]},
			"findings":{"type":"array","items":{"type":"string"}},
			"evidence_missing":{"type":"array","items":{"type":"string"}},
			"missing":{"type":"array","items":{"type":"string"}}}}`), &schema); err != nil {
			t.Error(err)
		}
		format := request.Text.Format
		if format.Type != "json_schema" || !format.Strict || !reflect.DeepEqual(format.Schema, schema) {
			t.Errorf("request %d lacks strict project review schema: %+v", n, format)
		}
		args := `{"path":"result.txt"}`
		if scenario == "partial" {
			args = `{"path":"result.txt","max_bytes":3}`
		}
		item := fmt.Sprintf(`{"type":"function_call","name":"router_read_file","id":"fc_%d","arguments":%q,"call_id":"call_%d"}`, n, args, n)
		items := []string{item}
		if n > 1 && scenario == "delayed-tool" && strings.Count(string(body), "sdk-review-evidence") != int(n-1) {
			t.Error("missing previous read result")
		}
		if n == wantRequests {
			if scenario == "partial" {
				if !strings.Contains(string(body), `\"truncated\":true`) || strings.Contains(string(body), "sdk-review-evidence") {
					t.Error("expected a truncated tool response")
				}
			} else if !strings.Contains(string(body), "sdk-review-evidence") {
				t.Error("actual file content did not reach model")
			}
			message := func(id int, text string) string {
				return fmt.Sprintf(`{"type":"message","id":"msg_%d","role":"assistant","content":[{"type":"output_text","text":%q}]}`, id, text)
			}
			items[0] = message(1, output)
			switch scenario {
			case "commentary":
				items[0] = strings.Replace(items[0], `"role"`, `"phase":"commentary","role"`, 1)
			case "split-items":
				items = []string{message(1, output[:10]), message(2, output[10:])}
			}
		}
		if n > wantRequests {
			t.Error("unexpected extra model turn")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.created","response":{"id":"r1"}}`+"\n\n")
		if n == 2 && scenario == "cancel" {
			w.(http.Flusher).Flush()
			uc := usecase.Service{Registry: app}
			if err := uc.CancelSessionTurn(ctx, usecase.CancelSessionTurnInput{RootID: rootID, Key: key}); err != nil {
				t.Error(err)
			}
			return
		}
		if n == 2 && scenario == "truncated" {
			fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"private-test"}`+"\n\n")
			return
		}
		if n != 2 || !strings.HasPrefix(scenario, "terminal-") {
			for _, part := range items {
				fmt.Fprintf(w, "data: %s\n\n", `{"type":"response.output_item.done","item":`+part+`}`)
			}
		} else {
			items[0] = strings.Replace(items[0], `"role"`, `"phase":"final_answer","status":"completed","role"`, 1)
			if scenario == "terminal-absent" {
				items = nil
			}
			fmt.Fprint(w, "event: response.completed\n")
		}
		fmt.Fprintf(w, "data: %s\n\n", `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+strings.Join(items, ",")+`],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`)
		if scenario == "broken-tail" && n == 2 {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		if scenario == "delayed-tool" && n == 3 || scenario == "delayed-invalid" && n == 2 {
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				t.Error("upstream request canceled during delayed tail")
				return
			case <-time.After(300 * time.Millisecond):
			}
			if scenario == "delayed-invalid" {
				fmt.Fprint(w, `data: {"type":"response.created","response":{"id":"private-test"}}`+"\n\n")
			} else {
				fmt.Fprint(w, "data: [DONE]\n\n")
			}
		}
	}))
	defer mock.Close()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	config := fmt.Sprintf("model_provider='llmux'\n[model_providers.llmux]\nname='fixture'\nwire_api='responses'\nenv_key='LLMUX_API_KEY'\nbase_url='%s/v1'\n", mock.URL)
	if err = os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := mindfs.CaptureScopedProjectDeliveryBaseline(ctx, root.RootPath, files)
	if err != nil {
		t.Fatal(err)
	}
	base.DeliveryFiles = `["result.txt"]`
	wrong := base
	wrong.Commit = "wrong"
	if err = svc.StartProjectDeliveryReview(ctx, rootID, task.ID, run.ID, "mismatched-action", selection, wrong); err == nil || calls.Load() != 0 {
		t.Fatalf("unapproved commit started: %v calls=%d", err, calls.Load())
	}
	start := func() error {
		return svc.StartProjectDeliveryReview(ctx, rootID, task.ID, run.ID, "approved-sdk-action", selection, base)
	}
	if err = start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(35 * time.Second)
	var status mindfs.ProjectDeliveryReview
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
	if wantErr == "" {
		if status.Status != "passed" || status.Error != "" || !reflect.DeepEqual(status.Findings, []string{"result.txt contains sdk-review-evidence"}) {
			t.Fatalf("SDK review did not pass: %+v", status)
		}
	} else if status.Status != "failed" || !strings.Contains(status.Error, wantErr) {
		t.Fatalf("want failure %q, got %+v", wantErr, status)
	}
	if status.ActionID != "approved-sdk-action" || status.RunID != run.ID || status.TaskID != task.ID || status.Baseline != base || status.Selection != selection {
		t.Fatalf("receipt identity changed: %+v", status)
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	replay, err := svc.ProjectDeliveryReviewStatus(ctx, rootID, task.ID, run.ID)
	if err != nil || !reflect.DeepEqual(status, replay) || calls.Load() != wantRequests {
		t.Fatalf("replay=%+v err=%v provider requests=%d", replay, err, calls.Load())
	}
	records.check(t, scenario, wantRequests, len(output))
	manager, err := app.GetSessionManager(rootID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := manager.GetMeta(ctx, key)
	if err != nil || sess.TaskID != task.ID || sess.Key != key || sess.Model != selection.Model || sess.WorkDir != "" {
		t.Fatalf("review session=%+v err=%v", sess, err)
	}
}

// Only retain the diagnostic line. The SDK and the app also log concurrently.
type reviewLog struct {
	sync.Mutex
	lines []string
}

func (l *reviewLog) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	if _, line, ok := strings.Cut(string(p), "[project-review-output] "); ok {
		l.lines = append(l.lines, line)
	}
	return len(p), nil
}

func (l *reviewLog) check(t *testing.T, scenario string, requests int32, outputBytes int) {
	t.Helper()
	l.Lock()
	defer l.Unlock()
	if len(l.lines) != 1 {
		t.Fatalf("diagnostic count=%d", len(l.lines))
	}
	line := l.lines[0]
	for _, secret := range []string{"private-test", "approved-sdk-action", "sdk-review-evidence", "result.txt", "prefix", "verdict", "missing", "findings", "context canceled", "unexpected EOF", "unexpected event", "multiple Codex"} {
		if strings.Contains(line, secret) {
			t.Fatal("diagnostic contains payload or identity")
		}
	}
	want := map[string][]string{
		"rejected":          {"stage=rejected", "shape=object"},
		"uncertain":         {"stage=rejected", "shape=object"},
		"delayed-tool":      {"completed=4", "stream_errors=0", "turn_done=1", fmt.Sprintf("rpc=1/%d", outputBytes), fmt.Sprintf("chunks=1/%d", outputBytes), "stage=parsed"},
		"cancel":            {"error_request=2", "error_phase=turn", "error_kind=canceled", "stage=turn_error", "shape=unavailable"},
		"broken-tail":       {"error_request=2", "error_phase=tail", "error_kind=truncated", "truncated=1", "stage=turn_error"},
		"delayed-invalid":   {"error_request=2", "error_phase=tail", "error_kind=protocol", "stream_errors=1", "stage=turn_error", "shape=unavailable"},
		"truncated":         {"error_request=2", "error_phase=stream", "error_kind=truncated", "completed=1", "stream_errors=1", "truncated=1", "deltas=1/12", "turn_done=0", "shape=unavailable", "stage=turn_error"},
		"valid":             {fmt.Sprintf("done=1/%d", outputBytes), fmt.Sprintf("terminal=1/%d", outputBytes), "restored=0", fmt.Sprintf("rpc=1/%d", outputBytes), fmt.Sprintf("chunks=1/%d", outputBytes), "turn_done=1", "shape=object"},
		"terminal-only":     {"done=0/0", fmt.Sprintf("terminal=1/%d", outputBytes), "restored=1", fmt.Sprintf("rpc=1/%d", outputBytes), fmt.Sprintf("chunks=1/%d", outputBytes), fmt.Sprintf("bytes=%d", outputBytes), "shape=object"},
		"terminal-absent":   {"terminal=0/0", "restored=0", "rpc=0/0", "chunks=0/0", "shape=empty"},
		"terminal-empty":    {"terminal=1/0", "restored=1", "shape=empty"},
		"terminal-extra":    {"shape=invalid"},
		"terminal-multiple": {"shape=multiple_objects"},
		"terminal-missing":  {"shape=object", "stage=parse_error"},
		"split-items":       {"error_request=2", "error_phase=stream", "error_kind=protocol", fmt.Sprintf("done=2/%d", outputBytes), "stage=turn_error", "shape=unavailable", "stream_errors=1"},
		"commentary":        {"rpc=0/0", "shape=empty", "commentary=1"},
	}
	for _, field := range append(want[scenario], fmt.Sprintf("requests=%d", requests), fmt.Sprintf("strict=%d", requests)) {
		if !strings.Contains(" "+strings.TrimSpace(line)+" ", " "+field+" ") {
			t.Errorf("diagnostic missing %s", field)
		}
	}
}
