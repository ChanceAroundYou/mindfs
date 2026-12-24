package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

// lifecycleTargetRecheck 是目标端实际启动前的复核：项目关联、负责人、
// 决定版本、委托代次/作用域、既有动作授权与已确认停止都在这里再核对一次。
// 它不签发许可，只拒绝不再满足条件的执行。
type lifecycleTargetRecheck struct {
	projects     *controlsync.ProjectMap
	owners       *controlsync.ProjectOwnerIndex
	kanban       *kanban.Service
	link         kanban.ProjectPrimaryLink
	now          func() time.Time
	primaryCheck func(context.Context, actionclass.GrantRecord, string) error
}

func newLifecycleTargetRecheck(
	projects *controlsync.ProjectMap,
	owners *controlsync.ProjectOwnerIndex,
	svc *kanban.Service,
	link kanban.ProjectPrimaryLink,
) *lifecycleTargetRecheck {
	return &lifecycleTargetRecheck{
		projects: projects, owners: owners, kanban: svc, link: link,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// Recheck 可直接挂到 actionclass.TargetGate.SetRecheck。
func (r *lifecycleTargetRecheck) Recheck(ctx context.Context, rec actionclass.GrantRecord) error {
	if r == nil || r.projects == nil || r.owners == nil || r.kanban == nil {
		return fmt.Errorf("%w: target recheck dependencies missing", actionclass.ErrGrantRecheck)
	}
	ref := controlsync.ProjectRef{
		ProjectID: rec.ProjectID, NodeID: rec.TargetNode, RootID: rec.RootID,
		RootInstance: rec.RootInstance, Revision: rec.Revision,
	}
	if err := r.projects.VerifyRef(ref); err != nil {
		return fmt.Errorf("%w: project ref: %v", actionclass.ErrGrantRecheck, err)
	}
	store, err := r.kanban.TaskStoreForRoot(ref.RootID)
	if err != nil {
		return fmt.Errorf("%w: task store unavailable", actionclass.ErrGrantRecheck)
	}
	own := kanban.NewProjectOwnership(store, ref.NodeID, r.link)
	if r.primaryCheck == nil && !own.PrimaryAvailable() {
		return fmt.Errorf("%w: primary link unavailable", actionclass.ErrGrantRecheck)
	}
	binding, ok, err := r.owners.Owner(ref.ProjectID)
	if err != nil || !ok || binding.NodeID != ref.NodeID || binding.RootID != ref.RootID ||
		binding.RootInstance != ref.RootInstance || binding.Revision != ref.Revision {
		return fmt.Errorf("%w: project owner binding missing or stale", actionclass.ErrGrantRecheck)
	}
	owner, found, err := own.ProjectOwner(ctx, ref.ProjectID)
	if err != nil || !found || owner.OwnerID != binding.OwnerID || owner.NodeID != ref.NodeID ||
		owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return fmt.Errorf("%w: local project owner missing or stale", actionclass.ErrGrantRecheck)
	}
	currentVersion, err := own.ProjectDecisionVersion(ctx, ref.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: decision version: %v", actionclass.ErrGrantRecheck, err)
	}
	if owner.DecisionVersion != currentVersion || rec.DecisionVersion != currentVersion {
		return fmt.Errorf("%w: decision version advanced", actionclass.ErrGrantStaleVersion)
	}
	if r.primaryCheck == nil {
		if err := r.checkLocalMandate(rec, currentVersion); err != nil {
			return err
		}
	}
	if err := own.CheckProjectActionScopes(ctx, ref, rec.ActionID, rec.Scopes); err != nil {
		if errors.Is(err, kanban.ErrProjectActionStopped) {
			return fmt.Errorf("%w: %v", actionclass.ErrGrantProhibited, err)
		}
		return fmt.Errorf("%w: %v", actionclass.ErrGrantRecheck, err)
	}
	if r.primaryCheck != nil {
		if rec.State == actionclass.GrantCancelled || rec.StopRequested {
			return actionclass.ErrGrantCancelled
		}
		return r.primaryCheck(ctx, rec, owner.OwnerID)
	}
	return nil
}
func (r *lifecycleTargetRecheck) checkLocalMandate(rec actionclass.GrantRecord, currentVersion int64) error {
	mandate, found, err := r.owners.WorkMandate(rec.ProjectID, rec.ActorID, rec.ActorRole, rec.MandateTaskID, rec.SessionKey)
	if err != nil {
		return fmt.Errorf("%w: mandate lookup: %v", actionclass.ErrGrantMandate, err)
	}
	if !found || mandate.Revoked || mandate.Generation <= 0 ||
		(!mandate.ExpiresAt.IsZero() && !r.now().Before(mandate.ExpiresAt)) {
		return fmt.Errorf("%w: mandate missing/revoked/expired", actionclass.ErrGrantMandate)
	}
	if mandate.Generation != rec.MandateGeneration || mandate.DecisionVersion != currentVersion {
		return fmt.Errorf("%w: mandate generation or decision version stale", actionclass.ErrGrantStaleVersion)
	}
	if mandate.Role != "" && rec.ActorRole != "" && mandate.Role != rec.ActorRole {
		return fmt.Errorf("%w: mandate role mismatch", actionclass.ErrGrantMandate)
	}
	for _, scope := range rec.Scopes {
		if !mandateHasScope(mandate.Scopes, scope) {
			return fmt.Errorf("%w: mandate lacks scope %q", actionclass.ErrGrantMandate, scope)
		}
	}
	return nil
}

func mandateHasScope(scopes []string, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	for _, scope := range scopes {
		if scope == want || scope == "*" {
			return true
		}
	}
	return false
}
