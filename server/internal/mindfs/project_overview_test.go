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
	page2 := call(map[string]any{"view": "overview", "after_task_number": items[19].(map[string]any)["number"], "snapshot_task_number": overview["snapshot_task_number"]})
	if len(page2["tasks"].([]any)) != 1 {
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
}
