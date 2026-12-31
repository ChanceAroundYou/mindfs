package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestProjectPureEvidenceMissing(t *testing.T) {
	const single = `{"verdict":"uncertain","findings":[],"missing":[],"evidence_missing":["logs"],"defect":null}`
	shown, err := parseProjectReviewOutput(single)
	if !errors.Is(err, errProjectReviewRejected) || !reflect.DeepEqual(shown, []string{"logs"}) || reviewOutputReceipt(single, false).Mixed {
		t.Fatalf("single gap lost: %v %v", shown, err)
	}
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{single, []string{"logs"}},
		{`{"verdict":"uncertain","findings":[],"missing":["logs"],"evidence_missing":["logs"]}`, []string{"logs"}},
		{`{"verdict":"uncertain","findings":[],"missing":["notes.md：缺少记录"],"evidence_missing":["notes.md 缺少记录"],"defect":null}`, nil},
		{`{"verdict":"uncertain","findings":[],"missing":[],"evidence_missing":["logs"]}`, nil},
		{`{"verdict":"uncertain","findings":[],"missing":null,"evidence_missing":["logs"],"defect":null}`, nil},
		{`{"verdict":"uncertain","findings":[],"evidence_missing":["logs"],"defect":null}`, nil},
		{`{"verdict":"uncertain","findings":["bug"],"missing":[],"evidence_missing":["logs"],"defect":null}`, nil},
		{`{"verdict":"uncertain","findings":[],"missing":[],"evidence_missing":[" "],"defect":null}`, nil},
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

func TestProjectWorkspaceBatchRepair(t *testing.T) {
	ctx := t.Context()
	f := forceCloseFixture(t, "task-a")
	f.switchTaskToProject(t, "task-b")
	a, b := f.tasks["task-a"], f.tasks["task-b"]
	first := "#300 补齐工作台实测"
	in := lcDeltaUser(first+"\n#304 接续独立检查", "batch", "reply-batch", "project-main")
	in.RootID, in.Ref, in.Source = f.rootID, f.ref, "workspace"
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, in)
	must(t, err, "workspace input")
	tx, err := f.store.db.BeginTx(ctx, nil)
	must(t, err, "begin")
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "UPDATE tasks SET task_number=CASE id WHEN ? THEN 300 ELSE 304 END WHERE id IN (?,?)", a, a, b)
	must(t, err, "number the cards")
	for task, want := range map[string]string{a: first, b: "#304 接续独立检查"} {
		got, _, err := projectUserMessageTx(ctx, tx, task, msg.ID)
		if err != nil || got != want {
			t.Fatalf("%s: %q %v", task, got, err)
		}
		if got, _, _ := projectUserMessageTx(ctx, tx, task, ""); got == want {
			t.Fatal("implicit restart")
		}
	}
	if projectMessageNamesOnlyTask("#300 补证\n#304 验收", a, 300) {
		t.Fatal("multi-task reply treated as single-task report")
	}
	if got := projectRepairInstruction(a+" 补证\n"+b+" 验收", a, 300); got != a+" 补证" {
		t.Fatalf("legacy reference: %q", got)
	}
	for _, tc := range []struct{ body, want string }{
		{"#300 补证\n#304 验收", "#300 补证"},
		{"继续 #300、#304", "继续 #300、#304"},
		{"task_ab12 补证\ntask_cd34 验收", "task_ab12 补证"},
		{"#3000\n#0300\n##300\n#300x\ntask_ab123\nxtask_ab12", ""},
	} {
		if got := projectRepairInstruction(tc.body, "task_ab12", 300); got != tc.want {
			t.Errorf("%q: got %q", tc.body, got)
		}
	}
	run, err := projectBoundRunFrom(ctx, tx, a)
	must(t, err, "bound run")
	rows, err := listRunflowNodes(ctx, tx, run.ID)
	must(t, err, "node")
	source := projectRepairSource{Kind: "user_message", ID: msg.ID}
	repair := context.WithValue(ctx, projectRepairSourceKey{}, source)
	must(t, guardProjectRepairFactTx(repair, tx, run, rows[0], time.Now().UTC()), "first correction")
	_, err = tx.ExecContext(ctx, "UPDATE project_dialog_messages SET body=?,created_at=? WHERE id=?", first+"\n#304 修改其他要求", formatProjectTime(time.Now().UTC().Add(time.Second)), msg.ID)
	must(t, err, "change sibling")
	if err := guardProjectRepairFactTx(repair, tx, run, rows[0], time.Now().UTC()); !errors.Is(err, errProjectRepairNoNewFact) {
		t.Fatalf("sibling edit bought duplicate: %v", err)
	}
	_, err = tx.ExecContext(ctx, "UPDATE project_dialog_messages SET source='pilot' WHERE id=?", msg.ID)
	must(t, err, "change origin")
	if _, _, err := projectUserMessageTx(ctx, tx, a, msg.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("automatic proposal accepted: %v", err)
	}
}

