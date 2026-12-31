//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

func TestLCProjectSDKLateHandle(t *testing.T) {
	app := &AppContext{}
	b := app.projectRouterToolBindings("root", "router-p-test")
	calls := 0
	spec := mindfs.RouterToolSpec{Name: "router_read_file", Handler: func(context.Context, json.RawMessage) (string, error) { calls++; return "ok", nil }}
	bind := func() func() {
		_, end := b.BeginTurn("same-id", []mindfs.RouterToolSpec{spec}, func(context.Context, string) error { return nil })
		return end
	}
	end := bind()
	old := routerAgentToolSpecs(app.projectRouterToolHandles("root", "router-p-test"))[0]
	end()
	endCurrent := bind()
	defer endCurrent()
	current := routerAgentToolSpecs(app.projectRouterToolHandles("root", "router-p-test"))[0]
	if _, err := old.Handler(t.Context(), json.RawMessage(`{}`)); err == nil || calls != 0 {
		t.Fatalf("late SDK callback used new grant: calls=%d err=%v", calls, err)
	}
	if _, err := current.Handler(t.Context(), json.RawMessage(`{}`)); err != nil || calls != 1 {
		t.Fatalf("current SDK callback: calls=%d err=%v", calls, err)
	}
}

// Only the CLI is simulated. Exercise the SDK stream, MCP, pool, session store and project service.
func TestLCProjectSDKDialog(t *testing.T) { checkProjectSDKDialog(t, false) }
func TestProjectClaudeImage(t *testing.T) { checkProjectSDKDialog(t, true) }

