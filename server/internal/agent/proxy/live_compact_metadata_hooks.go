package proxy

import "mindfs/server/internal/agent/fold"

func (r foldResult) firstForwardBlocks() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.NewBlocks
}

func (r foldResult) firstForwardReused() int {
	if r.firstForward == nil {
		return 0
	}
	return r.firstForward.ReusedBlocks
}

func (s *Server) firstForwardReadStats(token string) fold.FirstForwardReadStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.sessions[token]; ok {
		return st.firstForwardReads.Clone()
	}
	return fold.FirstForwardReadStats{}
}