func TestProjectWorkspaceBatchRepairTool(t *testing.T) {
	ctx := t.Context()
	f := forceCloseFixture(t, "task-a")
	state := f.switchTaskToProject(t, "task-b")
	a, b := f.tasks["task-a"], f.tasks["task-b"]
	_, err := f.svc.BindProjectTask(ctx, f.rootID, b, state.Generation, f.svc.ApprovalUser())
	must(t, err, "bind second task")
	run := &Runflow{ID: "run-second", TaskID: b, Revision: 1, Graph: wfDef(wfNode("build", NodeKindAgent))}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "second run")
	must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-second", RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess}), "second delivery")
	_, err = f.store.db.ExecContext(ctx, "UPDATE tasks SET task_number=CASE id WHEN ? THEN 300 ELSE 304 END WHERE id IN (?,?)", a, a, b)
	must(t, err, "number tasks")
	f.svc.workflowDrives = map[string]*workflowDrive{
		workflowDriveKey(f.rootID, a): {done: make(chan struct{})},
		workflowDriveKey(f.rootID, b): {done: make(chan struct{})},
	}
	defer func() { f.svc.workflowDrives = nil }()
	msg, _, err := f.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "both", Body: "#300 补齐真实工作台验证\n#304 接续独立检查"})
	must(t, err, "workspace")
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_request_repair" {
				continue
			}
			for _, target := range []struct{ id, run, instruction string }{{a, f.runID, "补齐真实工作台验证"}, {b, run.ID, "接续独立检查"}} {
				reply, e := lcInvokeActionTool(ctx, tool, map[string]any{"task_id": target.id, "run_id": target.run, "instruction": target.instruction, "repair_source": projectRepairSource{Kind: "user_message", ID: msg.ID}})
				if e != nil || !reply.Processed {
					return fmt.Errorf("repair %s: %+v %v", target.id, reply, e)
				}
			}
			return nil
		}
		return errors.New("missing repair tool")
	}
	_, err = f.svc.RunProjectDialogTurn(ctx, msg, 0)
	must(t, err, "batch repair")
	for _, id := range []string{"node-closeout", "node-second"} {
		row, err := f.store.RunflowNodeByID(ctx, id)
		must(t, err, "original node")
		if row.Status != RunflowNodePending || row.ExecutionGen != 1 {
			t.Fatalf("%s: %s gen=%d", id, row.Status, row.ExecutionGen)
		}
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

func TestMissingExplicitReviewSourceReturnsActionableError(t *testing.T) {
	f := ownerFixture(t, "")
	task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(t.Context(), f.store, task.ID)
	must(t, err, "run")
	for _, kind := range []string{"review_missing", "review_defect"} {
		_, err := withVerifiedReviewMissing(t.Context(), f.svc, f.store, task, run, &projectRepairSource{Kind: kind, ID: "absent"})
		if !errors.Is(err, ErrProjectActionSubmitInvalid) || !strings.Contains(err.Error(), "project_inspect(view=review") || strings.Contains(err.Error(), "sql:") {
			t.Fatalf("missing recovery advice: %v", err)
		}
	}
}
