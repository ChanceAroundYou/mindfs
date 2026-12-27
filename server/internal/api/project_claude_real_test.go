//go:build !windows

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func TestLCProjectClaudeRealSDKRead(t *testing.T) {
	cli, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("requires Claude Code CLI")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var msg struct {
			Messages []struct{ Content json.RawMessage }
			Tools    []struct {
				Name   string
				Schema struct {
					Required   []string
					Properties map[string]any
				} `json:"input_schema"`
			}
			Stream       bool
			OutputConfig struct{ Effort string } `json:"output_config"`
		}
		if json.Unmarshal(raw, &msg) != nil || !msg.Stream || r.URL.Path != "/v1/messages" || strings.Contains(string(raw), "/cost") {
			t.Errorf("unexpected provider request: %s", r.URL.Path)
			http.Error(w, "invalid", 400)
			return
		}
		names := []string{}
		for _, item := range msg.Tools {
			names = append(names, item.Name)
			if item.Name == types.RouterToolPrefix+"project_tasks" && (len(item.Schema.Required) != 0 || item.Schema.Properties["task"] == nil) {
				t.Errorf("unexpected schema: %+v", item.Schema)
			}
		}
		slices.Sort(names)
		want := []string{types.RouterToolPrefix + "router_read_file", types.RouterToolPrefix + "router_read_git_diff", types.RouterToolPrefix + "router_read_log"}
		for _, key := range []string{"project_tasks", "project_find_files", "project_inspect", "router_capabilities", "router_search_code", "router_git_inspect", "router_validate_runflow", "router_list_attachments", "router_read_attachment", "router_read_resource", "router_browser_inspect", "router_view_image"} {
			want = append(want, types.RouterToolPrefix+key)
		}
		slices.Sort(want)
		if !slices.Equal(names, want) {
			t.Errorf("tool inventory %v", names)
		}
		n := calls.Add(1)
		if n > 2 && msg.OutputConfig.Effort != "high" {
			t.Errorf("second turn Claude effort = %q, want high", msg.OutputConfig.Effort)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(kind, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", kind, kind, fields) }
		send("message_start", fmt.Sprintf(`,"message":{"id":"msg_%d","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}`, n))
		reason := "end_turn"
		if n == 3 && !strings.Contains(string(raw), "received") {
			t.Error("first answer missing on resume")
		}
		if n == 3 {
			reason = "tool_use"
			send("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"toolu_query","name":"mcp__mindfs_router__project_tasks","input":{}}`)
			send("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"task\":\"#295\"}"}`)
		} else if n == 5 {
			reason = "tool_use"
			send("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"toolu_image","name":"mcp__mindfs_router__router_view_image","input":{}}`)
			send("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"shot.png\"}"}`)
		} else if n%2 == 1 {
			reason = "tool_use"
			send("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"toolu_read","name":"mcp__mindfs_router__router_read_file","input":{}}`)
			send("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"note.txt\"}"}`)
		} else {
			if n == 6 {
				var blocks []struct {
					Type    string
					ID      string `json:"tool_use_id"`
					Content []struct {
						Type   string
						Source struct {
							Type, Data string
							Media      string `json:"media_type"`
						}
					}
				}
				if len(msg.Messages) == 0 || json.Unmarshal(msg.Messages[len(msg.Messages)-1].Content, &blocks) != nil {
					t.Error("missing image tool result")
				}
				found := false
				for _, block := range blocks {
					if block.Type != "tool_result" || block.ID != "toolu_image" {
						continue
					}
					for _, part := range block.Content {
						if part.Type == "image" && part.Source.Type == "base64" && part.Source.Media == "image/jpeg" {
							_, err := jpeg.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(part.Source.Data)))
							found = err == nil
						}
					}
				}
				if !found {
					t.Error("Claude did not receive a native JPEG result")
				}
			}
			if n > 6 || n == 2 && !strings.Contains(string(raw), "verified-project-evidence") || n == 4 && !strings.Contains(string(raw), "archived-evidence") {
				t.Error("project read did not return evidence")
			}
			send("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
			send("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"received"}`)
		}
		send("content_block_stop", `,"index":0`)
		send("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":"%s","stop_sequence":null},"usage":{"output_tokens":1}`, reason))
		send("message_stop", "")
	}))
	defer mock.Close()
	t.Setenv("ANTHROPIC_BASE_URL", mock.URL)
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("verified-project-evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(root.RootPath, "shot.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(file, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: cli, Env: map[string]string{"ANTHROPIC_BASE_URL": mock.URL, "ANTHROPIC_API_KEY": "fixture"}}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: dir}
	defer app.ReleaseRootResources(root.ID)
	svc := kanban.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	svc.SetRouterAgent(app)
	seedObservedTask(t, svc, root.ID)
	svc.ProjectTaskIntake = func(context.Context, kanban.ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	svc.SetRouterConfig(kanban.RouterConfig{Agent: "claude", Model: "sonnet", Mode: kanban.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_claude", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	cap, err := app.ProjectClaudeReadCapability(kanban.ProjectDialogReadGrantRequest{Adapter: "claude", ProjectID: ref.ProjectID, ContextKey: kanban.ProjectMainContextKey, RootPath: root.RootPath})
	if err != nil || !cap.Verified || calls.Load() != 0 {
		t.Fatalf("offline capability: %+v err=%v calls=%d", cap, err, calls.Load())
	}
	svc.SetProjectDialogReadGrant(&kanban.ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	for i := 1; i <= 3; i++ {
		msg, queued, err := svc.PostProjectDialogMessage(t.Context(), kanban.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: "读取 note.txt", Origin: kanban.ProjectDialogOriginUser, Source: "test", ClientMessageID: fmt.Sprintf("read-%d", i)})
		if err != nil || !queued {
			t.Fatalf("post: %v", err)
		}
		if i == 2 {
			c, ok, err := svc.ResolveProjectContext(t.Context(), root.ID, ref.ProjectID, kanban.ProjectMainContextKey)
			if err != nil || !ok {
				t.Fatal(err)
			}
			if err = svc.SelectProjectRouterEffort(t.Context(), c, "claude", "sonnet", "high"); err != nil {
				t.Fatal(err)
			}
		}
		result, err := svc.RunProjectDialogTurn(t.Context(), msg, 25*time.Second)
		if err != nil || result.Result.FinalText != "received" || calls.Load() != int32(2*i) || result.Session.Agent != "claude" {
			t.Fatalf("turn err=%v final=%q calls=%d", err, result.Result.FinalText, calls.Load())
		}
	}
}
