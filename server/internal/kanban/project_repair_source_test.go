package kanban

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestProjectPureEvidenceMissing(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{`{"verdict":"uncertain","findings":[],"missing":["logs"],"evidence_missing":["logs"]}`, []string{"logs"}},
		{`{"verdict":"uncertain","findings":["actual defect"],"missing":["logs"],"evidence_missing":["logs"]}`, nil},
		{`{"verdict":"fail","findings":[],"missing":["broken"],"evidence_missing":["broken"]}`, nil},
		{`{"verdict":"uncertain","findings":[],"missing":["logs","broken"],"evidence_missing":["logs"]}`, nil},
		{`{"verdict":"uncertain","findings":[],"missing":["logs"]}`, nil},
	} {
		if got := projectPureEvidenceMissing(tc.raw); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v", tc.raw, got)
		}
	}
}

func TestProjectMessageNamesOnlyTaskNumber(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"请处理 #31", true}, {"#31 和 #31", true}, {"#318", false}, {"#31 和 #318", false}, {"#031", false}, {"闲聊", false},
	} {
		if got := projectMessageNamesOnlyTaskNumber(tc.body, 31); got != tc.want {
			t.Errorf("%q: %v", tc.body, got)
		}
	}
}

func TestProjectMessageNamesOnlyTask(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"处理 task_ab12", true}, {"处理 task_ab12 #31", true},
		{"处理 task_ab123", false}, {"处理 xtask_ab12", false},
		{"处理 task_ab12 和 task_abc", false}, {"处理 task_ab12 和 #318", false},
		{"处理 #31", true}, {"处理 #318", false}, {"闲聊", false},
	} {
		if got := projectMessageNamesOnlyTask(tc.body, "task_ab12", 31); got != tc.want {
			t.Errorf("%q: %v", tc.body, got)
		}
	}
}

func TestProjectReviewMissingSourceReceiptAndLatest(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "missing-source-task", "missing-source-run", agentGraph("a", "b"))
	if err := projectReviewSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES('review',?,?,'failed','{}','{}',?,?,?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_review_evidence_missing VALUES('review',?,?,?,?)`, run.TaskID, run.ID, `["logs"]`, now)
	if err != nil {
		t.Fatal(err)
	}
	src := projectRepairSource{Kind: "review_missing", ID: "review"}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, _, err = projectReviewMissingSourceTx(ctx, tx, run, src); !errors.Is(err, ErrProjectActionSubmitInvalid) {
		t.Fatalf("unverified baseline: %v", err)
	}
	verified := context.WithValue(ctx, verifiedReviewMissingKey{}, "review:"+projectPayloadHash("{}"))
	if content, _, err := projectReviewMissingSourceTx(verified, tx, run, src); err != nil || content != `["logs"]` {
		t.Fatalf("verified source: %q %v", content, err)
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: run.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": "review_missing:" + projectPayloadHash(`["logs"]`), "category": "evidence_missing"}, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = projectReviewMissingSourceTx(verified, tx, run, src); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("replay: %v", err)
	}
	secondAt := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES('review-next',?,?,'failed','{}','{}',?,?,?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, secondAt); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_review_evidence_missing VALUES('review-next',?,?,?,?)`, run.TaskID, run.ID, `["logs","checks"]`, secondAt); err != nil {
		t.Fatal(err)
	}
	second := projectRepairSource{Kind: "review_missing", ID: "review-next"}
	verifiedSecond := context.WithValue(ctx, verifiedReviewMissingKey{}, "review-next:"+projectPayloadHash("{}"))
	if content, _, err := projectReviewMissingSourceTx(verifiedSecond, tx, run, second); err != nil || content != `["logs","checks"]` {
		t.Fatalf("different evidence gap after a supplement: %q %v", content, err)
	}
}

func TestProjectWorkspaceNumberMessageExplicitOnly(t *testing.T) {
	ctx := context.Background()
	store, _, run, root := newWorkflowCommentFixture(t, "number-source-task", "number-source-run", agentGraph("worker"))
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET task_number=31 WHERE id=?`, run.TaskID); err != nil {
		t.Fatal(err)
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_contexts(project_id,context_key,owner_id,node_id,root_id,root_instance,revision,task_id,session_key,created_at,updated_at) VALUES(?,?,?,?,?,?,1,?,?,?,?)`, "p", ProjectTaskContextKey(run.TaskID), "owner", "node", root.ID, "instance", run.TaskID, "session", now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_dialog_messages(id,root_id,project_id,context_key,owner_id,seq,reply_id,body,origin,created_at,source,timeline) VALUES(?,?,?,?,?,1,?,?,?,?,?,?)`, "msg", root.ID, "p", ProjectMainContextKey, "owner", "reply", "请处理 #31", ProjectDialogOriginUser, now, "workspace", "project-main")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, _, err = projectUserMessageTx(ctx, tx, run.TaskID, "msg"); err != nil {
		t.Fatalf("explicit number: %v", err)
	}
	if _, _, err = projectUserMessageTx(ctx, tx, run.TaskID, ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("implicit restart: %v", err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE project_dialog_messages SET body='处理 #318' WHERE id='msg'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err = projectUserMessageTx(ctx, tx, run.TaskID, "msg"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("sibling: %v", err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE project_dialog_messages SET body=? WHERE id='msg'`, "处理 "+run.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = projectUserMessageTx(ctx, tx, run.TaskID, "msg"); err != nil {
		t.Fatalf("full ID: %v", err)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE project_dialog_messages SET body=? WHERE id='msg'`, "处理 "+run.TaskID+"-other"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = projectUserMessageTx(ctx, tx, run.TaskID, "msg"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("ID substring: %v", err)
	}
}

func TestProjectOwnerRepairWithoutReview(t *testing.T) {
	ctx := t.Context()
	f := ownerFixture(t, "")
	id := f.tasks["task-a"]
	_, err := f.store.db.ExecContext(ctx, `DELETE FROM project_delivery_reviews WHERE task_id=?`, id)
	must(t, err, "remove review")
	f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "repair"), true))
	prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
	must(t, err, "owner receipt")
	src := projectRepairSource{Kind: "owner_repair", ID: prior.action}
	out := inspectRepairReview(t, f.svc, f.store, id)
	if out["repair_source"] != src {
		t.Fatalf("source: %v", out)
	}
	assertApprovedReviewRepair(t, f, src)
	f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "repair"), true))
	next, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
	must(t, err, "replacement owner receipt")
	if next.action == prior.action {
		t.Fatal("owner action did not change")
	}
	checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "consumed")
}

func TestProjectOwnerRepairRejectsChangedDelivery(t *testing.T) {
	ctx := t.Context()
	f := ownerFixture(t, "")
	id := f.tasks["task-a"]
	_, err := f.store.db.ExecContext(ctx, `DELETE FROM project_delivery_reviews WHERE task_id=?`, id)
	must(t, err, "remove review")
	f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "repair"), true))
	prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
	must(t, err, "owner receipt")
	src := projectRepairSource{Kind: "owner_repair", ID: prior.action}
	tieredGitCommit(t, f.store.root.RootPath, "main.go", "package labels\nfunc Label() string { return \"red\" }\n")
	checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "stale_version")
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	if _, err = withVerifiedReviewMissing(ctx, f.svc, f.store, task, run, &src); err == nil {
		t.Fatal("changed delivery accepted")
	}
}
