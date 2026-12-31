//go:build linux

package app

import (
	"context"
	"encoding/json"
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

// Exercise separate SDK runtimes. No tool handlers are supplied by the test.
// The confirmed value is outside the continuity excerpt and is not repeated in
// either the first reply or the new model's request.
func TestOwnerSDKSwitchAndPublish(t *testing.T) {
	if os.Getenv("MINDFS_TEST_PROJECT_CODEX_REAL") != "1" || os.Getenv("MINDFS_TEST_ISOLATED_CHECKS") != "1" {
		t.Skip("requires isolated Codex and bubblewrap")
	}
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	f := newLCGrantFixture(t)
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	f.shared.writerGate = mindfs.NewWriterGate()
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: cli}}})
	defer f.shared.pool.CloseAll()
	f.shared.routerConfig = mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, Agent: "codex", Model: "gpt-6-luna", Effort: "high", TurnTimeout: 180 * time.Second}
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
	audit := &ownerDocumentProbe{RouterAgent: ws}
	trace := &recoverySDK{RouterAgent: audit}
	svc.SetRouterAgent(trace)
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wireApprovalLedger(ws, mgr.NewHTTPHandler(ws, "owner-switch"))
	v, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || !v.Active {
		t.Fatalf("isolated workspace: %v", err)
	}
	turn := func(id, body string) string {
		t.Helper()
		msg, queued, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: v.Main.Ref, OwnerID: v.Main.OwnerID, ContextKey: v.Main.ContextKey, Source: "workspace", Timeline: "project-main", Origin: mindfs.ProjectDialogOriginUser, ClientMessageID: id, Body: body})
		if err != nil || !queued {
			t.Fatalf("post: %v", err)
		}
		res, err := svc.RunProjectDialogTurn(ctx, msg, 180*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("model=%s message=%s input=%d output=%d answer=%s", svc.ProjectRouterConfig(v.Main.Ref).Model, msg.ID, res.Result.Meta.PromptTokens, res.Result.Meta.CompletionTokens, res.Result.FinalText)
		return res.Result.FinalText
	}
	filler := strings.Repeat("普通背景材料，仅供参考。", 32)
	const marker = "RIVER-9283"
	first := turn("decision", "这次只记录讨论，不执行，回复收到即可。"+filler+"\n我确认最终交付代号为 "+marker+"。\n"+filler+"\n只回复收到，不复述代号。")
	if strings.Contains(first, marker) {
		t.Fatal("prior answer included the decision")
	}
	if err = svc.SelectProjectRouterEffort(ctx, v.Main, "codex", "gpt-6.1-terra", "high"); err != nil {
		t.Fatal(err)
	}
	answer := turn("publish", "请亲自使用 project_inspect 的 history 回读上一条用户原文，核对我确认的最终交付代号。在项目根新建 decision.md，正文只有该代号一行。用 router_read_file 复读并用 router_readonly_shell 的 git diff --check 检查该文件，回复代号及检查结果。不建卡、不提交。")
	trace.mu.Lock()
	defer trace.mu.Unlock()
	t.Logf("actual calls=%v", trace.log)
	if len(trace.writes) != 1 || trace.writes[0] != "project_edit_document" {
		t.Fatalf("unexpected writes %v", trace.writes)
	}
	for _, name := range []string{"project_inspect", "router_read_file", "router_readonly_shell"} {
		found := false
		for _, call := range trace.log {
			if strings.HasPrefix(call, name+" ") && strings.Contains(call, "=> <nil>") && (name != "project_inspect" || strings.Contains(call, "history")) && (name != "router_readonly_shell" || strings.Contains(call, "--check")) {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing successful tool: %s", name)
		}
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if audit.written == "" || audit.written != audit.read || audit.read != audit.checked {
		t.Fatalf("version mismatch written=%s read=%s checked=%s", audit.written, audit.read, audit.checked)
	}
	data, err := os.ReadFile(filepath.Join(root.RootPath, "decision.md"))
	if err != nil || strings.TrimSpace(string(data)) != marker || !strings.Contains(answer, marker) {
		t.Fatalf("document=%q %v", data, err)
	}
	cards, err := svc.ListTasks(ctx, root.ID, mindfs.ListTasksOptions{})
	if err != nil || len(cards) != 0 {
		t.Fatalf("unexpected tasks=%d %v", len(cards), err)
	}
}

type ownerDocumentProbe struct {
	mindfs.RouterAgent
	mu                     sync.Mutex
	written, read, checked string
}

func (a *ownerDocumentProbe) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	req.Tools = append([]mindfs.RouterToolSpec(nil), req.Tools...)
	bound := false
	for i, tool := range req.Tools {
		if tool.Name == "project_edit_document" {
			bound = true
		}
		req.Tools[i].Handler = func(ctx context.Context, raw json.RawMessage) (string, error) {
			out, err := tool.Handler(ctx, raw)
			if err != nil {
				return out, err
			}
			var in struct {
				Path string
				Argv []string
			}
			var facts map[string]any
			if json.Unmarshal(raw, &in) == nil && json.Unmarshal([]byte(out), &facts) == nil {
				a.mu.Lock()
				defer a.mu.Unlock()
				switch tool.Name {
				case "project_edit_document":
					if facts["state"] == "verified" && facts["path"] == "decision.md" {
						a.written, _ = facts["expected_version"].(string)
					}
				case "router_read_file":
					if in.Path == "decision.md" && a.written != "" {
						a.read, _ = facts["version"].(string)
					}
				case "router_readonly_shell":
					if len(in.Argv) == 4 && in.Argv[3] == "decision.md" && facts["result"] == "clean" && facts["check"] == "git diff --check" {
						a.checked, _ = facts["version"].(string)
					}
				}
			}
			return out, nil
		}
	}
	if !bound {
		return mindfs.RouterAgentResult{}, os.ErrPermission
	}
	return a.RouterAgent.RunRouterTurn(ctx, req)
}
