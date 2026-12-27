package kanban

import (
	"context"
)

// Legacy timed registrations retain their stored identity. Only the current
// authenticated workspace owner can exercise its independent owner authority.
func (s *Service) legacyProjectOwnerAccess(ctx context.Context, main ProjectContext, pilot *ProjectDialogActionPilot) bool {
	if s == nil || pilot == nil || pilot.ownerRevision != 0 || pilot.revision() <= 0 || pilot.ActorID == "" || pilot.ActorID != s.ApprovalUser() {
		return false
	}
	source, ok := s.projectDialogReadGrantSource().(interface {
		ProjectOwnerAccess(context.Context, ProjectContext, string) bool
	})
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
		return revision > 0 || (pilot.ownerRevision > 0 && !pilot.injected && pilot.ExpiresAt.IsZero())
	}
	return revision < 0 && pilot.ownerRevision == 0 && revision == -pilot.revision() && s.legacyProjectOwnerAccess(ctx, main, pilot)
}
