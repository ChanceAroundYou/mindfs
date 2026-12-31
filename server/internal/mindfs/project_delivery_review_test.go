package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	file := filepath.Join(dir, "result.go")
	if err := os.WriteFile(file, []byte("implementation"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "result.go")
	if !worktree {
		must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!result.go\n!.gitignore\n"), 0600), "ignore local state")
		git("add", ".gitignore")
	}
	git("commit", "-m", "delivery")
	if worktree {
		if err := f.store.setWorktreeRefs(ctx, id, f.store.root.ID, dir, true); err != nil {
			t.Fatal(err)
		}
	}
	const goal = "只同步三份文档，不负责验收其他任务"
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?, 'task_created', ?, ?)`, "split-origin", id, `{"input":"验收其他任务并同步三份文档","project_split":{"message_id":"msg","sequence":1,"goal":"`+goal+`"}}`, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	seq := 0
	args := projectCloseoutArgs{ActionSeq: &seq, TaskID: id, RunID: "run-closeout", Items: []AcceptanceItemInput{{Text: "proof", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.go"}}}
	if _, _, _, err := checkProjectCloseout(ctx, f.svc, f.store, f.store.root.ID, "record_acceptance", args); err == nil {
		t.Fatal("worker self-report accepted without independent review")
	}
	var agentReq RouterAgentRequest
	a := &codexVerifierAgent{}
	a.testTurn = func(req RouterAgentRequest) string {
		agentReq = req
		if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.go"}`)); err != nil {
			t.Errorf("read evidence: %v", err)
		}
		return `{"verdict":"pass","findings":["result.go confirms implementation"],"missing":[]}`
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
	if !strings.Contains(agentReq.Prompt, goal) || !strings.Contains(agentReq.Prompt, "验收其他任务并同步三份文档") || !strings.Contains(agentReq.Prompt, "本卡") {
		t.Fatalf("split scope missing from review prompt: %s", agentReq.Prompt)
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
	git("add", "result.go")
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
	if status.Status != "running" || calls != 0 {
		t.Fatalf("fresh remote receipt=%s calls=%d", status.Status, calls)
	}
	must(t, f.svc.flushProjectDeliveryReviewNotifications(ctx, f.store), "fresh sweep")
	_, err = f.store.db.ExecContext(ctx, "UPDATE project_delivery_reviews SET updated_at=? WHERE action_id='lost-action' AND status='running'", time.Now().Add(-completionVerifierStaleAfter-time.Minute).UTC().Format(time.RFC3339Nano))
	must(t, err, "age receipt")
	status, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, f.tasks["task-a"], f.runID)
	must(t, err, "stale status")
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

// Exercise the persisted verdict after a real tool read, so lack of evidence
// cannot hide a parser that accepts malformed output.
func TestProjectReviewOutput(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id, dir := t.Context(), f.tasks["task-a"], f.store.root.RootPath
	for _, args := range [][]string{{"init"}, {"add", "result.txt"}, {"-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "init"}} {
		must(t, exec.Command("git", append([]string{"-C", dir}, args...)...).Run(), "git")
	}
	base, err := CaptureProjectDeliveryBaseline(ctx, dir)
	must(t, err, "baseline")
	sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	const good = `{"verdict":"pass","findings":["result.txt verified"],"missing":[]}`
	for _, tc := range []struct{ name, raw, wantError, findings string }{
		{"strings", good, "", "result.txt verified"},
		{"object item", `{"verdict":"pass","findings":[{"path":"result.txt","evidence":"ok"}],"missing":[]}`, "findings must be a string array", ""},
		{"object", `{"verdict":"pass","findings":{"path":"result.txt"},"missing":[]}`, "findings must be a string array", ""},
		{"scalar", `{"verdict":"pass","findings":"ok","missing":[]}`, "findings must be a string array", ""},
		{"mixed", `{"verdict":"pass","findings":["ok",{}],"missing":[]}`, "findings must be a string array", ""},
		{"null item", `{"verdict":"pass","findings":["ok",null],"missing":[]}`, "findings", ""},
		{"blank", `{"verdict":"pass","findings":[" "],"missing":[]}`, "findings", ""},
		{"empty", `{"verdict":"pass","findings":[],"missing":[]}`, "findings", ""},
		{"absent", `{"verdict":"pass","findings":["ok"]}`, "missing", ""},
		{"null", `{"verdict":"pass","findings":["ok"],"missing":null}`, "missing", ""},
		{"wrong gaps", `{"verdict":"pass","findings":["ok"],"missing":[{}]}`, "missing", ""},
		{"gaps", `{"verdict":"pass","findings":["ok"],"missing":["dep"]}`, "missing", "ok|dep"},
		{"fail", `{"verdict":"fail","findings":[],"missing":["dep"]}`, "did not pass", "dep"},
		{"uncertain", `{"verdict":"uncertain","findings":["unclear"],"missing":[]}`, "did not pass", "unclear"},
		{"unknown", `{"verdict":"maybe","findings":["ok"],"missing":[]}`, "verdict", ""},
		{"duplicate", `{"verdict":"fail","verdict":"pass","findings":["ok"],"missing":[]}`, "field", ""},
		{"extra", `{"verdict":"pass","findings":["ok"],"missing":[],"error":"bad"}`, "field", ""},
		{"duplicate gaps", `{"verdict":"pass","findings":["ok"],"missing":["dep"],"missing":[]}`, "field", ""},
		{"omitted findings", `{"verdict":"pass","missing":[]}`, "findings", ""},
		{"second object", good + good, "JSON", ""},
		{"trailing", good + " extra", "JSON", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
				if tc.raw == good && !strings.Contains(req.DeveloperInstructions, "字符串数组") {
					t.Error("missing output contract")
				}
				if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); err != nil {
					t.Error(err)
				}
				return tc.raw
			}})
			action := "output-" + tc.name
			must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, action, sel, base), "start")
			for until := time.Now().Add(10 * time.Second); ; {
				v, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, err, "status")
				if v.Status != "running" || time.Now().After(until) {
					want := "failed"
					if tc.wantError == "" {
						want = "passed"
					}
					if v.ActionID != action || v.Status != want || !strings.Contains(v.Error, tc.wantError) || strings.Join(v.Findings, "|") != tc.findings {
						t.Fatalf("status=%s error=%q findings=%q", v.Status, v.Error, v.Findings)
					}
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestProjectReviewSplitGoalBinding(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?, 'task_created', ?, ?)`, "goal-binding", id, `{"input":"全局要求","project_split":{"message_id":"m","sequence":1,"goal":"只核对文档"}}`, time.Now().UTC().Format(time.RFC3339Nano))
	must(t, err, "origin")
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	before, err := projectReviewInputs(ctx, f.store, task, run)
	must(t, err, "inputs")
	_, err = f.store.db.ExecContext(ctx, `UPDATE task_events SET payload_json=json_set(payload_json,'$.project_split.goal','只收集证据') WHERE id='goal-binding'`)
	must(t, err, "change goal")
	after, err := projectReviewInputs(ctx, f.store, task, run)
	must(t, err, "inputs")
	if before == after {
		t.Fatal("review input digest ignored split goal")
	}
}
