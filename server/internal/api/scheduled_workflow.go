package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/scheduled"
)

// Both scheduler composition paths call SetWorkflowRunner(app); the same
// adapter must therefore satisfy the save-time validator interface.
var _ scheduled.WorkflowValidator = (*AppContext)(nil)

// ValidateSavedWorkflow is the scheduler-facing check for a pinned saved
// workflow version. It resolves published versions only and never executes a
// graph, so it can run before a scheduled task is persisted.
func (s *AppContext) ValidateSavedWorkflow(ctx context.Context, workflowID, versionID string) error {
	_, err := s.resolveSavedWorkflowVersion(ctx, workflowID, versionID)
	return err
}

func (s *AppContext) resolveSavedWorkflowVersion(ctx context.Context, workflowID, versionID string) (kanban.WorkflowVersion, error) {
	if s == nil || s.Kanban == nil || s.Kanban.Workflows == nil {
		return kanban.WorkflowVersion{}, errors.New("saved workflow service not configured")
	}
	workflowID = strings.TrimSpace(workflowID)
	versionID = strings.TrimSpace(versionID)
	if workflowID == "" {
		return kanban.WorkflowVersion{}, errors.New("workflow_id required")
	}
	if versionID == "" {
		return kanban.WorkflowVersion{}, errors.New("workflow_version_id required: scheduled tasks must pin a published workflow version")
	}
	version, err := s.Kanban.Workflows.GetVersion(ctx, versionID)
	if err != nil {
		return kanban.WorkflowVersion{}, fmt.Errorf("workflow version %q is not published: %w", versionID, err)
	}
	if strings.TrimSpace(version.WorkflowID) != workflowID {
		return kanban.WorkflowVersion{}, fmt.Errorf("workflow version %q belongs to workflow %q, not %q", versionID, strings.TrimSpace(version.WorkflowID), workflowID)
	}
	return version, nil
}

// RunSavedWorkflow is the scheduler adapter. It resolves only a published
// WorkflowVersion, creates a workflow-backed task, and wakes that Run. There is
// deliberately no graph argument, so scheduled execution cannot create an
// ad-hoc/dynamic graph.
func (s *AppContext) RunSavedWorkflow(ctx context.Context, rootID, workflowID, versionID string) error {
	_, err := s.resolveSavedWorkflowVersion(ctx, workflowID, versionID)
	if err != nil {
		return err
	}
	detail, err := s.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootID, Name: "scheduled:" + workflowID})
	if err != nil {
		return err
	}
	if _, _, err := s.Kanban.MigrateTaskToWorkflowRun(ctx, rootID, detail.Task.ID, versionID, "scheduled"); err != nil {
		return err
	}
	_, err = s.Kanban.RunNow(ctx, kanban.MoveInput{RootID: rootID, TaskID: detail.Task.ID, Reason: "scheduled_workflow"})
	return err
}
