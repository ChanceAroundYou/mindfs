package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// Simulate a cold store opening slower than the history write budget.
type coldToolRoot struct{ singleRootProviderT }

func (p coldToolRoot) GetRoot(id string) (fs.RootInfo, error) {
	time.Sleep(250 * time.Millisecond)
	return p.singleRootProviderT.GetRoot(id)
}

func TestProjectToolPersistentHistory(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, dir)
	}
	root := fs.NewRootInfo("history", "history", dir)
	svc := kanban.NewService(coldToolRoot{singleRootProviderT{root: root}})
	account := "alice"
	svc.SetApprovalUserProvider(func() string { return account })
	ref := projectref.ProjectRef{ProjectID: "p", RootID: root.ID, NodeID: "n", RootInstance: "instance", Revision: 1}
	turn := &kanban.ProjectContextTurn{RootID: root.ID, ProjectID: "p", OwnerID: "owner", ContextKey: kanban.ProjectMainContextKey, SessionKey: "s", TurnID: "dialog:m", Ref: ref}
	binding := kanban.ProjectContext{RootID: root.ID, ProjectID: "p", OwnerID: "owner", ContextKey: kanban.ProjectMainContextKey, SessionKey: "s", Ref: ref}
	messages := []kanban.WorkspaceExchange{{ID: "m", State: "consumed"}}
	var p projectToolProgress
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan struct{}, 2)
	handler := p.instrument(turn, []kanban.RouterToolSpec{{Name: "inspect", Handler: func(context.Context, json.RawMessage) (string, error) {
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
	for _, mutate := range []func(*kanban.ProjectContext){func(c *kanban.ProjectContext) { c.Ref.Revision++ }, func(c *kanban.ProjectContext) { c.Ref.NodeID = "other" }, func(c *kanban.ProjectContext) { c.OwnerID = "other" }, func(c *kanban.ProjectContext) { c.SessionKey = "other" }} {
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
	if len(p.snapshot(binding, []kanban.WorkspaceExchange{{ID: "m", State: "received"}}, svc)) != 0 {
		t.Fatal("invisible message leak")
	}
	close(release)
	<-done
	<-done
	final := p.snapshot(binding, messages, svc)["m"]
	if len(final) != 2 || final[0].Status != "failed" || final[1].Status != "failed" {
		t.Fatalf("final: %#v", final)
	}
	for i := 0; i < 513; i++ {
		id, err := svc.StartProjectTool(context.Background(), binding, account, fmt.Sprintf("later-%d", i), "inspect")
		if err != nil {
			t.Fatal(err)
		}
		if err = svc.FinishProjectTool(context.Background(), binding, account, fmt.Sprintf("later-%d", i), id, "complete"); err != nil {
			t.Fatal(err)
		}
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
