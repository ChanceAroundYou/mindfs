package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectReviewReport(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	_, err := f.store.db.ExecContext(ctx, "UPDATE tasks SET task_number=316 WHERE id=?", id)
	must(t, err, "number")
	card, err := readAcceptanceTask(ctx, f.store, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	post := func(key, answer string) string {
		t.Helper()
		f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: answer}, nil
		}
		in := lcDeltaUser("请汇报 #316，不转发问题正文", key, "", "project-main")
		in.RootID, in.Ref, in.Source = f.rootID, f.ref, "workspace"
		msg, _, err := f.svc.PostProjectDialogMessage(ctx, in)
		must(t, err, "post")
		f.serveProjectDialog(t, msg)
		return msg.ID
	}
	for _, v := range []struct{ key, body string }{{"user-only", "已汇报"}, {"multi", "#316、#318 一起处理"}, {"wrong", "#3160 完成"}, {"truncated", "#316 " + strings.Repeat("字", 2049)}} {
		if _, err := readReviewReport(ctx, f.store, card, run, post(v.key, v.body)); err == nil {
			t.Fatal(v.key)
		}
	}
	msgID := post("valid", "#316 技术结论已收敛，待正式验收。")
	got, err := readReviewReport(ctx, f.store, card, run, msgID)
	must(t, err, "read report")
	if !strings.Contains(got.Body, "技术结论") || got.ReplyID != "answer:"+msgID {
		t.Fatalf("wrong report %+v", got)
	}
	tieredGitDocs(t, f.store.root.RootPath)
	tieredGitCommit(t, f.store.root.RootPath, "notes.md", "delivery")
	selection := RouterSelection{Agent: "codex", Model: "test", Effort: "high"}
	f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
	a := projectCloseoutArgs{TaskID: id, RunID: run.ID, Reviewer: &selection, ReportMessageID: msgID}
	stamp, err := projectExtraStamp(ctx, f.svc, f.store, "review", card, run, a)
	must(t, err, "snapshot")
	var expected struct{ Baseline ProjectDeliveryBaseline }
	must(t, json.Unmarshal([]byte(stamp), &expected), "decode")
	base := expected.Baseline
	if base.ReportDigest != projectIntakeDigest(got) {
		t.Fatal("report not bound to approval")
	}
	f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
		if !strings.Contains(req.Prompt, "技术结论") || strings.Contains(req.Prompt, "不转发问题正文") {
			t.Error("wrong report content")
		}
		if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"notes.md"}`)); err != nil {
			t.Error(err)
		}
		return `{"verdict":"pass","findings":["notes.md: delivery"],"missing":[],"evidence_missing":[]}`
	}})
	must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, run.ID, "report-test", selection, base), "start")
	deadline := time.Now().Add(8 * time.Second)
	for {
		r, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, run.ID)
		must(t, err, "review")
		if r.Status == "passed" {
			break
		}
		if r.Status != "running" || time.Now().After(deadline) {
			t.Fatalf("%s %s", r.Status, r.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	bound, err := bindReviewFence(ctx, f.store, projectCloseoutProposal{Kind: "complete_task", Args: a})
	must(t, err, "bind pass")
	_, err = f.store.db.Exec("UPDATE project_dialog_messages SET source='task_wake' WHERE id=?", msgID)
	must(t, err, "invalidate source")
	tx, err := f.store.db.BeginTx(ctx, nil)
	must(t, err, "start")
	err = checkReviewFence(bound, tx, id)
	tx.Rollback()
	if err == nil {
		t.Fatal("final write accepted stale report")
	}
	if err := verifyProjectReviewInputs(ctx, f.store, card, run, base); err == nil {
		t.Fatal("stale report accepted")
	}
}