func checkProjectSDKDialog(t *testing.T, vision bool) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	cli := filepath.Join(dir, "claude-test")
	script := projectSDKCLI
	if vision {
		script = strings.Replace(script, "vision = False", "vision = True", 1)
	}
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: dir}
	defer app.ReleaseRootResources(root.ID)
	defer pool.CloseAll()
	svc := mindfs.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	if vision {
		svc.ProjectTaskIntake = func(context.Context, mindfs.ProjectContext, string, string, func() error) (string, error) {
			return "", errors.New("unexpected intake")
		}
		path, err := root.MetaFileAbsolutePath("upload/2026-12-27/shot.png")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	svc.SetRouterAgent(app)
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: "claude", Mode: mindfs.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_sdk", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	source, timeline := "test", ""
	if vision {
		source, timeline = "workspace", "project-main"
	}
	post := func(body, origin string) mindfs.ProjectDialogMessage {
		msg, queued, err := svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: body, Origin: origin, Source: source, Timeline: timeline, ClientMessageID: body})
		if err != nil || !queued {
			t.Fatalf("post: %v queued=%v", err, queued)
		}
		return msg
	}
	grant := &mindfs.ProjectDialogReadGrant{
		ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath,
		Capability: mindfs.RouterReadCapability{
			Adapter: "claude", Verified: true, VerifiedAt: time.Now(),
			ToolPolicyEnforced: true, WorkingDirectoryIsolated: true,
			BuiltinToolsDisabled: true, ExternalToolsDisabled: true,
		},
	}
	var key, hash string
	for i, body := range []string{"先核对", "  只读，暂停派发。\n", "刷新证据", "停止读取"} {
		if i == 1 {
			post("新回执", mindfs.ProjectDialogOriginEvent)
		}
		wantTools := i == 1 || i == 2
		if wantTools {
			if vision {
				body += "\n[file: .mindfs/upload/2026-12-27/shot.png]"
			}
			svc.SetProjectDialogReadGrant(grant)
		} else {
			svc.SetProjectDialogReadGrant(nil)
		}
		if err := os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("evidence-"+strings.TrimSpace(body)), 0600); err != nil {
			t.Fatal(err)
		}
		msg := post(body, mindfs.ProjectDialogOriginUser)
		result, err := svc.RunProjectDialogTurn(t.Context(), msg, 15*time.Second)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		// 即使调用方丢失模型返回值，原请求重传也只能读回该条答复。
		replay, queued, err := svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{
			RootID: root.ID, Ref: ref, Body: body, Origin: mindfs.ProjectDialogOriginUser, Source: source, Timeline: timeline, ClientMessageID: body,
		})
		if err != nil || queued || replay.ID != msg.ID {
			t.Fatalf("replay turn %d: queued=%t err=%v", i, queued, err)
		}
		answer, err := svc.ProjectDialogResult(t.Context(), result.Context, replay.ID)
		if err != nil || answer.State != mindfs.ProjectInboxProcessed || answer.ReplyID != "answer:"+msg.ID || answer.Body != result.Result.FinalText {
			t.Fatalf("read back turn %d: state=%s reply=%s err=%v", i, answer.State, answer.ReplyID, err)
		}
		rec, meta := result.Session, result.Result.Meta
		if rec == nil || rec.LastError != "" || rec.TurnID != "dialog:"+msg.ID || rec.PromptHash == "" || meta.PromptHash != rec.PromptHash || rec.TaskID != "" {
			t.Fatalf("turn %d: %+v meta=%+v", i, rec, meta)
		}
		if i == 0 {
			key, hash = rec.SessionKey, rec.PromptHash
		}
		if rec.SessionKey != key || rec.PromptHash != hash || meta.PromptTokens != 17 || meta.CompletionTokens != 3 || result.Result.FinalText != "received" {
			t.Errorf("turn %d: session=%+v meta=%+v", i, rec, meta)
		}
		data, err := os.ReadFile(filepath.Join(result.Result.Cwd, "turn.json"))
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Prompt, Tool string
			Resume       bool
		}
		if err := json.Unmarshal(data, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Resume != (i > 0) {
			t.Errorf("turn %d: resume=%v", i, wire.Resume)
		}
		env, err := mindfs.ParseRouterPromptEnvelope(wire.Prompt)
		if err != nil || env.RawInput != body || (env.BusinessOpening != "") != (i == 0) ||
			(i == 1 && (len(env.Backgrounds) != 1 || env.Backgrounds[0].Body != "新回执")) ||
			(i > 1 && len(env.Backgrounds) != 0) {
			t.Fatalf("turn %d: envelope=%+v err=%v", i, env, err)
		}
		wantEvidence := "evidence-" + strings.TrimSpace(body)
		if vision {
			wantEvidence = "image received"
		}
		if wantTools && !strings.Contains(wire.Tool, wantEvidence) || !wantTools && wire.Tool != "" {
			t.Errorf("turn %d tool=%q want authorized=%t", i, wire.Tool, wantTools)
		}
	}
}

