package kanban

func (s *Service) broadcastActivityUpdated(activity *TaskActivity, changes map[string]any) {
	s.mu.Lock()
	b := s.activityBroadcaster
	s.mu.Unlock()
	if b != nil && activity != nil {
		b.ActivityUpdated(activity, changes)
	}
}
