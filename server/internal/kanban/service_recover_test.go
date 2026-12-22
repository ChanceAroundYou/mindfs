package kanban

import (
	"context"
	"testing"
)

type fakeSessionProbe struct{ found, resumable bool }

func (f fakeSessionProbe) Probe(sessionKey string) (bool, bool) { return f.found, f.resumable }

// newRecoverFixture 建一个「一个任务 + 一个已经绑好 session 的活动节点」，
// 让恢复路径能拿真实 attempt 当探针目标。
func newRecoverFixture(t *testing.T, sessionKey string) (*TaskStore, RunflowNode) {
	t.Helper()
	store, _, run, _ := newWorkflowCommentFixture(t, "t1", "run-rec", workflowCommentTestGraph)
	node := startWorkflowAgentNode(t, store, run.ID, "build", sessionKey)
	return store, node
}

// 重启可确定续跑原 session。
func TestRecover_DeterminableResumesOriginalSession(t *testing.T) {
	store, node := newRecoverFixture(t, "sess1")
	ctx := context.Background()
	if _, err := recordCommentForTest(ctx, t, store, commentFixture{
		TaskID: "t1", CommentID: "c1", RunflowNodeID: node.ID, SessionKey: "sess1",
		Message: "hello", Author: "user",
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := RecoverOnStartup(ctx, store, fakeSessionProbe{found: true, resumable: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.ResumeSession != "sess1" {
		t.Fatalf("expected resume sess1, got %q", plan.ResumeSession)
	}
	if plan.NeedsUser {
		t.Fatal("determinable recovery must not need user")
	}
}

// 重启不可确定 unknown，不重发 prompt，不自动建 attempt。
func TestRecover_UndeterminableMarksUnknownNoReplay(t *testing.T) {
	store, node := newRecoverFixture(t, "sess1")
	ctx := context.Background()
	if _, err := recordCommentForTest(ctx, t, store, commentFixture{
		TaskID: "t1", CommentID: "c1", RunflowNodeID: node.ID, SessionKey: "sess1",
		Message: "hello", Author: "user",
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := RecoverOnStartup(ctx, store, fakeSessionProbe{found: true, resumable: false})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NeedsUser {
		t.Fatal("undeterminable recovery must need user")
	}
	if len(plan.UnknownTaskIDs) != 1 || plan.UnknownTaskIDs[0] != "t1" {
		t.Fatalf("expected unknown task [t1], got %v", plan.UnknownTaskIDs)
	}
	if plan.ResumeSession != "" {
		t.Fatalf("must not resume undeterminable session, got %q", plan.ResumeSession)
	}
	// 状态已标 unknown，留言本身留在队列里（证据不丢）。
	got, err := getCommentForTest(ctx, store, "c1")
	if err != nil {
		t.Fatalf("comment must stay queued as evidence: %v", err)
	}
	if got.Status != CommentStatusUnknown {
		t.Fatalf("expected unknown, got %s", got.Status)
	}
}

// 未绑定目标的留言在重启后留在队列里，不算「投递结果不可确定」。这正是
// 「重启不该把没发出去的留言变成用户待办」的收口。
func TestRecover_UnboundCommentStaysQueued(t *testing.T) {
	store := newCommentStore(t)
	ctx := context.Background()
	if _, err := recordCommentForTest(ctx, t, store, commentFixture{
		TaskID: "t1", CommentID: "c1", Message: "还没投", Author: "user",
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := RecoverOnStartup(ctx, store, fakeSessionProbe{found: false, resumable: false})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NeedsUser || len(plan.UnknownTaskIDs) != 0 {
		t.Fatalf("unbound comment must not need user, got %+v", plan)
	}
	got, err := getCommentForTest(ctx, store, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != ContinueRequestQueued {
		t.Fatalf("unbound comment must stay queued, got %s", got.Status)
	}
}
