package kanban

func (rs *RouterService) agent() RouterAgent {
	if rs == nil || rs.service == nil {
		return nil
	}
	rs.service.mu.Lock()
	defer rs.service.mu.Unlock()
	return rs.service.routerAgent
}

func (rs *RouterService) taskStore() *TaskStore {
	if rs == nil || rs.service == nil {
		return nil
	}
	store, err := rs.service.taskStore(rs.rootID)
	if err != nil {
		return nil
	}
	return store
}
