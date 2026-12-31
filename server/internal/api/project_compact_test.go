//go:build !windows

package api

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
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

// Real project dialog, task store, dynamic tools and CLI, only the provider
// is local. Read the ledger through the same use case as the composer.
func TestProjectCompactSDK(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) { checkProjectCompactSDK(t, name, false) })
	}
}

// The terminal event may be the only place a final answer survives.
// Exercise the real isolated CLI and both ledgers without a paid request.
func TestProjectTerminalSDK(t *testing.T) {
	checkProjectCompactSDK(t, "codex", true)
}

func checkProjectCompactSDK(t *testing.T, name string, terminalOnly bool) {
	cli, err := exec.LookPath(name)
	if err != nil {
		t.Skip("CLI unavailable")
	}
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, dir)
	}
	var n atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Tools           []struct{ Name string }
			Input, Messages json.RawMessage
		}
		if json.Unmarshal(raw, &req) != nil {
			t.Error("malformed request")
			w.WriteHeader(400)
			return
		}
		tools := map[string]bool{}
		for _, tool := range req.Tools {
			tools[tool.Name] = true
		}
		prefix := ""
		history := req.Input
		if name == "claude" {
			prefix = "mcp__mindfs_router__"
			history = req.Messages
		}
		if !tools[prefix+"router_read_archive"] || !tools[prefix+"project_tasks"] || tools["Bash"] || tools["exec_command"] {
			t.Errorf("unexpected tools %v", tools)
			w.WriteHeader(400)
			return
		}
		id := n.Add(1)
		if terminalOnly && id >= 3 && id <= 6 {
			w.Header().Set("Content-Type", "text/event-stream")
			output := fmt.Sprintf(`{"type":"message","id":"msg_%d","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"received"}]}`, id)
			if id == 4 {
				output = ""
			}
			fmt.Fprint(w, `data: {"type":"response.created","response":{"id":"rt"}}`+"\n\n")
			if id == 6 {
				fmt.Fprint(w, `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m","role":"assistant","phase":"final_answer","status":"in_progress","content":[]}}`+"\n\n"+
					`data: {"type":"response.output_text.done","output_index":0,"item_id":"m","content_index":0,"text":"received"}`+"\n\n")
				output = ""
			}
			if id == 5 {
				// Same message ID, but the intermediate done frame had only whitespace.
				fmt.Fprintf(w, "event: response.output_item.done\ndata: %s\n\n",
					`{"type":"response.output_item.done","item":`+strings.Replace(output, "received", "  ", 1)+`}`)
			}
			fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n",
				`{"type":"response.completed","response":{"id":"rt","status":"completed","output":[`+output+`],"usage":{"input_tokens":200,"output_tokens":10,"total_tokens":210}}}`)
			return
		}
		tool, args := prefix+"project_tasks", "{}"
		switch id {
		case 1:
		case 2:
			match := regexp.MustCompile("archive_id=([A-Za-z0-9]+)").FindSubmatch(history)
			if len(match) != 2 || strings.Contains(string(history), "task_entry_09") {
				t.Errorf("task list not folded, history size %d, tail %.260s", len(history), history[max(0, len(history)-310):])
				w.WriteHeader(400)
				return
			}
			tool, args = prefix+"router_read_archive", fmt.Sprintf(`{"archive_id":"%s","max_bytes":14000}`, match[1])
		case 3:
			if !strings.Contains(string(history), "task_entry_09") {
				t.Error("lost interior of task list during readback")
			}
			tool = ""
		default:
			t.Error("unexpected provider retry")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if name == "claude" {
			projectCompactClaudeEvents(w, id, tool, args)
			return
		}
		item := fmt.Sprintf(`{"type":"function_call","name":%q,"id":"fc_%d","arguments":%q,"call_id":"call_%d"}`, tool, id, args, id)
		if tool == "" {
			item = `{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"received"}]}`
		}
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", `{"type":"response.created","response":{"id":"r1"}}`, `{"type":"response.output_item.done","item":`+item+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item+`],"usage":{"input_tokens":200,"output_tokens":10,"total_tokens":210}}}`)
	}))
	defer mock.Close()
	model, protocol := "gpt-6.3-astra", agent.ProtocolCodexSDK
	if name == "claude" {
		model, protocol = "claude-sonnet-4-6", agent.ProtocolClaudeSDK
	}
	t.Setenv("ANTHROPIC_BASE_URL", mock.URL)
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("TEST_CODEX_KEY", "fixture")
	cfg := fmt.Sprintf("model_provider='fixture'\n[model_providers.fixture]\nwire_api='responses'\nenv_key='TEST_CODEX_KEY'\nbase_url='%s/v1'\n", mock.URL)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	def := agent.Definition{Name: name, Protocol: protocol, Command: cli}
	if name == "claude" {
		def.Env = map[string]string{"ANTHROPIC_BASE_URL": mock.URL, "ANTHROPIC_API_KEY": "fixture"}
	}
	pool := agent.NewPoolWithOptions(agent.Config{Agents: []agent.Definition{def}}, agent.PoolOptions{LiveCompactMode: "on", LiveCompactArchiveDir: t.TempDir()})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: dir}
	defer app.ReleaseRootResources(root.ID)
	svc := mindfs.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	svc.SetRouterAgent(app)
	svc.ProjectTaskIntake = func(context.Context, mindfs.ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: name, Model: model, Mode: mindfs.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_compact", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	probe := app.ProjectCodexReadCapability
	if name == "claude" {
		probe = app.ProjectClaudeReadCapability
	}
	cap, err := probe(mindfs.ProjectDialogReadGrantRequest{Adapter: name, ProjectID: ref.ProjectID, ContextKey: mindfs.ProjectMainContextKey, RootPath: root.RootPath})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetProjectDialogReadGrant(&mindfs.ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 18 {
		id := fmt.Sprintf("task_entry_%02d", i)
		if _, err := store.CreateTask(t.Context(), mindfs.Task{ID: id, RootID: root.ID, TaskNumber: i + 1, Name: strings.Repeat("项目验收", 24), Status: mindfs.StatusPending}, mindfs.TaskEvent{ID: id, TaskID: id, Type: "created", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	msg, _, err := svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: "查任务进度", Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "read"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.RunProjectDialogTurn(t.Context(), msg, 25*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 3 || result.Result.FinalText != "received" {
		t.Fatalf("wrong response: %d requests", n.Load())
	}
	if terminalOnly {
		for i, body := range []string{"只返回空终态", "下一次独立查询", "只有正文完成事件"} {
			next, _, err := svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: body, Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: fmt.Sprintf("next-%d", i)})
			if err != nil {
				t.Fatal(err)
			}
			_, runErr := svc.RunProjectDialogTurn(t.Context(), next, 25*time.Second)
			page, err := svc.WorkspaceChatPage(t.Context(), result.Context, 0)
			if err != nil || len(page.Messages) != i+2 || page.ReplyPending || page.StopMessageID != "" || n.Load() != int32(i+4) {
				t.Fatalf("turn %d: page=%+v requests=%d err=%v turnErr=%v", i, page, n.Load(), err, runErr)
			}
			if page.Messages[0].Answer != "received" || page.Messages[1].State != "failed" || page.Messages[1].FailureCode != "empty_reply" || page.Messages[1].Answer != "" || (i == 0) != (runErr != nil) || i > 0 && page.Messages[i+1].Answer != "received" {
				t.Fatalf("turn %d: page=%+v turnErr=%v", i, page, runErr)
			}
		}
		return
	}
	view, err := (&usecase.Service{Registry: app}).GetSessionContextSaving(t.Context(), usecase.GetSessionContextSavingInput{RootID: root.ID, Key: result.Result.SessionKey})
	if err != nil || view.ProjectCompactStatus != "ready" || view.Requests != 2 || view.Latest.FirstForward == nil || view.Latest.FirstForward.ReadBacks.ToolReads != 1 || view.Latest.SavedBytes < 2000 || view.Latest.ReqBytes-view.Latest.FoldedBytes != view.Latest.SavedBytes {
		t.Fatalf("context saving: %+v %v", view, err)
	}
	status := app.projectSessionStatus(t.Context(), mindfs.ProjectContext{ProjectID: ref.ProjectID, ContextKey: mindfs.ProjectMainContextKey, SessionKey: result.Result.SessionKey, RootID: root.ID})
	if status == nil || status.Compact == nil || status.Compact.SavedBytes != view.Latest.SavedBytes {
		t.Fatal("workspace lost compact status")
	}
	t.Logf("project task list replay: %d -> %d bytes", view.Latest.ReqBytes, view.Latest.FoldedBytes)
}

func projectCompactClaudeEvents(w http.ResponseWriter, id int32, tool, args string) {
	send := func(kind, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields) }
	send("message_start", fmt.Sprintf(`,"message":{"id":"msg_%d","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}`, id))
	reason := "end_turn"
	if tool != "" {
		reason = "tool_use"
		send("content_block_start", fmt.Sprintf(`,"index":0,"content_block":{"type":"tool_use","id":"toolu_%d","name":%q,"input":{}}`, id, tool))
		send("content_block_delta", fmt.Sprintf(`,"index":0,"delta":{"type":"input_json_delta","partial_json":%q}`, args))
	} else {
		send("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
		send("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"received"}`)
	}
	send("content_block_stop", `,"index":0`)
	send("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":1}`, reason))
	send("message_stop", "")
}
