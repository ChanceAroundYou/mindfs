package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// CreatedAt 来自目录登记，刷新和改显示名都不变。删除后同名重登不能继承旧试点。
const pilotRootPrefix = "pilot-root-"

func pilotRootInstance(node string, root fs.RootInfo) string {
	raw, _ := json.Marshal([]string{node, root.ID, root.RootPath, root.CreatedAt.UTC().String()})
	return fmt.Sprintf("%s%x", pilotRootPrefix, sha256.Sum256(raw))
}

func pilotRootMatches(node string, root fs.RootInfo, ref controlsync.ProjectRef) bool {
	// 既有映射的实例号由原登记方维护，不重新派生。
	return ref.NodeID == node && ref.RootID == root.ID && (!strings.HasPrefix(ref.RootInstance, pilotRootPrefix) || ref.RootInstance == pilotRootInstance(node, root))
}

// 首次启用只建项目身份和上下文。读委托、冻结、移交及试点登记仍是独立操作。
// 预检和持锁的 POST 各自从服务端重建快照，客户端不能选择项目、负责人或根实例。
func (src *projectDialogReadGrantSource) initialPilotSnapshot(ctx context.Context, ws *api.AppContext, store *kanban.TaskStore, root fs.RootInfo, p kanban.ProjectPilotPreflight) (api.PilotSnapshot, error) {
	var v api.PilotSnapshot
	blocked := errors.New("project pilot initialization unavailable")
	if root.CreatedAt.IsZero() || p.OwnerRecorded || p.Generation != 0 || p.Owner != kanban.ProjectCutoverSideLegacy || p.Phase != kanban.ProjectCutoverPhaseActive || p.UnresolvedClaims != 0 || p.ExplicitPilot {
		return v, blocked
	}
	task, err := store.GetTask(ctx, p.TaskID)
	if err != nil || task.RootID != root.ID || task.ArchivedAt != "" || (task.Status != kanban.StatusPending && task.Status != kanban.StatusRunning) {
		return v, blocked
	}
	node := src.localNodeID
	ref, mapped, err := src.projects.Resolve(node, root.ID)
	if err != nil || (!mapped && src.projects.HasProjectHistory(node, root.ID)) {
		return v, blocked
	}
	instance := pilotRootInstance(node, root)
	ownerID := kanban.ProjectMainContextKey
	var main kanban.ProjectContext
	if mapped {
		if !pilotRootMatches(node, root, ref) {
			return v, blocked
		}
		owner, hasOwner, err := src.owners.Owner(ref.ProjectID)
		if err != nil {
			return v, err
		}
		if hasOwner {
			if owner.NodeID != node || owner.RootID != root.ID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision || owner.OwnerID == "" {
				return v, blocked
			}
			ownerID = owner.OwnerID
		}
		existing, found, err := ws.Kanban.ResolveProjectContext(ctx, root.ID, ref.ProjectID, kanban.ProjectMainContextKey)
		if err != nil {
			return v, err
		}
		if found {
			if !hasOwner || existing.Ref != ref || existing.OwnerID != ownerID || existing.TaskID != "" {
				return v, blocked
			}
			main = existing
		}
	}
	raw, err := json.Marshal([]any{"initialize", ws.RuntimeUserID(), instance, ref, ownerID, main, p.TaskID, task.CreatedAt})
	if err != nil {
		return v, err
	}
	v.Token = fmt.Sprintf("%x", sha256.Sum256(raw))
	v.Initialize = func(ctx context.Context) error {
		current, ok := ws.Dirs.Get(root.ID)
		if !ok || pilotRootInstance(node, current) != instance {
			return blocked
		}
		target := ref
		if !mapped {
			var err error
			target, err = src.projects.RegisterRoot(controlsync.RootObservation{NodeID: node, RootID: root.ID, RootInstance: instance, Name: root.Name})
			if err != nil {
				return err
			}
		}
		// 先建主对话，再绑定任务。中断后重读已落盘的映射和主对话，续做缺失步骤。
		ensure := func(key string) error {
			_, err := ws.Kanban.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root.ID, Ref: target, ContextKey: key, OwnerID: ownerID})
			return err
		}
		if main.ProjectID == "" {
			if err := ensure(kanban.ProjectMainContextKey); err != nil {
				return err
			}
		}
		if err := ensure(kanban.ProjectTaskContextKey(p.TaskID)); err != nil {
			return err
		}
		post, err := ws.Kanban.ProjectPilotPreflight(ctx, root.ID, p.TaskID)
		if err != nil || !post.MainSameGeneration || post.OwnerRecorded || post.Owner != kanban.ProjectCutoverSideLegacy {
			return blocked
		}
		return nil
	}
	return v, nil
}
