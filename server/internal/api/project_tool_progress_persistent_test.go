package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

// Simulate a cold store opening slower than the history write budget.
type coldToolRoot struct{ singleRootProviderT }

func (p coldToolRoot) GetRoot(id string) (fs.RootInfo, error) {
	time.Sleep(250 * time.Millisecond)
	return p.singleRootProviderT.GetRoot(id)
}

func TestProjectToolPersistentHistory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, dir)
	}
	root := fs.NewRootInfo("history", "history", dir)
	svc := mindfs.NewService(coldToolRoot{singleRootProviderT{root: root}})
	account := "alice"
	svc.SetApprovalUserProvider(func() string { return account })
	ref := projectref.ProjectRef{ProjectID: "p", RootID: root.ID, NodeID: "n", RootInstance: "instance", Revision: 1}
	turn := &mindfs.ProjectContextTurn{RootID: root.ID, ProjectID: "p", OwnerID: "owner", ContextKey: mindfs.ProjectMainContextKey, SessionKey: "s", TurnID: "dialog:m", Ref: ref}
	binding := mindfs.ProjectContext{RootID: root.ID, ProjectID: "p", OwnerID: "owner", ContextKey: mindfs.ProjectMainContextKey, SessionKey: "s", Ref: ref}
	messages := []mindfs.WorkspaceExchange{{ID: "m", State: "consumed"}}
	var p projectToolProgress
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan struct{}, 2)
	handler := p.instrument(turn, []mindfs.RouterToolSpec{{Name: "inspect", Handler: func(context.Context, json.RawMessage) (string, error) {
		started <- struct{}{}
		<-release
		return "secret result", errors.New("secret failure")
	}}}, svc)[0].Handler
	for range 2 {
		go func() {
			_, _ = handler(context.Background(), json.RawMessage(`{"secret":"private parameter"}`))
			done <- struct{}{}
		}()
	}
	<-started
	<-started
	live := p.snapshot(binding, messages, svc)["m"]
	if len(live) != 2 || live[0].ID >= live[1].ID || live[0].Status != "running" || live[1].Status != "running" {
		t.Fatalf("live: %#v", live)
	}
	var restarted projectToolProgress
	recovered := restarted.snapshot(binding, messages, svc)["m"]
	if len(recovered) != 2 || recovered[0].Status != "unknown" || recovered[0].ID != live[0].ID {
		t.Fatalf("recovered: %#v", recovered)
	}
	for _, mutate := range []func(*mindfs.ProjectContext){func(c *mindfs.ProjectContext) { c.Ref.Revision++ }, func(c *mindfs.ProjectContext) { c.Ref.NodeID = "other" }, func(c *mindfs.ProjectContext) { c.OwnerID = "other" }, func(c *mindfs.ProjectContext) { c.SessionKey = "other" }} {
		other := binding
		mutate(&other)
		if len(p.snapshot(other, messages, svc)) != 0 {
			t.Fatal("binding leak")
		}
	}
	account = "bob"
	if len(p.snapshot(binding, messages, svc)) != 0 {
		t.Fatal("account leak")
	}
	account = "alice"
	if len(p.snapshot(binding, []mindfs.WorkspaceExchange{{ID: "m", State: "received"}}, svc)) != 0 {
		t.Fatal("invisible message leak")
	}
	close(release)
	<-done
	<-done
	final := p.snapshot(binding, messages, svc)["m"]
	if len(final) != 2 || final[0].Status != "failed" || final[1].Status != "failed" {
		t.Fatalf("final: %#v", final)
	}
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// The calls above exercise live writes. Fill the next page in one transaction
	// without turning the pagination check into 513 timed start/finish pairs.
	result, err := isolatedTaskDB(t).Exec(`WITH RECURSIVE later(i) AS (
		VALUES(0) UNION ALL SELECT i+1 FROM later WHERE i < 511
	) INSERT INTO project_tool_history
		(node_id,root_id,ref_root_id,ref_project_id,root_instance,revision,project_id,owner_id,session_key,account,message_id,name,status)
	SELECT node_id,root_id,ref_root_id,ref_project_id,root_instance,revision,project_id,owner_id,session_key,account,'later-' || i,name,'complete'
	FROM project_tool_history CROSS JOIN later WHERE id = ?`, live[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 512 {
		t.Fatalf("history fixture: inserted %d rows, err=%v", n, err)
	}
	ctx := context.Background()
	id, err := svc.StartProjectTool(ctx, binding, account, "later-512", "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.FinishProjectTool(ctx, binding, account, "later-512", id, "complete"); err != nil {
		t.Fatal(err)
	}
	if rows, err := svc.ProjectToolHistory(ctx, binding, account, []string{"later-0", "later-511", "later-512"}, nil); err != nil || len(rows) != 3 || rows[2].ID != id || rows[2].Status != "complete" {
		t.Fatalf("later records: %#v, err=%v", rows, err)
	}
	old := restarted.snapshot(binding, messages, svc)["m"]
	if len(old) != 2 || old[0].ID != live[0].ID {
		t.Fatalf("old page lost: %#v", old)
	}
	data, _ := json.Marshal(final)
	if strings.Contains(string(data), "secret") || strings.Contains(string(data), "private") {
		t.Fatal(string(data))
	}
}
