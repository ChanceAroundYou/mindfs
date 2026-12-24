package api

import (
	"errors"

	"mindfs/server/internal/controlsync"
	projectref "mindfs/server/internal/controlsync/projectref"
)

// ProjectOwnerIndexAdapter 把控制端 ProjectMap + ProjectOwnerIndex 适配成
// kanban.ProjectOwnerIndexPort（G-WTQ 2a）。主线装配时注入
// Service.SetProjectOwnerIndexPort；未注入时本地归属表仍保证 project_id 唯一负责人。
type ProjectOwnerIndexAdapter struct {
	Map   *controlsync.ProjectMap
	Index *controlsync.ProjectOwnerIndex
}

func (a *ProjectOwnerIndexAdapter) AssignProjectOwner(ref projectref.ProjectRef, ownerID string) error {
	if a == nil || a.Map == nil || a.Index == nil {
		return errors.New("project owner index adapter not configured")
	}
	_, err := a.Index.AssignOwner(a.Map, ref, ownerID)
	return err
}

func (a *ProjectOwnerIndexAdapter) BindProjectContext(ref projectref.ProjectRef, contextKey string) error {
	if a == nil || a.Map == nil || a.Index == nil {
		return errors.New("project owner index adapter not configured")
	}
	_, err := a.Index.BindWorkContext(a.Map, ref, contextKey)
	return err
}
