package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func setupPendingAskApprovalHTTP(t *testing.T) (*HTTPHandler, *kanban.Service, *kanban.PendingAskApprovalLifecycle, fs.RootInfo) {
	t.Helper()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("root-1", "root-1", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	if _, err := svc.TaskStoreForRoot(root.ID); err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	appCtx := &AppContext{Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	h := &HTTPHandler{AppContext: appCtx, NodeName: "home"}
	return h, svc, lifecycle, root
}

func mirrorApprovalToPendingAsk(t *testing.T, ctx context.Context, lifecycle *kanban.PendingAskApprovalLifecycle, id string, expires time.Time, payload map[string]any, userID string) {
	t.Helper()
	in := kanban.TaskApprovalRequest{
		UserID:       userID,
		OriginNode:   "home",
		OriginRootID: "root-1",
		OriginTaskID: "task-1",
		CallerRole:   "user",
		CallerAgent:  "cli",
		TargetNode:   "home",
		TargetRootID: "root-1",
		ActionKind:   "session.delete",
		Summary:      "delete session",
		Reason:       "cleanup",
		Payload:      payload,
		DecisionID:   "decision-" + id,
	}
	if _, err := lifecycle.CreateTaskApprovalWithID(ctx, in, id, &expires); err != nil {
		t.Fatalf("CreateTaskApprovalWithID: %v", err)
	}
}

func TestLocalApprovalCancelOwnedOnly(t *testing.T) {
	srv, l := newLocalAgentApprovalServer(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id, user string
		code     int
		want     kanban.PendingAskStatus
	}{
		{"foreign", "other", 404, kanban.PendingAskStatusPending}, {"owned", "acct-1", 200, kanban.PendingAskStatusCancelled}, {"missing", "", 404, ""},
	} {
		if tc.user != "" {
			mirrorApprovalToPendingAsk(t, ctx, l, tc.id, time.Now().Add(time.Hour), map[string]any{"session_key": "private"}, tc.user)
		}
		req := localAgentApprovalReq(t, srv, http.MethodPost, "/local/api/agent/approvals/"+tc.id+"/cancel", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("%s: got %d", tc.id, resp.StatusCode)
		}
		if tc.user != "" {
			a, err := l.GetTaskApproval(ctx, tc.id)
			if err != nil || a.Status != tc.want {
				t.Fatalf("%s: %s %v", tc.id, a.Status, err)
			}
		}
	}
}
