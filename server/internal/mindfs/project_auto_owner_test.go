package mindfs

import (
	"context"
	"testing"
	"time"
)

func TestAutoOwnerBindsOnlyUnambiguousCards(t *testing.T) {
	f := nativeDialogFixture(t, "auto-owner", nil)
	ctx := context.Background()
	for _, id := range []string{"clean", "message", "claim", "archived"} {
		_, err := f.store.CreateTask(ctx, Task{ID: id, RootID: f.rootID, Status: StatusPending}, TaskEvent{ID: "event-" + id, TaskID: id, Type: "created", CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.db.Exec(`INSERT INTO task_activities(id,task_id,root_id,created_at) VALUES('msg','message',?,'now')`, f.rootID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.Exec(`INSERT INTO project_task_cutover_claims(root_id,task_id,effect_id,side,state,generation,binding_revision,binding_hash,created_at,updated_at) VALUES(?,'claim','effect','legacy','claimed',1,1,'x','now','now')`, f.rootID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.Exec(`UPDATE tasks SET archived_at='now' WHERE id='archived'`); err != nil {
		t.Fatal(err)
	}
	blocked, err := f.svc.BindUnambiguousLegacyTasks(ctx, f.binds["main"])
	if err != nil {
		t.Fatal(err)
	}
	if len(blocked) != 2 || blocked[0] != "claim" || blocked[1] != "message" {
		t.Fatalf("blocked: %v", blocked)
	}
	for _, id := range []string{"clean", "message", "claim", "archived"} {
		_, found, err := f.svc.ProjectContextForTask(ctx, f.rootID, id)
		if err != nil || found != (id == "clean") {
			t.Fatalf("%s: found=%v err=%v", id, found, err)
		}
	}
}
