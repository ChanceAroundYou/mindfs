package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectReplaceStaleAcceptance(t *testing.T) {
	for _, size := range []int{9, 32, 64} {
		t.Run(fmt.Sprint(size), func(t *testing.T) { checkReplaceAcceptance(t, size) })
	}
}
func checkReplaceAcceptance(t *testing.T, size int) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	var files []string
	for i := 0; i < size; i++ {
		files = append(files, fmt.Sprintf("part%d.txt", i))
	}
	raw, _ := json.Marshal(files)
	baseline := ProjectDeliveryBaseline{DeliveryFiles: string(raw), Scope: string(raw), Git: true}
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	items, err := projectCompletionItems(ctx, f.store, task, nil, baseline, "passed")
	must(t, err, "infer")
	_, err = f.store.ReplaceAcceptanceItems(ctx, id, f.runID, items[:1])
	must(t, err, "legacy acceptance")
	inserted, err := f.store.insertAcceptanceItemsIfEmpty(ctx, id, f.runID, items)
	must(t, err, "insert")
	zero := 0
	err = normalizeProjectCloseout("record_acceptance", &projectCloseoutArgs{TaskID: id, RunID: f.runID, Items: items, ActionSeq: &zero})
	_, dbErr := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, items)
	if inserted || err != nil || dbErr != nil {
		t.Fatalf("inserted=%t, manual=%v, store=%v", inserted, err, dbErr)
	}
	if size == 64 {
		if _, err = f.store.ReplaceAcceptanceItems(ctx, id, f.runID, append(items, items[0])); err == nil {
			t.Fatal("accepted over-limit list")
		}
	}
}

func TestProjectDirectReplyIndependentOfGit(t *testing.T) {
	ctx := t.Context()
	f := newLCDialogActionFixture(t, "proj_direct", nil)
	id := f.tasks["task-a"]
	dir := f.store.root.RootPath
	acts := NewActivityStore(f.store.db)
	for _, a := range []TaskActivity{{ID: "user-a", Type: ActivityTypeUserMessage, Body: "analysis"}, {ID: "reply-a", Type: ActivityTypeAgentReply, Body: "written", Status: ActivityStatusCompleted, ReplyToID: "user-a"}} {
		a.TaskID = id
		a.RootID = f.rootID
		must(t, acts.Insert(ctx, &a), "activity")
	}
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	git := func(args ...string) {
		b, e := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if e != nil {
			t.Fatalf("%s %v", b, e)
		}
	}
	git("init")
	git("add", "-A")
	git("-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "--allow-empty", "-m", "init")
	check := func() error {
		_, e := projectExtraStamp(ctx, f.svc, f.store, "review", task, nil, projectCloseoutArgs{DirectReply: true, Reviewer: &RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}})
		return e
	}
	must(t, check(), "clean control")
	must(t, os.WriteFile(filepath.Join(dir, "unrelated.txt"), []byte("other work"), 0600), "unrelated")
	if err := check(); err != nil {
		t.Errorf("same direct_reply after unrelated edit: %v", err)
	}
}

func TestProjectReviewUnrelatedRead(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	dir := f.store.root.RootPath
	git := func(args ...string) {
		b, e := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if e != nil {
			t.Fatalf("%s %v", b, e)
		}
	}
	// 严格交付用非文档产物：无关读取不能为它登记验收。
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!result.go\n!.gitignore\n!other.txt\n"), 0600), "ignore")
	must(t, os.WriteFile(filepath.Join(dir, "result.go"), []byte("package main\n"), 0600), "delivery")
	must(t, os.WriteFile(filepath.Join(dir, "other.txt"), []byte("unrelated"), 0600), "other")
	git("init")
	git("add", ".gitignore", "result.go", "other.txt")
	git("-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "init")
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	ask := f.request(t, "review", map[string]any{"reviewer": sel}, true)
	f.svc.mu.Lock()
	agent := f.svc.routerAgent
	f.svc.mu.Unlock()
	f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		if _, e := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"other.txt","max_bytes":1}`)); e != nil {
			t.Error(e)
		}
		return `{"verdict":"pass","findings":["checked other.txt"],"missing":[]}`
	}})
	f.approve(t, ask)
	for deadline := time.Now().Add(12 * time.Second); ; {
		v, e := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
		must(t, e, "review")
		if v.Status != "running" {
			if v.Status != "failed" {
				t.Fatalf("partial read passed: %s", v.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("review timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.svc.SetRouterAgent(agent)
	f.request(t, "record_acceptance", lcEvidence("result.go"), false)
}

func TestProjectOrphanRecoveryWithoutInspect(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	must(t, projectReviewSchema(ctx, f.store), "schema")
	_, e := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES(?,?,?,'running',?,'{}',1,'',?)`, "lost-action", id, f.runID, `{"Agent":"codex","Model":"luna"}`, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano))
	must(t, e, "insert")
	observe := func() (string, int) {
		var status string
		var n int
		must(t, f.store.db.QueryRowContext(ctx, "SELECT status FROM project_delivery_reviews WHERE action_id='lost-action'").Scan(&status), "status")
		must(t, f.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM router_events WHERE task_id=? AND kind=? AND instance_key=?", id, RouterEventWorkerRequest, RouterEventWorkerRequestInstanceKey("project-review:lost-action")).Scan(&n), "notices")
		return status, n
	}
	sweep := func(i int) {
		e := f.svc.sweepTaskWake(ctx, f.store, f.svc.ApprovalUser(), time.Now().UTC().Add(time.Duration(i)*time.Minute), func(context.Context, TaskWakeBatch) (TaskWakeResult, error) {
			var result TaskWakeResult
			return result, nil
		})
		must(t, e, "sweep")
	}
	for i := 0; i < 3; i++ {
		sweep(i)
	}
	s, n := observe()
	t.Logf("after 3 sweeps: status=%s notices=%d", s, n)
	if s != "unknown" || n != 1 {
		t.Errorf("expected unknown and one notice, got %s/%d", s, n)
	}
}

