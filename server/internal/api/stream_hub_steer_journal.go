package api

import (
	"log"
	"slices"

	"mindfs/server/internal/session"
)

func (s *AppContext) loadChatSteerNotices(root, key string) ([]session.ChatSteerJournalRecord, error) {
	if root == "" || key == "" {
		return nil, nil
	}
	manager, err := s.GetSessionManager(root)
	if err != nil {
		return nil, err
	}
	return manager.ListChatSteerNotices(key)
}

func (h *StreamHub) readSteerNotices(root, key string) []session.ChatSteerJournalRecord {
	if h.loadSteerNotices == nil || root == "" || key == "" {
		return nil
	}
	records, err := h.loadSteerNotices(root, key)
	if err != nil {
		log.Printf("[steer] load notices root=%s session=%s: %v", root, key, err)
		return nil
	}
	return records
}

func mergeSteerNotices(queue []QueuedUserMessage, records []session.ChatSteerJournalRecord) []QueuedUserMessage {
	seen := make(map[string]bool, len(queue))
	for _, q := range queue {
		seen[q.ID] = true
	}
	for _, r := range records {
		if !seen[r.QueueID] {
			queue = append(queue, QueuedUserMessage{ID: r.QueueID, SteerState: r.State, Placement: &SteerPlacement{UserSeq: r.UserSeq, MindFSID: r.MindFSID}, PendingUserMessage: PendingUserMessage{Content: r.Content}})
			seen[r.QueueID] = true
		}
	}
	return queue
}

func (h *WSHandler) startSteerJournal(root, key string, q QueuedUserMessage) (func(string), error) {
	hub := h.AppContext.GetSessionStreamHub()
	hub.steerJournalMu.Lock()
	defer hub.steerJournalMu.Unlock()
	manager, err := h.AppContext.GetSessionManager(root)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, session.ErrChatSteerStoreUnavailable
	}
	err = manager.BeginChatSteer(session.ChatSteerJournalRecord{SessionKey: key, QueueID: q.ID, Content: q.Content, UserSeq: q.steer.seq, MindFSID: q.steer.turn})
	if err != nil {
		return nil, err
	}
	return func(status string) {
		hub.steerJournalMu.Lock()
		defer hub.steerJournalMu.Unlock()
		var err error
		switch status {
		case "confirmed", "sent", "agy_sent", "rejected":
			err = manager.ClearChatSteer(key, q.ID)
		case "record_failed":
			err = manager.SetChatSteerOutcome(key, q.ID, "record_failed")
		default:
			err = manager.SetChatSteerOutcome(key, q.ID, "unknown")
		}
		if err != nil {
			log.Printf("[steer] update journal root=%s session=%s queue=%s: %v", root, key, q.ID, err)
		}
	}, nil
}

func (h *WSHandler) removeQueuedWithJournal(root, key, id string) ([]QueuedUserMessage, error) {
	hub := h.AppContext.GetSessionStreamHub()
	hub.steerJournalMu.Lock()
	defer hub.steerJournalMu.Unlock()
	hub.mu.RLock()
	state := hub.pendingSessions[key]
	inFlight := false
	wrongRoot := state != nil && state.RootID != root
	if state != nil && !wrongRoot {
		pending := func(item QueuedUserMessage) bool {
			return item.ID == id && (item.SteerState == "sending" || item.SteerState == "sent")
		}
		inFlight = slices.ContainsFunc(state.Queue, pending) || slices.ContainsFunc(state.steerNotices, pending)
	}
	hub.mu.RUnlock()
	if wrongRoot || inFlight {
		return nil, nil
	}
	manager, err := h.AppContext.GetSessionManager(root)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, session.ErrChatSteerStoreUnavailable
	}
	if err := manager.ClearChatSteer(key, id); err != nil {
		return nil, err
	}
	return hub.RemoveQueuedSessionMessage(key, id), nil
}
