package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

type defectSchemaAgent struct {
	codexVerifierAgent
	test func(context.Context, RouterAgentRequest) string
}

func (a *defectSchemaAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	return RouterAgentResult{SessionKey: req.SessionKey, FinalText: a.test(ctx, req)}, nil
}

func TestProjectReviewDefectEvidenceIdentity(t *testing.T) {
	base := ProjectDeliveryBaseline{Git: true, Inputs: "version", Scope: `["a.txt"]`}
	output := `{"path":"a.txt","content":"result = 0\n","offset":0,"next_offset":11,"size":11,"redacted":false}`
	receipt := `{"verdict":"fail","findings":["wrong"],"missing":[],"evidence_missing":[],"defect":{"requirement":"result must be 1","path":"a.txt","actual":"result = 0","reason":"wrong value"}}`
	if _, err := parseProjectReviewOutput(receipt); !errors.Is(err, errProjectReviewRejected) {
		t.Fatal(err)
	}
	origin := projectReviewOrigin{Input: "result must be 1"}
	first := verifiedProjectReviewDefect(receipt, origin, "", base, []string{output})
	if first == nil {
		t.Fatal("valid counterexample rejected")
	}
	alternate := strings.Replace(receipt, "wrong value", "different explanation", 1)
	second := verifiedProjectReviewDefect(alternate, origin, "继续", base, []string{output})
	if second == nil || second.Identity != first.Identity {
		t.Fatal("wording changed identity")
	}
	for _, bad := range []string{
		strings.Replace(receipt, `"verdict":"fail"`, `"verdict":"uncertain"`, 1),
		strings.Replace(receipt, `result must be 1`, `invented requirement`, 1),
		strings.Replace(receipt, `result = 0`, `result`, 1),
		strings.Replace(receipt, `a.txt`, `other.txt`, 1),
	} {
		if verifiedProjectReviewDefect(bad, origin, "", base, []string{output}) != nil {
			t.Fatalf("invalid evidence: %s", bad)
		}
	}
	for _, verdict := range []string{"pass", "uncertain"} {
		invalid := strings.Replace(receipt, `"verdict":"fail"`, `"verdict":"`+verdict+`"`, 1)
		if _, err := parseProjectReviewOutput(invalid); err == nil || errors.Is(err, errProjectReviewRejected) {
			t.Fatalf("%s with defect accepted", verdict)
		}
	}
	for _, verdict := range []string{"fail", "uncertain"} {
		plain := `{"verdict":"` + verdict + `","findings":[],"missing":["unverified"],"evidence_missing":[],"defect":null}`
		if _, err := parseProjectReviewOutput(plain); !errors.Is(err, errProjectReviewRejected) {
			t.Fatalf("%s rejection: %v", verdict, err)
		}
	}
	duplicate := strings.Replace(receipt, `"reason":"wrong value"`, `"reason":"wrong value","reason":"other"`, 1)
	if _, err := parseProjectReviewOutput(duplicate); err == nil || errors.Is(err, errProjectReviewRejected) {
		t.Fatal("duplicate defect field accepted")
	}
}

func TestProjectReviewDefectEvidenceAcrossPages(t *testing.T) {
	base := ProjectDeliveryBaseline{Git: true, Inputs: "version", Scope: `["a.txt"]`}
	origin := projectReviewOrigin{Input: "要求输出中文结果"}
	receipt := `{"verdict":"fail","findings":["wrong"],"missing":[],"evidence_missing":[],"defect":{"requirement":"要求输出中文结果","path":"a.txt","actual":"结果 = 错误","reason":"wrong"}}`
	page := func(content string, offset, next, size int, redacted bool) string {
		b, _ := json.Marshal(map[string]any{"path": "a.txt", "content": content, "offset": offset, "next_offset": next, "size": size, "redacted": redacted})
		return string(b)
	}
	whole := "前缀\n结果 = 错误\n尾部"
	cut := strings.Index(whole, "错误") + len("错")
	first, second := whole[:cut], whole[cut:]
	if d := verifiedProjectReviewDefect(receipt, origin, "", base, []string{
		page(first, 0, len(first), len(whole), false),
		page(second, len(first), len(whole), len(whole), false),
	}); d == nil {
		t.Fatal("complete line crossing pages rejected")
	}
	crlf := "前缀\r\n结果 = 错误\r\n尾部"
	if d := verifiedProjectReviewDefect(receipt, origin, "", base, []string{
		page(crlf, 0, len(crlf), len(crlf), false),
		`{"path":"b.txt","content":"unrelated","offset":0,"next_offset":10,"size":10,"redacted":false}`,
	}); d == nil {
		t.Fatal("CRLF line or unrelated file rejected")
	}
	for name, outputs := range map[string][]string{
		"gap":            {page(first, 0, len(first), len(whole), false), page(second, len(first)+1, len(whole), len(whole), false)},
		"different size": {page(first, 0, len(first), len(whole), false), page(second, len(first), len(whole), len(whole)+1, false)},
		"redacted":       {page(first, 0, len(first), len(whole), false), page(second, len(first), len(whole), len(whole), true)},
		"partial file":   {page(first, 0, len(first), len(whole), false)},
	} {
		t.Run(name, func(t *testing.T) {
			if verifiedProjectReviewDefect(receipt, origin, "", base, outputs) != nil {
				t.Fatal("incomplete or untrusted pages accepted")
			}
		})
	}
}

