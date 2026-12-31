package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// 工作区事实与重建工具（inspect_worktree / manage_worktree）的派发测试：
// inspect 只读任务行，manage 必须真的把重建转到 service 端口上，
// 而不是注册一个名字就完事。

type worktreeFacts struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	Present    bool   `json:"present"`
	RemotePath string `json:"remote_path,omitempty"`
}

func worktreeToolEnv(t *testing.T, svc *Service, rootID, taskID string) *routerToolEnv {
	t.Helper()
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	return &routerToolEnv{
		store:     store,
		service:   svc,
		brief:     &SituationBrief{Task: RouterBriefTask{ID: taskID, RootID: rootID}},
		collector: newRouterTurnCollector(RouterConfig{}.Normalized()),
	}
}

func TestRouterInspectWorktreeTool(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID, Input: "工作区事实", CreateWorktree: true,
		WorktreeBranchMode: "existing", WorktreeBranch: "feature/a",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	env := worktreeToolEnv(t, svc, root.ID, detail.Task.ID)
	tool := toolByName(t, env, "router_inspect_worktree")

	raw, err := tool.Handler(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var out struct {
		TaskID         string         `json:"task_id"`
		CreateWorktree bool           `json:"create_worktree"`
		Worktree       *worktreeFacts `json:"worktree"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if !out.CreateWorktree || out.Worktree == nil || !out.Worktree.Present {
		t.Fatalf("worktree facts = %+v / %+v", out.CreateWorktree, out.Worktree)
	}
	if out.Worktree.Branch != "feature/a" {
		t.Fatalf("branch = %q, want feature/a", out.Worktree.Branch)
	}

	// 目录被删后：present=false，Router 据此建议重建；只读工具不写动作。
	if err := os.RemoveAll(detail.Task.WorktreePath); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	raw, err = tool.Handler(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("handler after delete: %v", err)
	}
	out.Worktree = nil
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if out.Worktree == nil || out.Worktree.Present {
		t.Fatalf("worktree after delete = %+v, want present=false", out.Worktree)
	}
	if actions := env.collector.snapshot(); len(actions) != 0 {
		t.Fatalf("read tool must not record actions: %+v", actions)
	}

	// 没开 worktree 的任务：worktree=null 且 create_worktree=false，不报错。
	plain, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Input: "没有工作区"})
	if err != nil {
		t.Fatalf("CreateTask plain: %v", err)
	}
	plainEnv := worktreeToolEnv(t, svc, root.ID, plain.Task.ID)
	raw, err = toolByName(t, plainEnv, "router_inspect_worktree").Handler(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("plain handler: %v", err)
	}
	out.Worktree = &worktreeFacts{Present: true}
	out.CreateWorktree = true
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if out.CreateWorktree || out.Worktree != nil {
		t.Fatalf("plain task facts = create=%v worktree=%+v", out.CreateWorktree, out.Worktree)
	}
}

// 没有任务上下文（brief 或服务没装）时显式报错，不静默什么都不做。
func TestRouterManageWorktreeToolRequiresContext(t *testing.T) {
	ctx := context.Background()
	empty := &routerToolEnv{collector: newRouterTurnCollector(RouterConfig{})}
	if _, err := toolByName(t, empty, "router_manage_worktree").Handler(ctx, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "没有任务上下文") {
		t.Fatalf("no-context error = %v", err)
	}
}

// 任务没开 worktree：端口拒绝，错误原样带出（Router 据此停手而不是装死）。
func TestRouterManageWorktreeToolRejectsTaskWithoutWorktree(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Input: "没有工作区"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	env := worktreeToolEnv(t, svc, root.ID, detail.Task.ID)
	if _, err := toolByName(t, env, "router_manage_worktree").Handler(ctx, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "no worktree") {
		t.Fatalf("no-worktree error = %v", err)
	}
}

// rebuild 必须真的落到 service 端口：目录删掉后调一次，目录回来、present=true。
func TestRouterManageWorktreeToolRebuildsDeletedDir(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	svc, root := newTestService(t, runner)
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID, Input: "重建工作区", CreateWorktree: true,
		WorktreeBranchMode: "existing", WorktreeBranch: "feature/a",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	created := runner.worktreeCreateCount
	if err := os.RemoveAll(detail.Task.WorktreePath); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	env := worktreeToolEnv(t, svc, root.ID, detail.Task.ID)
	tool := toolByName(t, env, "router_manage_worktree")
	raw, err := tool.Handler(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	var out struct {
		TaskID       string         `json:"task_id"`
		TaskStatus   string         `json:"task_status"`
		Worktree     *worktreeFacts `json:"worktree"`
		RebuildError string         `json:"rebuild_error"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if out.Worktree == nil || !out.Worktree.Present {
		t.Fatalf("worktree after rebuild = %+v, want present=true", out.Worktree)
	}
	if strings.TrimSpace(out.RebuildError) != "" {
		t.Fatalf("rebuild_error = %q, want empty", out.RebuildError)
	}
	if runner.worktreeCreateCount <= created {
		t.Fatalf("CreateTaskWorktree count = %d, want > %d", runner.worktreeCreateCount, created)
	}
	if actions := env.collector.snapshot(); len(actions) != 0 {
		t.Fatalf("manage tool must not record actions: %+v", actions)
	}
}
