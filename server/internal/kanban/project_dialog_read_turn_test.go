package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lcDialogReadAgent struct {
	called   bool
	toolName string
	readOut  string
	callErr  string
	names    []string
}

func (a *lcDialogReadAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	a.called = true
	a.names = a.names[:0]
	for _, t := range req.Tools {
		a.names = append(a.names, t.Name)
	}
	for _, t := range req.Tools {
		if t.Name != "router_read_file" {
			continue
		}
		a.toolName = t.Name
		out, err := t.Handler(ctx, json.RawMessage(`{"path":"note.txt"}`))
		if err != nil {
			a.callErr = err.Error()
			return RouterAgentResult{}, err
		}
		a.readOut = out
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: out}, nil
	}
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "no-read-tool"}, nil
}

func (*lcDialogReadAgent) CloseRouterSession(context.Context, string, string) error { return nil }

func lcVerifiedReadCap() RouterReadCapability {
	return RouterReadCapability{
		Adapter: "test", Verified: true, VerifiedAt: time.Now().UTC(),
		ToolPolicyEnforced: true, WorkingDirectoryIsolated: true,
		BuiltinToolsDisabled: true, ExternalToolsDisabled: true,
	}
}

func TestLCDialogReadTurn(t *testing.T) {
	t.Run("authorized_read_file", func(t *testing.T) {
		ctx := context.Background()
		agent := &lcDialogReadAgent{}
		svc, _, rootID := newLCService(t, agent)
		root, err := svc.Roots.GetRoot(rootID)
		if err != nil {
			t.Fatalf("GetRoot: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("hello-from-project-dialog"), 0o644); err != nil {
			t.Fatalf("write note: %v", err)
		}
		ref := lcRef(rootID, "proj_dialog_read", "ri-read")
		svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
		})
		msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: "请读取 note.txt",
			ClientMessageID: "c-read", ReplyID: "r-read", Source: "desktop",
		})
		if err != nil {
			t.Fatalf("PostProjectDialogMessage: %v", err)
		}
		res, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
		if err != nil {
			t.Fatalf("RunProjectDialogTurn: %v (toolErr=%s)", err, agent.callErr)
		}
		if agent.toolName != "router_read_file" {
			t.Fatalf("toolName=%q, want router_read_file (tools were not wired)", agent.toolName)
		}
		if !strings.Contains(agent.readOut, "hello-from-project-dialog") {
			t.Fatalf("readOut=%q, want file content", agent.readOut)
		}
		if !strings.Contains(res.Result.FinalText, "hello-from-project-dialog") {
			t.Fatalf("final=%q, want file content", res.Result.FinalText)
		}
		// 项目主对话不创建 Task，也不伪造 task_id。
		store, err := svc.taskStore(rootID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		var taskCount int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE root_id = ?`, rootID).Scan(&taskCount); err != nil {
			t.Fatalf("count tasks: %v", err)
		}
		if taskCount != 0 {
			t.Fatalf("task rows=%d, want 0 (project dialog must not create task)", taskCount)
		}
		for _, name := range agent.names {
			if strings.Contains(name, "write") || strings.Contains(name, "mutate") || strings.Contains(name, "start_run") {
				t.Fatalf("unexpected write/control tool exposed: %v", agent.names)
			}
		}
	})

	t.Run("default_closed_without_grant", func(t *testing.T) {
		ctx := context.Background()
		agent := &lcDialogReadAgent{}
		svc, _, rootID := newLCService(t, agent)
		root, _ := svc.Roots.GetRoot(rootID)
		_ = os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("secret"), 0o644)
		ref := lcRef(rootID, "proj_dialog_nogrant", "ri-read")
		msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: "请读取 note.txt",
			ClientMessageID: "c-ng", ReplyID: "r-ng", Source: "desktop",
		})
		if err != nil {
			t.Fatalf("PostProjectDialogMessage: %v", err)
		}
		res, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
		if err != nil {
			t.Fatalf("RunProjectDialogTurn: %v", err)
		}
		if agent.toolName != "" {
			t.Fatalf("toolName=%q, want no read tool when grant missing", agent.toolName)
		}
		if len(agent.names) != 0 {
			t.Fatalf("tools=%v, want none when grant missing", agent.names)
		}
		if res.Result.FinalText != "no-read-tool" {
			t.Fatalf("final=%q, want no-read-tool", res.Result.FinalText)
		}
	})

	t.Run("reject_expired_wrong_project_old_callback", func(t *testing.T) {
		ctx := context.Background()
		agent := &lcDialogReadAgent{}
		svc, _, rootID := newLCService(t, agent)
		root, _ := svc.Roots.GetRoot(rootID)
		_ = os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("secret"), 0o644)
		ref := lcRef(rootID, "proj_dialog_reject", "ri-read")
		msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: "请读取 note.txt",
			ClientMessageID: "c-r", ReplyID: "r-r", Source: "desktop",
		})
		if err != nil {
			t.Fatalf("PostProjectDialogMessage: %v", err)
		}

		// 过期
		svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(), ExpiresAt: time.Now().Add(-time.Minute),
		})
		if _, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("expired err=%v, want ErrRouterReadUnauthorized", err)
		}

		// 换项目
		svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: "other-project", RootInstance: ref.RootInstance,
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
		})
		if _, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("wrong project err=%v, want ErrRouterReadUnauthorized", err)
		}

		// 旧回调（直接用旧 target，模拟过期绑定后回调）不可读：必须通过 target 校验。
		bad := &RouterReadBoundary{Authorization: RouterReadAuthorization{Authorized: true, ActorID: "owner-1", ProjectID: ref.ProjectID, RootID: rootID, RootPath: root.RootPath, ExpiresAt: time.Now().Add(-time.Minute)}, Capability: lcVerifiedReadCap()}
		if _, err := bad.authorizeProjectRoot(); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("stale callback authorize err=%v, want ErrRouterReadUnauthorized", err)
		}
	})

	t.Run("reject_wrong_root_instance_or_unverified_capability", func(t *testing.T) {
		ctx := context.Background()
		agent := &lcDialogReadAgent{}
		svc, _, rootID := newLCService(t, agent)
		root, _ := svc.Roots.GetRoot(rootID)
		_ = os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("secret"), 0o644)
		ref := lcRef(rootID, "proj_dialog_reject2", "ri-read")
		msg, _, _ := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: rootID, Ref: ref, Body: "请读取 note.txt",
			ClientMessageID: "c-r2", ReplyID: "r-r2", Source: "desktop",
		})
		// 换根实例
		svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: ref.ProjectID, RootInstance: "other-instance",
			RootPath: root.RootPath, Capability: lcVerifiedReadCap(),
		})
		if _, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second); !errors.Is(err, ErrRouterReadUnauthorized) {
			t.Fatalf("wrong root instance err=%v, want ErrRouterReadUnauthorized", err)
		}
		// 未验证能力
		badCap := lcVerifiedReadCap()
		badCap.Verified = false
		svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{
			ActorID: "owner-1", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance,
			RootPath: root.RootPath, Capability: badCap,
		})
		if _, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second); !errors.Is(err, ErrRouterReadCapabilityUnverified) {
			t.Fatalf("unverified cap err=%v, want ErrRouterReadCapabilityUnverified", err)
		}
		if agent.toolName != "" {
			t.Fatalf("tool should not run on rejected capability, got %q", agent.toolName)
		}
	})
}

func TestLCDialogReadTurnRevokeDuringTurn(t *testing.T) {
	ctx := context.Background()
	a := &projectRequestProbe{lcContextAgent: newLCContextAgent(false)}
	svc, _, rootID := newLCService(t, a)
	root, err := svc.Roots.GetRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root.RootPath, "note.txt"), []byte("probe"), 0600); err != nil {
		t.Fatal(err)
	}
	ref := lcRef(rootID, "project-read-revoke", "ri-live")
	grant := &ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()}
	svc.SetProjectDialogReadGrant(grant)
	defer svc.SetProjectDialogReadGrant(nil)
	msg, _, err := svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: rootID, Ref: ref, Body: "read"})
	if err != nil {
		t.Fatal(err)
	}
	var read RouterToolSpec
	args := json.RawMessage(`{"path":"note.txt"}`)
	a.inspect = func(c context.Context, r RouterAgentRequest) {
		if _, ok := c.Deadline(); ok || r.Timeout != 0 {
			t.Error("implicit project timeout restored")
		}
		for _, tool := range r.Tools {
			if tool.Name == "router_read_file" {
				read = tool
			}
		}
		if read.Handler == nil {
			t.Fatal("missing read tool")
		}
		if _, err := read.Handler(c, args); err != nil {
			t.Fatal(err)
		}
		svc.SetProjectDialogReadGrant(nil)
		if _, err := read.Handler(c, args); err == nil {
			t.Error("revoked grant still reads")
		}
		svc.SetProjectDialogReadGrant(grant)
		if _, err := read.Handler(c, args); err == nil {
			t.Error("old callback revived after identical regrant")
		}
	}
	if _, err := svc.RunProjectDialogTurn(ctx, msg, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Handler(ctx, args); err == nil {
		t.Error("callback usable after turn ended")
	}
}
