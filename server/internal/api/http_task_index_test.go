package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

func TestTaskIndexIncludesArchivedWithoutEvents(t *testing.T) {
	root := rootfs.NewRootInfo("root", "root", t.TempDir())
	store, err := mindfs.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, id := range []string{"live", "archived"} {
		_, err = store.CreateTask(context.Background(), mindfs.Task{ID: id, RootID: root.ID, Status: mindfs.StatusSuccess, CreatedAt: now, UpdatedAt: now}, mindfs.TaskEvent{ID: "event-" + id, TaskID: id, Type: "task_created", Payload: `{"input":"private event content"}`, CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.SetTaskArchived(context.Background(), "archived", true); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: mindfs.NewService(strictRootProviderT{root: root})}}).Routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks?root=root&projection=index", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Projection string        `json:"projection"`
		Items      []mindfs.Task `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Projection != "index" || len(body.Items) != 2 {
		t.Fatalf("unexpected index: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "private event content") || strings.Contains(rec.Body.String(), `"events"`) {
		t.Fatalf("index contains events: %s", rec.Body.String())
	}
}

func TestTaskIndexPreservesOnlyOwnersPendingAsks(t *testing.T) {
	h, svc, lifecycle, root := setupPendingAskApprovalHTTP(t)
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	_, err = store.CreateTask(ctx, mindfs.Task{ID: "task-1", RootID: root.ID, Status: mindfs.StatusSuccess, CreatedAt: now, UpdatedAt: now}, mindfs.TaskEvent{ID: "event-1", TaskID: "task-1", Type: "task_created", Payload: `{}`, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"acct-1", "acct-2"} {
		mirrorApprovalToPendingAsk(t, ctx, lifecycle, user, now.Add(time.Hour), map[string]any{"key": user}, user)
	}
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks?root=root-1&projection=index", nil))
	var body struct {
		Items []mindfs.Task `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || len(body.Items) != 1 {
		t.Fatalf("bad index: %s", rec.Body.String())
	}
	if asks := body.Items[0].PendingAsks; len(asks) != 1 || asks[0].ID != "acct-1" {
		t.Fatalf("wrong pending asks: %+v", asks)
	}
}
