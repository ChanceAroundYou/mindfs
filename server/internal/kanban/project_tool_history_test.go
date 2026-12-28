package kanban

import (
	"context"
	"testing"

	"mindfs/server/internal/controlsync/projectref"
)

func TestProjectToolHistoryBoundedAndCAS(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, nil)
	c := ProjectContext{RootID: root.ID, ProjectID: "p", OwnerID: "owner", SessionKey: "session", Ref: projectref.ProjectRef{NodeID: "n", RootID: root.ID, ProjectID: "p", RootInstance: "i", Revision: 1}}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.ProjectToolHistory(ctx, c, "account", []string{"m"}, nil)
	var exists int
	if err = store.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='project_tool_history'`).Scan(&exists); err != nil || exists != 0 {
		t.Fatalf("read created table: %d %v", exists, err)
	}
	first, err := svc.StartProjectTool(ctx, c, "account", "m", "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.FinishProjectTool(ctx, c, "other", "m", first, "complete"); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.ProjectToolHistory(ctx, c, "account", []string{"m"}, nil)
	if err != nil || len(rows) != 1 || rows[0].Status != "running" {
		t.Fatalf("CAS: %#v %v", rows, err)
	}
	_, err = store.db.Exec(`INSERT INTO project_tool_history(node_id,root_id,ref_root_id,ref_project_id,root_instance,revision,project_id,owner_id,session_key,account,message_id,name,status) SELECT node_id,root_id,ref_root_id,ref_project_id,root_instance,revision,project_id,owner_id,session_key,account,message_id,name,'complete' FROM project_tool_history, (WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<10001) SELECT n FROM seq) WHERE id=?`, first)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = svc.ProjectToolHistory(ctx, c, "account", []string{"m"}, []uint64{first})
	if err != nil || len(rows) != 10001 || rows[0].ID != first || rows[0].Status != "running" || rows[len(rows)-1].ID <= rows[1].ID {
		t.Fatalf("bounded live: %d %v", len(rows), err)
	}
	if err = svc.FinishProjectTool(ctx, c, "account", "m", first, "failed"); err != nil {
		t.Fatal(err)
	}
	if err = svc.FinishProjectTool(ctx, c, "account", "m", first, "complete"); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.ProjectToolHistory(ctx, c, "account", []string{"m"}, []uint64{first})
	if err != nil || rows[0].Status != "failed" {
		t.Fatalf("terminal CAS: %#v %v", rows[0], err)
	}
}
