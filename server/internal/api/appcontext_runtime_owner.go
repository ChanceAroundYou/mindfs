package api

import (
	"context"

	"mindfs/internal/runtimecap"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
)

// ResolveRuntimeOwner discovers a project contact, not a task execution grant.
func (s *AppContext) ResolveRuntimeOwner(ctx context.Context, id agentgw.CallerIdentity) (usecase.RuntimeOwner, error) {
	if s == nil || s.Kanban == nil || id.Role != agentgw.RoleWorker || id.RootID == "" {
		return usecase.RuntimeOwner{}, runtimecap.ErrOwnerUnknown
	}
	main, ok := s.Kanban.ProjectContact(ctx, id.RootID)
	if !ok {
		return usecase.RuntimeOwner{}, runtimecap.ErrOwnerUnknown
	}
	return usecase.RuntimeOwner{OwnerID: main.OwnerID, OwnerRole: "router", RootID: id.RootID}, nil
}
