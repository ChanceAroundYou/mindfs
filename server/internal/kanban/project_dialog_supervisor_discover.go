package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

func sameProjectDialogBinding(a, b ProjectContext) bool {
	return a.ProjectID == b.ProjectID && a.NodeID == b.NodeID && a.RootID == b.RootID &&
		a.RootInstance == b.RootInstance && a.Revision == b.Revision &&
		a.OwnerID == b.OwnerID && a.ContextKey == b.ContextKey &&
		a.TaskID == b.TaskID && a.SessionKey == b.SessionKey
}

func projectDialogSupervisorGrantReady(grant *ProjectDialogReadGrant) bool {
	if grant == nil || strings.TrimSpace(grant.ActorID) == "" ||
		strings.TrimSpace(grant.RootPath) == "" || strings.TrimSpace(grant.ProjectID) == "" ||
		strings.TrimSpace(grant.RootInstance) == "" {
		return false
	}
	if !grant.ExpiresAt.IsZero() && !time.Now().UTC().Before(grant.ExpiresAt.UTC()) {
		return false
	}
	return grant.Capability.validated() == nil
}

func (sup *projectDialogSupervisor) stopWithoutGrant() {
	sup.mu.Lock()
	defer sup.mu.Unlock()
	for key, e := range sup.entries {
		if e.cancel != nil {
			if !e.stopping {
				e.stopping = true
				e.cancel()
			}
			e.desired = nil
			e.deleteAfterStop = true
			continue
		}
		delete(sup.entries, key)
	}
}

