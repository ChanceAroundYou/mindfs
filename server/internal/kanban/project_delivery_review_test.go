package kanban

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectDeliveryReviewAndCloseout(t *testing.T) {
	t.Run("worktree", func(t *testing.T) { testDeliveryReview(t, true) })
	t.Run("project_root", func(t *testing.T) { testDeliveryReview(t, false) })
}
func testDeliveryReview(t *testing.T, worktree bool) {
	ctx := context.Background()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	dir := f.store.root.RootPath
	if worktree {
		dir = t.TempDir()
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, e := c.CombinedOutput(); e != nil {
			t.Fatalf("git: %v %s", e, out)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	file := filepath.Join(dir, "result.txt")
	if err := os.WriteFile(file, []byte("implementation"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "result.txt")
	if !worktree {
		must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!result.txt\n!.gitignore\n"), 0600), "ignore local state")
		git("add", ".gitignore")
	}
	git("commit", "-m", "delivery")
	if worktree {
		if err := f.store.setWorktreeRefs(ctx, id, f.store.root.ID, dir, true); err != nil {
			t.Fatal(err)
		}
	}
	seq := 0
	args := projectCloseoutArgs{ActionSeq: &seq, TaskID: id, RunID: "run-closeout", Items: []AcceptanceItemInput{{Text: "proof", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}}}
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err == nil {
		t.Fatal("worker self-report accepted without independent review")
	}
	var agentReq RouterAgentRequest
	a := &codexVerifierAgent{}
	a.testTurn = func(req RouterAgentRequest) string {
		agentReq = req
		if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); err != nil {
			t.Errorf("read evidence: %v", err)
		}
		return `{"verdict":"pass","findings":["result.txt confirms implementation"],"missing":[]}`
	}
	f.svc.SetRouterAgent(a)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	baseline, err := CaptureProjectDeliveryBaseline(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	selection := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	if err := f.svc.StartProjectDeliveryReview(ctx, f.store.root.ID, id, "run-closeout", "review-action", selection, baseline); err != nil {
		t.Fatal(err)
	}
	var review ProjectDeliveryReview
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		review, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.store.root.ID, id, "run-closeout")
		if err != nil {
			t.Fatal(err)
		}
		if review.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if review.Status != "passed" {
		t.Fatalf("review: %+v", review)
	}
	if err := f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM router_events WHERE task_id=? AND kind=? AND instance_key=?`, id, RouterEventWorkerRequest, RouterEventWorkerRequestInstanceKey("project-review:review-action")).Scan(&events); err != nil || events != 1 {
		t.Fatalf("durable result event count=%d err=%v", events, err)
	}
	if err := f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	if err := f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM router_events WHERE task_id=? AND kind=? AND instance_key=?`, id, RouterEventWorkerRequest, RouterEventWorkerRequestInstanceKey("project-review:review-action")).Scan(&events); err != nil || events != 1 {
		t.Fatalf("duplicate result events=%d err=%v", events, err)
	}
	if !agentReq.ReadOnly || agentReq.Agent != "codex" || agentReq.Model != "test-luna" || len(agentReq.Tools) != 1 || agentReq.Tools[0].Name != "router_read_file" || !agentReq.ToolPolicy.DenyByDefault {
		t.Fatalf("review request: %+v", agentReq)
	}
	if err := f.svc.StartProjectDeliveryReview(ctx, f.store.root.ID, id, "run-closeout", "review-action", selection, baseline); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err == nil {
		t.Fatal("dirty workspace accepted")
	}
	git("add", "result.txt")
	git("commit", "-m", "change")
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err == nil {
		t.Fatal("changed commit accepted")
	}
	git("reset", "--hard", "HEAD~1")
	// A model claiming pass without reading a file cannot create a receipt.
	noRead := &codexVerifierAgent{testTurn: func(RouterAgentRequest) string { return `{"verdict":"pass","findings":["looks good"],"missing":[]}` }}
	f.svc.SetRouterAgent(noRead)
	if err := f.svc.StartProjectDeliveryReview(ctx, f.store.root.ID, id, "run-closeout", "review-no-read", selection, baseline); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		review, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.store.root.ID, id, "run-closeout")
		if err != nil {
			t.Fatal(err)
		}
		if review.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if review.Status != "failed" {
		t.Fatalf("unsubstantiated review accepted: %+v", review)
	}
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err == nil {
		t.Fatal("failed review accepted")
	}

}

func TestProjectDeliveryReviewRecoveryIsUnknown(t *testing.T) {
	ctx := context.Background()
	f := newLCCloseout(t)
	f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
	if err := projectReviewSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES(?,?,?,'running',?,'{}',1,'',?)`, "lost-action", f.tasks["task-a"], "run-closeout", `{"Agent":"codex","Model":"luna"}`, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(RouterAgentRequest) string { calls++; return `{}` }})
	status, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.store.root.ID, f.tasks["task-a"], "run-closeout")
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "unknown" || calls != 0 {
		t.Fatalf("lost turn status=%+v calls=%d", status, calls)
	}
	if err = f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM router_events WHERE task_id=? AND kind=?`, f.tasks["task-a"], RouterEventWorkerRequest).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unknown notification count=%d err=%v", count, err)
	}
}
