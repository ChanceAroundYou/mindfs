package kanban

import (
	"context"
)

type projectOwnerAccessSource interface {
	ProjectOwnerAccess(context.Context, ProjectContext, string) bool
}

// A persistent registration identifies the task, not the current account.
// A workspace with a live owner index must still honor explicit revocation.
func (s *Service) currentProjectOwner(ctx context.Context, main ProjectContext, pilot *ProjectDialogActionPilot) bool {
	source := s.projectDialogReadGrantSource()
	if source == nil {
		return true // Standalone service, local registration only.
	}
	owners, ok := source.(projectOwnerAccessSource)
	return ok && owners.ProjectOwnerAccess(ctx, main, pilot.ActorID)
}

// Legacy timed registrations retain their stored identity. Only the current
// authenticated workspace owner can exercise its independent owner authority.
func (s *Service) legacyProjectOwnerAccess(ctx context.Context, main ProjectContext, pilot *ProjectDialogActionPilot) bool {
	if s == nil || pilot == nil || pilot.ownerRevision != 0 || pilot.revision() <= 0 || pilot.ActorID == "" || pilot.ActorID != s.ApprovalUser() {
		return false
	}
	source, ok := s.projectDialogReadGrantSource().(projectOwnerAccessSource)
	return ok && source.ProjectOwnerAccess(ctx, main, pilot.ActorID)
}

func (t *ProjectContextTurn) legacyOwnerAccess(ctx context.Context, pilot *ProjectDialogActionPilot) bool {
	if t == nil || t.holder == nil || t.holder.service == nil {
		return false
	}
	s := t.holder.service
	main, found, err := s.ResolveProjectContext(ctx, t.RootID, t.ProjectID, ProjectMainContextKey)
	return err == nil && found && s.legacyProjectOwnerAccess(ctx, main, pilot)
}

func (s *Service) projectOwnerRevision(ctx context.Context, main ProjectContext, pilot *ProjectDialogActionPilot) int64 {
	if s.legacyProjectOwnerAccess(ctx, main, pilot) {
		return -pilot.revision()
	}
	return pilot.revision()
}

func (s *Service) projectIntentRevisionMatches(ctx context.Context, main ProjectContext, pilot *ProjectDialogActionPilot, revision int64) bool {
	if pilot == nil || !projectActionGrantCurrent(revision) {
		return false
	}
	if revision == pilot.revision() {
		return revision > 0 || (pilot.ownerRevision > 0 && !pilot.injected && pilot.ExpiresAt.IsZero() && s.currentProjectOwner(ctx, main, pilot))
	}
	// A legacy in-flight approval retains its signed original revision only for
	// its original actor and binding. New proposals always use the native revision.
	if pilot.ownerRevision > 0 && pilot.ActorID == s.ApprovalUser() && s.currentProjectOwner(ctx, main, pilot) {
		store, err := s.taskStore(main.RootID)
		if err != nil {
			return false
		}
		var ok bool
		err = store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_route_history
 WHERE root_id=? AND project_id=? AND task_id=? AND root_instance=? AND revision=? AND generation=?
 AND receipt_revision=0 AND legacy_actor=? AND stopped=0 AND legacy_expiry>0 AND (legacy_expiry=? OR -legacy_expiry=?))`,
			main.RootID, main.ProjectID, pilot.TaskID, main.RootInstance, main.Revision, pilot.CutoverGeneration, pilot.ActorID, revision, revision).Scan(&ok)
		return err == nil && ok
	}
	return revision < 0 && pilot.ownerRevision == 0 && revision == -pilot.revision() && s.legacyProjectOwnerAccess(ctx, main, pilot)
}