// discover 只读取 project_owners 与 project_contexts 一致的权威主上下文；
// 单个根扫描失败只标记该根，reconcile 保留其已有循环不误清。
func (sup *projectDialogSupervisor) discover(ctx context.Context) (map[projectDialogSupervisorKey]projectDialogDesired, map[string]bool) {
	desired := map[projectDialogSupervisorKey]projectDialogDesired{}
	failedRoots := map[string]bool{}
	if sup.svc.Roots == nil {
		return desired, failedRoots
	}
	for _, root := range sup.svc.Roots.ListRoots() {
		rootID := strings.TrimSpace(root.ID)
		if rootID == "" {
			continue
		}
		if ctx.Err() != nil {
			failedRoots[rootID] = true
			continue
		}
		store, err := sup.svc.taskStore(rootID)
		if err != nil {
			log.Printf("[project-dialog] supervisor.scan root=%s err=%v", rootID, err)
			failedRoots[rootID] = true
			continue
		}
		if err := ensureProjectContextSchema(ctx, store.db); err != nil {
			log.Printf("[project-dialog] supervisor.schema root=%s err=%v", rootID, err)
			failedRoots[rootID] = true
			continue
		}
		rows, err := store.db.QueryContext(ctx, `
SELECT c.project_id, c.context_key, c.owner_id, c.node_id, c.root_id,
       c.root_instance, c.revision, c.task_id, c.session_key
FROM project_contexts c
JOIN project_owners o ON o.project_id = c.project_id
WHERE c.root_id = ? AND c.context_key = ? AND c.task_id = ''
  AND o.owner_id = c.owner_id AND o.node_id = c.node_id
  AND o.root_id = c.root_id AND o.root_instance = c.root_instance
  AND o.revision = c.revision
ORDER BY c.project_id`, rootID, ProjectMainContextKey)
		if err != nil {
			log.Printf("[project-dialog] supervisor.query root=%s err=%v", rootID, err)
			failedRoots[rootID] = true
			continue
		}
		var contexts []ProjectContext
		for rows.Next() {
			var c ProjectContext
			if err := rows.Scan(&c.ProjectID, &c.ContextKey, &c.OwnerID, &c.NodeID, &c.RootID,
				&c.RootInstance, &c.Revision, &c.TaskID, &c.SessionKey); err != nil {
				failedRoots[rootID] = true
				break
			}
			c.Ref = projectref.ProjectRef{
				ProjectID: c.ProjectID, NodeID: c.NodeID, RootID: c.RootID,
				RootInstance: c.RootInstance, Revision: c.Revision,
			}
			if authoritativeMainContext(c, rootID) {
				contexts = append(contexts, c)
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("[project-dialog] supervisor.rows root=%s err=%v", rootID, err)
			failedRoots[rootID] = true
		}
		rows.Close()
		// 授权来源可能再查本地归属库；必须先释放当前根库查询游标，避免单连接池自锁。
		for _, c := range contexts {
			key := projectDialogSupervisorKey{rootID: rootID, projectID: c.ProjectID, contextKey: c.ContextKey}
			desired[key] = projectDialogDesired{context: c, authErr: sup.authorize(c)}
		}
	}
	return desired, failedRoots
}

func authoritativeMainContext(c ProjectContext, rootID string) bool {
	if c.ContextKey != ProjectMainContextKey || c.TaskID != "" || c.Revision < 1 ||
		c.ProjectID == "" || c.OwnerID == "" || c.NodeID == "" || c.RootID != rootID ||
		strings.TrimSpace(c.ProjectID) != c.ProjectID || strings.TrimSpace(c.NodeID) != c.NodeID ||
		strings.TrimSpace(c.RootInstance) != c.RootInstance {
		return false
	}
	if err := validateProjectRef(c.Ref); err != nil {
		return false
	}
	return c.SessionKey == RouterSessionKeyForProjectContext(c.ProjectID, c.ContextKey)
}

func (sup *projectDialogSupervisor) authorize(c ProjectContext) error {
	mode := sup.svc.RouterConfig().ModeForRoot(c.RootID)
	if mode != RouterModeRoute && mode != RouterModeCoordinate {
		// Legacy off must not turn an implicit, normalized node default into an
		// enabled project. Only this binding's explicit selection enables it.
		store, err := sup.svc.taskStore(c.RootID)
		if err != nil {
			return err
		}
		var agent string
		err = store.db.QueryRowContext(sup.ctx, `SELECT agent FROM project_router_selection
 WHERE node_id=? AND root_id=? AND project_id=? AND root_instance=? AND revision=?`,
			c.NodeID, c.RootID, c.ProjectID, c.RootInstance, c.Revision).Scan(&agent)
		if errors.Is(err, sql.ErrNoRows) || err == nil && agent != "claude" && agent != "codex" {
			return fmt.Errorf("%w: project router selection required", ErrRouterReadDisabled)
		}
		if err != nil {
			return err
		}
	}
	if agent := sup.svc.ProjectRouterConfig(c.Ref).Agent; agent != "claude" && agent != "codex" {
		return fmt.Errorf("%w: project router unavailable", ErrRouterReadDisabled)
	}
	var grant *ProjectDialogReadGrant
	var rootPath string
	if sup.svc.projectDialogReadGrantSource() != nil {
		root, err := sup.svc.Roots.GetRoot(c.RootID)
		if err != nil {
			return err
		}
		rootPath = root.RootPath
		req := sup.svc.projectDialogReadGrantRequest(c, rootPath)
		grant, err = sup.svc.resolveProjectDialogReadGrant(sup.ctx, req)
		if err != nil {
			return err
		}
	} else {
		grant = sup.svc.projectDialogReadGrant()
		if grant == nil {
			return fmt.Errorf("%w: project dialog read grant required", ErrRouterReadUnauthorized)
		}
	}
	if !projectDialogReadGrantMatches(*grant, c.ProjectID, c.Ref) {
		return fmt.Errorf("%w: project dialog read grant does not match", ErrRouterReadUnauthorized)
	}
	if !grant.ExpiresAt.IsZero() && !time.Now().UTC().Before(grant.ExpiresAt.UTC()) {
		return fmt.Errorf("%w: project dialog read grant expired", ErrRouterReadUnauthorized)
	}
	if rootPath == "" {
		root, err := sup.svc.Roots.GetRoot(c.RootID)
		if err != nil {
			return err
		}
		rootPath = root.RootPath
	}
	if filepath.Clean(rootPath) != filepath.Clean(strings.TrimSpace(grant.RootPath)) {
		return ErrRouterReadCrossProject
	}
	boundary := &RouterReadBoundary{
		Authorization: RouterReadAuthorization{
			Authorized: true, ExpiresAt: grant.ExpiresAt, ActorID: grant.ActorID,
			ProjectID: c.ProjectID, RootID: c.RootID, RootPath: grant.RootPath,
		},
		Capability: grant.Capability,
	}
	if _, err := boundary.authorizeProjectRoot(); err != nil {
		return err
	}
	return nil
}
