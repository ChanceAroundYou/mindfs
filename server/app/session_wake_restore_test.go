package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"mindfs/server/internal/api"

	"mindfs/server/internal/auth"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func writeWakeFixture(t *testing.T, base, id, owner, status string) {
	t.Helper()
	dir := filepath.Join(base, id)
	project := filepath.Join(dir, "project")
	if err := os.MkdirAll(project, 0755); err != nil {
		t.Fatal(err)
	}
	root := fs.RootInfo{ID: "project", RootPath: project, MetaRoot: filepath.Join(dir, "meta")}
	if _, err := root.EnsureMetaDir(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root.MetaDir(), "sessions"), 0755); err != nil {
		t.Fatal(err)
	}
	registry, err := json.Marshal(map[string]any{"dirs": []map[string]string{{"id": "project", "root_path": project}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "registry.json"), registry, 0600); err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(root)
	defer mgr.Shutdown()
	if _, err := mgr.Create(context.Background(), session.CreateInput{Key: "session", Type: session.TypeChat}); err != nil {
		t.Fatal(err)
	}
	wake := session.SessionWake{ID: "wake", DueAt: time.Now().Add(24 * time.Hour), Prompt: "test", Status: status, UserID: owner, Binding: "binding"}
	if ok, err := mgr.PutSessionWake(context.Background(), "session", wake); err != nil || !ok {
		t.Fatalf("put wake: %v %v", ok, err)
	}

}

func TestRestoreSessionWakeWorkspacesWorker(t *testing.T) {
	m, _ := newWorkerAccountFixture(t)
	active := auth.DeriveAccountID("alice")
	inactive := auth.DeriveAccountID("bob")
	other := auth.DeriveAccountID("charlie")
	empty := auth.DeriveAccountID("empty")
	writeWakeFixture(t, m.baseDir, active, active, "waiting")
	writeWakeFixture(t, m.baseDir, inactive, inactive, "cancelled")
	writeWakeFixture(t, m.baseDir, other, active, "waiting")
	if err := os.MkdirAll(filepath.Join(m.baseDir, empty), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.baseDir, empty, "registry.json"), []byte(`{"dirs":[{"id":"empty","root_path":"/empty"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeWakeFixture(t, m.baseDir, "not-derived", "not-derived", "waiting")
	var started []string
	err := m.restoreSessionWakeWorkspaces(context.Background(), func(id string) error { started = append(started, id); return nil })
	if err != nil || !reflect.DeepEqual(started, []string{active}) {
		t.Fatalf("started %v, error %v", started, err)
	}
	if _, err := os.Stat(filepath.Join(m.baseDir, empty, "meta")); !os.IsNotExist(err) {
		t.Fatalf("empty project metadata created: %v", err)
	}
}

func TestRestoreSessionWakeWorkspacesControllerOnlyRegistered(t *testing.T) {
	m, _ := newWorkerAccountFixture(t)
	m.SetRole(nodeinfo.RoleController)
	user, err := m.shared.auth.Create("alice", "secret", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	writeWakeFixture(t, m.baseDir, user.ID, user.ID, "submitted")
	orphan := auth.DeriveAccountID("orphan")
	writeWakeFixture(t, m.baseDir, orphan, orphan, "waiting")
	disabled, err := m.shared.auth.Create("disabled", "secret", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	disabledFlag := true
	if _, err := m.shared.auth.Update(disabled.ID, auth.UpdateInput{Disabled: &disabledFlag}); err != nil {
		t.Fatal(err)
	}
	writeWakeFixture(t, m.baseDir, disabled.ID, disabled.ID, "waiting")
	var started []string
	err = m.restoreSessionWakeWorkspaces(context.Background(), func(id string) error { started = append(started, id); return nil })
	if err != nil || !reflect.DeepEqual(started, []string{user.ID}) {
		t.Fatalf("started %v, error %v", started, err)
	}
}

func TestWakeRecoveryConcurrentAccountRequest(t *testing.T) {
	m, _ := newWorkerAccountFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m.ctx = ctx
	id := auth.DeriveAccountID("alice")
	writeWakeFixture(t, m.baseDir, id, id, "waiting")
	results := make(chan *api.AppContext, 2)
	failures := make(chan error, 2)
	go func() {
		err := m.restoreSessionWakeWorkspaces(context.Background(), func(got string) error {
			ws, err := m.workspaceByID(got)
			if err == nil {
				results <- ws
			}
			return err
		})
		if err != nil {
			failures <- err
		}
	}()
	go func() {
		ws, err := m.Workspace("alice")
		if err != nil {
			failures <- err
			return
		}
		results <- ws
	}()
	var got []*api.AppContext
	for len(got) < 2 {
		select {
		case err := <-failures:
			t.Fatal(err)
		case ws := <-results:
			got = append(got, ws)
		case <-time.After(20 * time.Second):
			t.Fatal("workspace initialization timed out")
		}
	}
	if got[0] != got[1] || got[0].RuntimeUserID() != id {
		t.Fatalf("recovery and request did not share the derived account")
	}
	if _, exists := m.entries[auth.DeriveAccountID(id)]; exists {
		t.Fatal("account ID was derived twice")
	}
}
