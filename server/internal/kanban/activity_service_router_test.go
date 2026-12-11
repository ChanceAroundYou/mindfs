package kanban

import (
	"context"
	"errors"
	"testing"
)

// Router 显式指定了 version_id 但该版本不存在时，必须报 ErrVersionNotFound，
// 不能静默回落到最新版本 —— 否则用户钉住的那版会在无提示的情况下被换掉。
func TestResolveRouteWorkflowVersionRejectsMissingSpecifiedVersion(t *testing.T) {
	f := setupActivityService(t)
	task := Task{ID: "task-1", RootID: f.root.ID}

	_, err := f.service.resolveRouteWorkflowVersion(context.Background(), task, RouterAction{
		Kind:       RouterActionRunWorkflow,
		WorkflowID: "workflow-feature",
		VersionID:  "workflow-feature:v9",
	})
	if !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("err = %v, want ErrVersionNotFound; an explicit missing version must not fall back to latest", err)
	}
}
