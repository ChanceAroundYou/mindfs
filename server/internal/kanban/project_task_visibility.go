package kanban

// Project tools must filter before ordering and pagination. An old unbound
// task is readable only if this is the root's sole project and there is no
// prior task assignment. Reading it does not make it executable.
const visibleTasksCTE = `WITH visible_tasks AS (
 SELECT t.* FROM tasks t
 JOIN project_contexts m ON m.root_id=t.root_id AND m.context_key='project-main' AND m.task_id=''
 JOIN project_owners o USING(project_id,owner_id,node_id,root_id,root_instance,revision)
 WHERE m.project_id=? AND m.owner_id=? AND m.node_id=? AND m.root_instance=? AND m.revision=?
 AND NOT EXISTS (SELECT 1 FROM project_contexts x WHERE x.root_id=t.root_id AND x.task_id=t.id
 AND (x.project_id<>m.project_id OR x.owner_id<>m.owner_id OR x.node_id<>m.node_id OR x.root_instance<>m.root_instance
 OR x.revision<>m.revision OR x.context_key<>'task-'||t.id))
 AND (EXISTS (SELECT 1 FROM project_contexts c WHERE c.root_id=t.root_id AND c.task_id=t.id AND c.project_id=m.project_id)
 OR (NOT EXISTS (SELECT 1 FROM project_contexts y WHERE y.root_id=t.root_id AND y.project_id<>m.project_id)
 AND NOT EXISTS(SELECT 1 FROM project_route_history h WHERE h.root_id=t.root_id AND h.task_id=t.id)
 AND NOT EXISTS(SELECT 1 FROM project_task_cutover_claims a WHERE a.root_id=t.root_id AND a.task_id=t.id)))
) `

func scopedTaskArgs(main ProjectContext, args []any) []any {
	return append([]any{main.ProjectID, main.OwnerID, main.NodeID, main.Ref.RootInstance, main.Ref.Revision}, args...)
}
