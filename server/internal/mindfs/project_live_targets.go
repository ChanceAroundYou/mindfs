package mindfs

import "context"

// projectTarget retains the captured binding for existing targets so revocation
// or a binding change is reported as stale rather than silently refreshed.
func (t *ProjectContextTurn) projectTarget(ctx context.Context, id string) *ProjectDialogActionPilot {
	if t == nil || id == "" {
		return nil
	}
	if p := t.dialogTargets[id]; p != nil {
		return p
	}
	if t.dialogPilot != nil && t.dialogPilot.TaskID == id {
		return t.dialogPilot
	}
	if !t.liveProjectTargets || t.holder == nil || t.holder.service == nil || t.holder.taskStore() == nil {
		return nil
	}
	svc, store := t.holder.service, t.holder.taskStore()
	main := projectDialogMainBinding(t)
	p := svc.taskPilot(t.RootID, id)
	if p == nil || !durableDispositionTarget(p) {
		return nil
	}
	if _, err := validateProjectDialogActionTarget(ctx, store, svc, p, main, id); err != nil {
		return nil
	}
	if err := verifyStoredProjectBinding(ctx, store, main.Ref, main.OwnerID, id); err != nil {
		return nil
	}
	return p
}

func (t *ProjectContextTurn) projectTargets(ctx context.Context) map[string]*ProjectDialogActionPilot {
	targets := make(map[string]*ProjectDialogActionPilot)
	if t == nil {
		return targets
	}
	for id, p := range t.dialogTargets {
		targets[id] = p
	}
	if t.dialogPilot != nil {
		if _, exists := targets[t.dialogPilot.TaskID]; !exists {
			targets[t.dialogPilot.TaskID] = t.dialogPilot
		}
	}
	if t.liveProjectTargets && t.holder != nil && t.holder.service != nil {
		for _, id := range t.holder.service.pilotTasks(ctx, t.RootID) {
			if _, exists := targets[id]; !exists {
				if p := t.projectTarget(ctx, id); p != nil {
					targets[id] = p
				}
			}
		}
	}
	return targets
}

// LiveProjectOwner checks the original account and the current project grant.
// It does not grant access to delegated, task-only or unbound turns.
func (t *ProjectContextTurn) LiveProjectOwner(ctx context.Context) bool {
	if t == nil || ctx.Err() != nil || t.ContextKey != ProjectMainContextKey || t.TaskID != "" {
		return false
	}
	t.mu.RLock()
	check, done := t.ownerCheck, t.done
	t.mu.RUnlock()
	if check == nil || done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return check() == nil
	}
}
