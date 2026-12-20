package kanban

// 迁移兼容：未完成 S13 的目标库仍使用旧表名，迁移演练的夹具也按旧库构造。
// 新库（不存在旧表）直接使用 runflows / runflow_nodes。

func (s *TaskStore) hasTable(name string) bool {
	var found string
	err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found)
	return err == nil && found == name
}

func (s *TaskStore) hasLegacyRunflowSchema() bool {
	return s.hasTable("workflow_runs") || s.hasTable("workflow_node_runs")
}

func (s *TaskStore) runflowsTable() string {
	if s.hasLegacyRunflowSchema() {
		return "workflow_runs"
	}
	return "runflows"
}

func (s *TaskStore) runflowNodesTable() string {
	if s.hasLegacyRunflowSchema() {
		return "workflow_node_runs"
	}
	return "runflow_nodes"
}

func (s *TaskStore) runflowEventsTable() string {
	if s.hasLegacyRunflowSchema() {
		return "workflow_run_events"
	}
	return "runflow_events"
}
