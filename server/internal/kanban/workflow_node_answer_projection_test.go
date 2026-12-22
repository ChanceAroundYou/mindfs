package kanban

import (
	"context"
	"errors"
	"testing"
)

// 等待闸门曾把两个证据混成一个：只认投影。投影会落后一行（#59），于是「节点真的
// 在等人、投影还写着 pending」被读成没人在等，Router 答复不了它。行才是「现在停
// 没停」的事实；投影只保留否决票 —— 被新留言取代的 Run 会把投影冻成 cancelled 而
// 不动行（markRunflowSuperseded），只有投影能挡住旧 Run 复活。
func TestAnswerWaitingNodeReadsTheRowNotTheProjection(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, run := answerHarness(t, "run-answer-stale-projection")
	orig, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if orig.Status != RunflowNodePending {
		t.Fatalf("original status = %q, want waiting_user", orig.Status)
	}
	if current, err := store.RunflowByID(ctx, run.ID); err != nil || current.NodeStates["build"] != orig.Status {
		t.Fatalf("fact mismatch: %v %v", current, err)
	}

	answered, created, err := svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "选 A", "act-stale")
	if err != nil {
		t.Fatalf("AnswerWaitingWorkflowNode: %v: the projection is stale, the row is waiting", err)
	}
	if !created || answered.ID != orig.ID || answered.ExecutionGen != orig.ExecutionGen+1 {
		t.Fatalf("answered = %s created=%v, want in-place answer", answered.ID, created)
	}
}

// 否决票不能被行优先吃掉：被取代的 Run 里行还停在 waiting_user。
func TestAnswerWaitingNodeStillRejectsSupersededRun(t *testing.T) {
	ctx := context.Background()
	svc, _, store, task, run := answerHarness(t, "run-answer-superseded")
	orig, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE runflow_nodes SET status=? WHERE run_id=? AND node_id=?`, RunflowNodeCancelled, run.ID, "build"); err != nil {
		t.Fatal(err)
	}

	_, _, err = svc.AnswerWaitingWorkflowNode(ctx, task.RootID, task.ID, orig.ID, "选 A", "act-superseded")
	if !errors.Is(err, ErrWorkflowNodeAnswerNotActionable) {
		t.Fatalf("err = %v, want ErrWorkflowNodeAnswerNotActionable: a superseded run must stay unanswerable", err)
	}
}