const projectSDKCLI = `#!/usr/bin/env python3
import sys,json,pathlib,time,base64
vision = False
servers = []
def send(**msg):
    print(json.dumps(msg),flush=True)
for line in sys.stdin:
    event=json.loads(line)
    if event['type']=='control_request':
        if event['request']['subtype']=='initialize':
            servers=event['request'].get('sdkMcpServers',[])
            # This SDK registers the waiter after Write. Model CLI startup
            # so an instant mock ACK cannot routinely outrun it under -race.
            time.sleep(0.03)
        send(type='control_response',response=dict(subtype='success',request_id=event['request_id'],response={}))
    elif event['type']=='user':
        prompt=event['message']['content']
        if isinstance(prompt,list): prompt=prompt[0]['text']
        if prompt=='/cost':
            send(type='control_request',request_id='list',request=dict(subtype='mcp_message',server_name='mindfs_router',message=dict(jsonrpc='2.0',id=0,method='tools/list')))
            tools=json.loads(next(sys.stdin))['response']['response']['mcp_response']['result']['tools']
            names=['mcp__mindfs_router__'+spec['name'] for spec in tools]
            if vision: assert 'mcp__mindfs_router__router_view_image' in names
            send(type='system',subtype='init',session_id='project-sdk',cwd=str(pathlib.Path.cwd()),permissionMode='default',tools=names,mcp_servers=[dict(name='mindfs_router',status='connected')])
            send(type='assistant',session_id='project-sdk',message=dict(content=[dict(type='text',text='Estimated cost: 0')]))
            send(type='result',subtype='success',session_id='project-sdk',usage=dict(input_tokens=0,output_tokens=0))
            continue
        tool=''
        if 'mindfs_router' in servers:
            name='router_view_image' if vision else 'router_read_file'
            args=dict(order=1) if vision else dict(path='note.txt')
            send(type='control_request',request_id='read',request=dict(subtype='mcp_message',server_name='mindfs_router',message=dict(jsonrpc='2.0',id=1,method='tools/call',params=dict(name=name,arguments=args))))
            tool=json.loads(next(sys.stdin))['response']
            if vision:
                block=tool['response']['mcp_response']['result']['content'][0]
                assert set(block)=={'type','data','mimeType'} and block['type']=='image' and block['mimeType']=='image/jpeg',list(block.keys())
                assert base64.b64decode(block['data'],validate=True).startswith(b'\xff\xd8')
                tool='image received'
            else:
                tool=json.dumps(tool,ensure_ascii=False)
        pathlib.Path('turn.json').write_text(json.dumps(dict(prompt=prompt,tool=tool,resume='--resume' in sys.argv)))
        folder=pathlib.Path('../claude/projects/test')
        folder.mkdir(parents=True,exist_ok=True)
        (folder/'project-sdk.jsonl').touch()
        send(type='assistant',message=dict(id='msg-test',model='claude-test',content=[dict(type='text',text='received')]))
        send(type='result',subtype='success',is_error=False,result='received',session_id='project-sdk',usage=dict(input_tokens=17,output_tokens=3))
`

// A valid grant cannot substitute for evidence from the process actually
// handling this turn. Reject changed tools before sending project content.
func TestLCProjectClaudeUnexpectedTool(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "peer")
	script := strings.Replace(projectSDKCLI, "tools=names,", "tools=names+['Bash'],", 1)
	script = strings.Replace(script, "if prompt=='/cost':", "pathlib.Path('observed').write_text(prompt)\n        if prompt=='/cost':", 1)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Protocol: agent.ProtocolClaudeSDK, Command: cli}}})
	defer pool.CloseAll()
	app := &AppContext{Dirs: dirs, Agents: pool, AccountDir: dir}
	defer app.ReleaseRootResources(root.ID)
	svc := mindfs.NewService(singleRootProviderT{root: root})
	app.Kanban = svc
	svc.SetRouterAgent(app)
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: "claude", Mode: mindfs.RouterModeRoute})
	defer svc.RouterServiceForRoot(root.ID).Close()
	ref := projectref.ProjectRef{ProjectID: "proj_drift", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
	cap := mindfs.RouterReadCapability{Adapter: "claude", Verified: true, VerifiedAt: time.Now(), ToolPolicyEnforced: true, WorkingDirectoryIsolated: true, BuiltinToolsDisabled: true, ExternalToolsDisabled: true}
	svc.SetProjectDialogReadGrant(&mindfs.ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	msg, queued, err := svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: "private question", Origin: mindfs.ProjectDialogOriginUser, Source: "test", ClientMessageID: "read"})
	if err != nil || !queued {
		t.Fatalf("post: %v", err)
	}
	_, err = svc.RunProjectDialogTurn(t.Context(), msg, 15*time.Second)
	if err == nil || !strings.Contains(err.Error(), "tool inventory mismatch") {
		t.Fatalf("unexpected result: %v", err)
	}
	_, work, err := app.projectContextPaths(ref.ProjectID, mindfs.ProjectMainContextKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(work, "observed"))
	if err != nil || string(got) != "/cost" {
		t.Fatalf("prompt %q err=%v", got, err)
	}
}