func TestProjectReviewDefectRealReviewAndFence(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "defect-task", "defect-run", agentGraph("worker"))
	git := func(args ...string) {
		t.Helper()
		if b, e := exec.Command("git", append([]string{"-C", root.RootPath}, args...)...).CombinedOutput(); e != nil {
			t.Fatalf("git: %s %v", b, e)
		}
	}
	git("init")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root.RootPath, "a.txt"), []byte("result = 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-m", "delivery")
	_, err := store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES('origin',?,'task_created','{"input":"result must be 1"}',?)`, run.TaskID, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	row := startWorkflowAgentNode(t, store, run.ID, "worker", "session")
	if err := store.FinishRunflowNode(ctx, row, RunflowNodeSuccess, map[string]any{"summary": "done"}, time.Now(), WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	row, err = store.RunflowNodeByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	base, err := CaptureScopedProjectDeliveryBaseline(ctx, root.RootPath, []string{"a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	base.DeliveryFiles = `["a.txt"]`
	base.Inputs, err = projectReviewInputs(ctx, store, task, run)
	if err != nil {
		t.Fatal(err)
	}
	svc.SetRouterAgent(&defectSchemaAgent{test: func(reviewCtx context.Context, req RouterAgentRequest) string {
		var schema struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(agenttypes.RouterOutputSchemaFromContext(reviewCtx), &schema); err != nil {
			t.Errorf("invalid model output schema: %v", err)
		}
		required := false
		for _, field := range schema.Required {
			if field == "defect" {
				required = true
			}
		}
		if !required {
			t.Error("strict schema does not require defect")
		}
		var field struct {
			AnyOf []json.RawMessage `json:"anyOf"`
		}
		if err := json.Unmarshal(schema.Properties["defect"], &field); err != nil || len(field.AnyOf) != 2 {
			t.Errorf("defect must allow object and null: %v", err)
		}

		// Exercise the production revalidation loop with a split counterexample.
		for _, args := range []string{`{"path":"a.txt","max_bytes":5}`, `{"path":"a.txt","offset":5}`} {
			if _, e := req.Tools[0].Handler(ctx, json.RawMessage(args)); e != nil {
				t.Error(e)
			}
		}
		return `{"verdict":"fail","findings":["wrong value"],"missing":[],"evidence_missing":[],"defect":{"requirement":"result must be 1","path":"a.txt","actual":"result = 0","reason":"expected 1"}}`
	}})
	if err = svc.StartProjectDeliveryReview(ctx, root.ID, run.TaskID, run.ID, "defect-review", RouterSelection{Agent: "codex", Model: "test"}, base); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		review, e := svc.ProjectDeliveryReviewStatus(ctx, root.ID, run.TaskID, run.ID)
		if e != nil {
			t.Fatal(e)
		}
		if review.Status != "running" {
			if review.Status != "failed" || review.Error != "review did not pass" {
				t.Fatalf("review: %+v", review)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("review timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	src := projectRepairSource{Kind: "review_defect", ID: "defect-review"}
	if !projectReviewDefectAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("verified defect unavailable")
	}
	verified, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &src)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, NodeID: "worker", RunflowNodeID: row.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "failure:old", "source_kind": "failure", "project_repair_anchor": projectRepairLineAnchor("a.txt", "result = 0"), "category": "defect"}, CreatedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if projectReviewDefectAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("review source exposed after same failure fact")
	}
	if err = preflightProjectRepairFact(verified, store, run, row, &src); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("failure to review duplicate: %v", err)
	}
	if _, err = store.db.ExecContext(ctx, `DELETE FROM runflow_events WHERE run_id=? AND seq=?`, run.ID, prior.Seq); err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE tasks SET name=? WHERE id=?`, "changed requirement", task.ID); err != nil {
		t.Fatal(err)
	}
	if err = preflightProjectRepairFact(verified, store, run, row, &src); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("changed inputs accepted inside transaction: %v", err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE tasks SET name=? WHERE id=?`, task.Name, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE task_events SET payload_json=? WHERE id='origin'`, `{"input":"different request"}`); err != nil {
		t.Fatal(err)
	}
	if err = preflightProjectRepairFact(verified, store, run, row, &src); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("changed original requirement accepted: %v", err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE task_events SET payload_json=? WHERE id='origin'`, `{"input":"result must be 1"}`); err != nil {
		t.Fatal(err)
	}
	// Reopen clears the row after comparing its old snapshot and before the guard.
	checkTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = checkTx.ExecContext(ctx, `UPDATE runflow_nodes SET status=?, output_json='{}', execution_gen=execution_gen+1 WHERE id=?`, RunflowNodePending, row.ID); err != nil {
		t.Fatal(err)
	}
	checkCtx := context.WithValue(verified, projectRepairSourceKey{}, src)
	if err = guardProjectRepairFactTx(checkCtx, checkTx, run, row, time.Now().UTC()); err != nil {
		t.Fatalf("transaction-verified old node: %v", err)
	}
	if err = checkTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	verified = context.WithValue(verified, projectRepairSourceKey{}, src)
	if err = guardProjectRepairFactTx(verified, tx, run, row, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if projectReviewDefectAvailable(ctx, svc, store, task, run, src) {
		t.Fatal("consumed defect available")
	}
	secondAt := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) SELECT 'defect-review-next',task_id,run_id,'failed',selection_json,baseline_json,run_revision,graph_hash,? FROM project_delivery_reviews WHERE action_id='defect-review'`, secondAt); err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `INSERT INTO project_review_defects(action_id,task_id,run_id,defect_json,created_at) SELECT 'defect-review-next',task_id,run_id,defect_json,? FROM project_review_defects WHERE action_id='defect-review'`, secondAt); err != nil {
		t.Fatal(err)
	}
	second := projectRepairSource{Kind: "review_defect", ID: "defect-review-next"}
	if projectReviewDefectAvailable(ctx, svc, store, task, run, second) {
		t.Fatal("same fact under a new review id was accepted")
	}
	secondVerified, err := withVerifiedReviewMissing(ctx, svc, store, task, run, &second)
	if err != nil {
		t.Fatal(err)
	}
	if err = preflightProjectRepairFact(secondVerified, store, run, row, &second); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("duplicate transaction: %v", err)
	}

	for _, verdict := range []string{"fail", "uncertain", "tool-fault"} {
		svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
			if verdict == "tool-fault" {
				if _, e := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"other.txt"}`)); e == nil {
					t.Error("expected tool error")
				}
			}
			if _, e := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"a.txt"}`)); e != nil {
				t.Error(e)
			}
			if verdict == "tool-fault" {
				return `{"verdict":"fail","findings":["wrong"],"missing":[],"evidence_missing":[],"defect":{"requirement":"result must be 1","path":"a.txt","actual":"result = 0","reason":"expected 1"}}`
			}
			return `{"verdict":"` + verdict + `","findings":[],"missing":["unverified"],"evidence_missing":[],"defect":null}`
		}})
		action := "plain-" + verdict
		if err = svc.StartProjectDeliveryReview(ctx, root.ID, run.TaskID, run.ID, action, RouterSelection{Agent: "codex", Model: "test"}, base); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			r, e := svc.ProjectDeliveryReviewStatus(ctx, root.ID, run.TaskID, run.ID)
			if e != nil {
				t.Fatal(e)
			}
			if r.ActionID == action && r.Status != "running" {
				if r.Status != "failed" {
					t.Fatalf("%s became %s", verdict, r.Status)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("review timeout")
			}
			time.Sleep(10 * time.Millisecond)
		}
		var count int
		if e := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_review_defects WHERE action_id=?`, action).Scan(&count); e != nil || count != 0 {
			t.Fatalf("%s persisted defect after fault or no counterexample: %d %v", verdict, count, e)
		}
		source := projectRepairSource{Kind: "review_defect", ID: action}
		if projectReviewDefectAvailable(ctx, svc, store, task, run, source) {
			t.Fatalf("%s without counterexample available", verdict)
		}
	}
	if err = os.WriteFile(filepath.Join(root.RootPath, "a.txt"), []byte("result = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = withVerifiedReviewMissing(ctx, svc, store, task, run, &src); err == nil {
		t.Fatal("changed delivery accepted")
	}
}