type reviewDeadlineProbe struct {
	codexVerifierAgent
	remaining chan time.Duration
}

func (p *reviewDeadlineProbe) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	deadline, _ := ctx.Deadline()
	p.remaining <- time.Until(deadline)
	return p.codexVerifierAgent.RunRouterTurn(ctx, req)
}

func TestProjectReviewTimeoutAndCoverage(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	id := f.tasks["task-a"]
	dir := f.store.root.RootPath
	must(t, os.WriteFile(filepath.Join(dir, "other.txt"), []byte("not delivered"), 0600), "unrelated")
	for _, args := range [][]string{{"init"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@x.invalid", "commit", "-m", "init"}} {
		must(t, exec.Command("git", append([]string{"-C", dir}, args...)...).Run(), "git")
	}
	probe := &reviewDeadlineProbe{remaining: make(chan time.Duration, 1)}
	probe.testTurn = func(req RouterAgentRequest) string {
		if req.Timeout != completionVerifierIdleTimeout {
			t.Error("changed idle timeout")
		}
		_, e := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"other.txt"}`))
		if e != nil {
			t.Error(e)
		}
		return `{"verdict":"pass","findings":["checked other.txt"],"missing":[]}`
	}
	f.svc.SetRouterAgent(probe)
	base, err := CaptureProjectDeliveryBaseline(ctx, dir)
	must(t, err, "base")
	must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, "review-other", RouterSelection{Agent: "codex", Model: "test-luna"}, base), "review")
	select {
	case left := <-probe.remaining:
		if left <= completionVerifierIdleTimeout {
			t.Errorf("outer deadline %s is only the idle budget", left)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not start")
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		v, e := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
		must(t, e, "review")
		if v.Status != "running" {
			if v.Status != "passed" {
				t.Fatal(v.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("review timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	check := func(name string) error {
		_, _, _, e := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "record_acceptance", projectCloseoutArgs{TaskID: id, RunID: f.runID, Items: []AcceptanceItemInput{{Text: "verified", EvidenceClass: AcceptanceArtifact, EvidenceRef: name}}})
		return e
	}
	must(t, check("other.txt"), "read artifact")
	if check("result.txt") == nil {
		t.Fatal("unread artifact accepted")
	}
}

func TestProjectReviewEvidenceDeadline(t *testing.T) {
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	canceled, stop := context.WithCancel(t.Context())
	stop()
	digest := sha256.Sum256([]byte("original"))
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		readErr error
		content string
		want    string
	}{
		{"expired during baseline check", expired, errors.New("project review: task workspace changed"), "", "project review: rechecking evidence: context deadline exceeded"},
		{"expired with late data", expired, nil, "original", "project review: rechecking evidence: context deadline exceeded"},
		{"canceled", canceled, context.Canceled, "", "project review: rechecking evidence: context canceled"},
		{"read failed", t.Context(), errors.New("unavailable"), "", "review evidence changed"},
		{"different digest", t.Context(), nil, "modified", "review evidence changed"},
		{"unchanged", t.Context(), nil, "original", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectReviewEvidenceFailure(tc.ctx, tc.content, tc.readErr, digest); got != tc.want {
				t.Fatalf("failure = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProjectReviewOutputShape(t *testing.T) {
	for _, tc := range []struct{ raw, shape string }{
		{"", "empty"}, {" \n\t", "empty"}, {"{}", "object"},
		{`{"field":"}{"}`, "object"}, {"{}\n{}", "multiple_objects"},
		{"{} {} extra", "invalid"}, {"prefix {}", "invalid"}, {"{} {", "invalid"},
		{"[]", "non_object"}, {"null", "non_object"}, {"{} []", "non_object"},
		{"{\"x\":\"\xff\"}", "invalid"},
	} {
		if got := reviewOutputShape(tc.raw); got != tc.shape {
			t.Errorf("shape=%s, want %s", got, tc.shape)
		}
		if _, err := parseProjectReviewOutput(tc.raw); err == nil {
			t.Error("diagnostic fixture must not pass review")
		}
	}
}
