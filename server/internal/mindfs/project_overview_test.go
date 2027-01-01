package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestProjectInspectOverviewStableBatchAndResources(t *testing.T) {
	f := newLCConsumeFixture(t, "overview-project", false)
	ctx := context.Background()
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	f.post(t, ProjectDialogMessageInput{Body: "overview fixture", ClientMessageID: "overview-main", ReplyID: "overview-main-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	ids := make([]string, 21)
	for i := range ids {
		id := fmt.Sprintf("overview-task-%02d", i+1)
		ids[i] = id
		if _, err := store.CreateTask(ctx, Task{ID: id, RootID: f.root, Status: StatusPending, Name: id}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created"}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: f.ref, ContextKey: ProjectTaskContextKey(id), TaskID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, projectTaskEditDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO project_task_edit_state(root_id,task_id,goal,depends_on_json,revision,updated_at) VALUES(?,?,?,?,?,?)`, f.root, ids[1], "wait for prerequisite", `["`+ids[0]+`"]`, 1, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, pendingAsksDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,task_id,source,kind,action_kind,user_id,root_id,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, "overview-approval", ids[1], "action_gate", "approval", "project.test", "owner", f.root, "pending", time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	tool := (&routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return &routerReadTarget{}, nil }}).projectInspect(turn)
	call := func(args map[string]any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(args)
		result, err := tool.Handler(ctx, raw)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(result), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	started := time.Now()
	overview := call(map[string]any{"view": "overview"})
	overviewElapsed := time.Since(started)
	items := overview["tasks"].([]any)
	if len(items) != 20 || overview["tasks_truncated"] != true {
		t.Fatalf("first overview page: %s", mustJSON(t, overview))
	}
	var oneByOneBytes int
	perStart := time.Now()
	for _, raw := range items {
		item := raw.(map[string]any)
		got := call(map[string]any{"view": "resources", "task": item["task_id"]})
		b, _ := json.Marshal(got)
		oneByOneBytes += len(b)
	}
	perElapsed := time.Since(perStart)
	whole, _ := json.Marshal(overview)
	t.Logf("same fixture: overview calls=1 bytes=%d elapsed=%s; per-card resources calls=%d bytes=%d elapsed=%s", len(whole), overviewElapsed, len(items), oneByOneBytes, perElapsed)
	// A later insertion belongs only to a new snapshot.
	if _, err := store.CreateTask(ctx, Task{ID: "later", RootID: f.root, Status: StatusPending, Name: "later"}, TaskEvent{ID: "later-event", TaskID: "later", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	page2 := call(map[string]any{"view": "overview", "after_task_number": items[19].(map[string]any)["number"], "snapshot_task_number": overview["snapshot_task_number"]})
	if len(page2["tasks"].([]any)) != 1 || page2["tasks"].([]any)[0].(map[string]any)["task_id"] != ids[20] || page2["tasks_truncated"] != false {
		t.Fatalf("second overview page: %s", mustJSON(t, page2))
	}
	dependent := items[1].(map[string]any)
	planning := dependent["planning"].(map[string]any)
	if planning["blocked"] != true || len(planning["depends_on"].([]any)) != 1 {
		t.Fatalf("missing dependency state: %s", mustJSON(t, dependent))
	}
	global := overview["global"].(map[string]any)
	if global["state"] != "read" || global["approvals"] == nil || global["resources"] == nil || page2["global"].(map[string]any)["state"] != "not_read_on_this_page" {
		t.Fatalf("global read states: %s / %s", mustJSON(t, global), mustJSON(t, page2["global"]))
	}
	approvalItems := global["approvals"].(map[string]any)["items"].([]any)
	if len(approvalItems) != 1 || approvalItems[0].(map[string]any)["approval_id"] != "overview-approval" {
		t.Fatalf("pending approval missing: %s", mustJSON(t, global["approvals"]))
	}
	// Compare exactly the execution and dependency facts required for triage.
	env := &routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) { return &routerReadTarget{}, nil }}
	taskTool := env.projectTasks(turn)
	read := func(a map[string]any) (map[string]map[string]any, int) {
		t.Helper()
		raw, err := taskTool.Handler(ctx, mustJSON(t, a))
		must(t, err, "read plans")
		var page struct{ Items []map[string]any }
		must(t, json.Unmarshal([]byte(raw), &page), "read plans page")
		out := map[string]map[string]any{}
		for _, row := range page.Items {
			out[row["task_id"].(string)] = row
		}
		return out, len(raw)
	}
	for _, id := range ids[1:] {
		dependency := ids[0]
		_, err := store.db.ExecContext(ctx, `INSERT INTO project_task_edit_state(root_id,task_id,goal,acceptance_json,depends_on_json,revision,updated_at) VALUES(?,?,?,'["checked"]',?,1,'now') ON CONFLICT(root_id,task_id) DO UPDATE SET acceptance_json=excluded.acceptance_json`, f.root, id, "check "+id, `["`+dependency+`"]`)
		must(t, err, "seed plans")
	}
	// Compare the original per-task reader (still used by edits) and the page
	// reader against the exact same rows before the visibility/corruption cases.
	tasks := make([]Task, 0, len(ids)-1)
	for _, id := range ids[1:] {
		tasks = append(tasks, Task{RootID: f.root, ID: id})
	}
	before := make(map[string]map[string]any, len(tasks))
	ts := time.Now()
	for _, task := range tasks {
		plan, err := projectTaskEditInfo(ctx, store, task)
		must(t, err, "per-task plan")
		before[task.ID] = plan
	}
	oldTime := time.Since(ts)
	ts = time.Now()
	after, err := projectPagePlans(ctx, store, b, tasks, true)
	newTime := time.Since(ts)
	must(t, err, "page plans")
	if len(after) != 20 || string(mustJSON(t, before)) != string(mustJSON(t, after)) {
		t.Fatal("page plans differ from the per-task reader on valid visible dependencies")
	}
	t.Logf("same 20 plans, one visible dependency each: per_task=%v page=%v equal_bytes=%d", oldTime, newTime, len(mustJSON(t, after)))
	ts = time.Now()
	rows, nbytes := read(map[string]any{"progress": true})
	elapsed := time.Since(ts)
	if len(rows) != 20 {
		t.Fatal(len(rows))
	}
	serialBytes := 0
	ts = time.Now()
	for id, row := range rows {
		one, size := read(map[string]any{"task": id})
		serialBytes += size
		plan := row["planning"].(map[string]any)
		if plan["blocked"] != true || len(plan["acceptance"].([]any)) != 1 || string(mustJSON(t, plan)) != string(mustJSON(t, one[id]["planning"])) || row["status"] != one[id]["status"] || row["progress"].(map[string]any)["run_state"] != one[id]["progress"].(map[string]any)["run_state"] {
			t.Fatalf("inconsistent triage for %s: %v %v", id, row, one)
		}
	}
	t.Logf("same snapshot planning/status/run_state: page calls=1 bytes=%d elapsed=%v; exact calls=%d bytes=%d elapsed=%v", nbytes, elapsed, len(rows), serialBytes, time.Since(ts))
	for i := 0; i < 21; i++ {
		state := "pending"
		if i == 10 {
			state = "executed"
		}
		_, err := store.db.ExecContext(ctx, `INSERT INTO pending_asks(id,task_id,source,kind,action_kind,user_id,root_id,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, fmt.Sprintf("more-%02d", i), ids[0], "action_gate", "approval", "project.test", "owner", f.root, state, "later", "later")
		must(t, err, "add approval")
	}
	approvals, err := projectOverviewPendingApprovals(ctx, store, b, "owner")
	if err != nil || approvals["truncated"] != true || approvals["full_history_from_start"] != "project_inspect(view=approvals,offset=0)" {
		t.Fatalf("cannot safely continue %#v %v", approvals, err)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_task_edit_state SET depends_on_json='["hidden-dependency"]' WHERE task_id=?`, ids[1])
	must(t, err, "simulate unavailable dependency")
	for _, a := range []map[string]any{{"task": ids[1]}, {"progress": true}} {
		rows, _ := read(a)
		plan := rows[ids[1]]["planning"].(map[string]any)
		if plan["blocked"] != true || plan["dependency_state"] != "unavailable" || len(plan["depends_on"].([]any)) != 0 {
			t.Fatalf("unavailable dependency disclosed: %v", plan)
		}
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_task_edit_state SET acceptance_json='invalid' WHERE task_id=?`, ids[1])
	must(t, err, "simulate corrupt planning")
	rows, _ = read(map[string]any{"progress": true})
	if rows[ids[1]] == nil || rows[ids[2]] == nil || rows[ids[1]]["planning"].(map[string]any)["state"] != "unavailable" || rows[ids[2]]["planning"].(map[string]any)["revision"] != float64(1) {
		t.Fatal("invalid acceptance hid other plans or appeared empty")
	}
	for _, bad := range []string{"invalid", `{"a":"hidden"}`, `[1]`} {
		_, err = store.db.ExecContext(ctx, `UPDATE project_task_edit_state SET acceptance_json='[]',depends_on_json=? WHERE task_id=?`, bad, ids[1])
		must(t, err, "seed damaged dependencies")
		rows, _ = read(map[string]any{"progress": true})
		if rows[ids[1]]["planning"].(map[string]any)["state"] != "unavailable" || rows[ids[2]]["planning"].(map[string]any)["revision"] != float64(1) {
			t.Fatalf("damaged dependencies affected other plans: %s", bad)
		}
	}
	_, err = store.db.ExecContext(ctx, `ALTER TABLE project_task_edit_state RENAME COLUMN goal TO unreadable`)
	must(t, err, "simulate unavailable table column")
	rows, _ = read(map[string]any{"task": ids[0]})
	if rows[ids[0]]["planning"].(map[string]any)["state"] != "unavailable" {
		t.Fatal("query failure reported as no plan")
	}
}

func TestProjectOverviewPageSkipsArchivedAndAppendedTasks(t *testing.T) {
	f := newLCConsumeFixture(t, "overview-archive-page", false)
	ctx := context.Background()
	f.post(t, ProjectDialogMessageInput{Body: "archive fixture", ClientMessageID: "archive-main", ReplyID: "archive-main-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	for _, id := range []string{"page-one", "page-two"} {
		if _, err := store.CreateTask(ctx, Task{ID: id, RootID: f.root, Status: StatusPending, Name: id}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created"}); err != nil {
			t.Fatal(err)
		}
	}
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	if _, err := store.db.ExecContext(ctx, `UPDATE tasks SET archived_at=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339Nano), "page-two"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(ctx, Task{ID: "page-three", RootID: f.root, Status: StatusPending, Name: "page-three"}, TaskEvent{ID: "event-page-three", TaskID: "page-three", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	page, err := projectOverviewTaskPage(ctx, store, b, 1, 2)
	if err != nil || len(page) != 0 {
		t.Fatalf("old snapshot included archived/appended task: page=%v err=%v", page, err)
	}
}

func TestProjectOverviewRejectsOutOfRangeCursor(t *testing.T) {
	f := newLCConsumeFixture(t, "overview-cursor", false)
	ctx := context.Background()
	f.post(t, ProjectDialogMessageInput{Body: "cursor fixture", ClientMessageID: "cursor-main", ReplyID: "cursor-main-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	if _, err := store.CreateTask(ctx, Task{ID: "cursor-task", RootID: f.root, Status: StatusPending, Name: "cursor"}, TaskEvent{ID: "cursor-event", TaskID: "cursor-task", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	turn := &ProjectContextTurn{ProjectID: b.ProjectID, ContextKey: b.ContextKey, OwnerID: b.OwnerID, RootID: b.RootID, Ref: b.Ref, holder: f.rs}
	for _, tc := range []struct{ after, snapshot int }{{2, 1}, {1, 1 << 30}} {
		_, err := projectOverviewRead(ctx, turn, store, tc.after, tc.snapshot, map[string]any{})
		if err == nil || err.Error() != "INVALID_CURSOR" {
			t.Fatalf("cursor after=%d snapshot=%d: got %v", tc.after, tc.snapshot, err)
		}
	}
}

func TestProjectPagePlansDistinguishesUninitializedFromEmpty(t *testing.T) {
	f := newLCConsumeFixture(t, "overview-plan-state", false)
	ctx := context.Background()
	f.post(t, ProjectDialogMessageInput{Body: "plan fixture", ClientMessageID: "plan-main", ReplyID: "plan-main-reply", Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main"})
	store := f.store(t)
	b := lcResolveBinding(t, f, ctx, f.ref.ProjectID, ProjectMainContextKey)
	tasks := []Task{{ID: "no-plan", RootID: f.root}}
	plans, err := projectPagePlans(ctx, store, b, tasks, false)
	if err != nil || plans["no-plan"]["state"] != "not_initialized" {
		t.Fatalf("missing plan table was collapsed into empty: plans=%v err=%v", plans, err)
	}
	if _, err := store.db.ExecContext(ctx, projectTaskEditDDL); err != nil {
		t.Fatal(err)
	}
	plans, err = projectPagePlans(ctx, store, b, tasks, false)
	if err != nil || len(plans) != 0 {
		t.Fatalf("initialized table with no row should mean no plan: plans=%v err=%v", plans, err)
	}
}
