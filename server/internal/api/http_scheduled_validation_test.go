package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/scheduled"
)

type scheduledHTTPRegistry struct {
	usecase.Registry
	root fs.RootInfo
}

func (r scheduledHTTPRegistry) GetRoot(id string) (fs.RootInfo, error) {
	if id != r.root.ID {
		return fs.RootInfo{}, context.Canceled
	}
	return r.root, nil
}

func TestScheduledServiceUsesProductionRunnerAsWorkflowValidator(t *testing.T) {
	app, _, rootID := savedWorkflowFixture(t)
	root := fs.NewRootInfo(rootID, rootID, t.TempDir())
	// Both workspace composition paths call SetWorkflowRunner(app); no separate
	// validator injection exists in production.
	svc := scheduled.NewService(scheduledHTTPRegistry{root: root})
	svc.SetWorkflowRunner(app)

	_, err := svc.Create(context.Background(), scheduled.SaveInput{
		RootID: rootID, Name: "nightly", Enabled: true, TaskCron: "0 1 * * *",
		WorkflowID: "wf-a", WorkflowVersionID: "wf-b:v1",
	})
	if err == nil || !strings.Contains(err.Error(), "belongs to workflow") {
		t.Fatalf("Create error = %v, want ownership mismatch from the production validator", err)
	}
	tasks, err := svc.List(context.Background(), rootID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("stored tasks = %+v, want no persisted task", tasks)
	}
}

func TestScheduledCreateHTTPRejectsForeignPublishedVersion(t *testing.T) {
	app, _, rootID := savedWorkflowFixture(t)
	root := fs.NewRootInfo(rootID, rootID, t.TempDir())
	svc := scheduled.NewService(scheduledHTTPRegistry{root: root})
	svc.SetWorkflowRunner(app) // production composition path
	app.Scheduled = svc
	h := &HTTPHandler{AppContext: app}

	body := `{"root_id":"root","name":"nightly","enabled":true,"task_cron":"0 1 * * *","workflow_id":"wf-a","workflow_version_id":"wf-b:v1"}`
	r := httptest.NewRequest(http.MethodPost, "/api/scheduled-agent-tasks", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.handleScheduledAgentTaskCreate(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want workflow version rejection", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "belongs to workflow") {
		t.Fatalf("body = %s, want ownership mismatch detail", w.Body.String())
	}
	tasks, err := svc.List(context.Background(), rootID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("stored tasks = %+v, want no persisted task", tasks)
	}
}
