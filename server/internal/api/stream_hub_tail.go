package api

import "time"

// Notify viewers only after the new blocks are readable. This is an
// invalidation, not a new execution or a second completion.
func (h *StreamHub) tailNotifier(rootID, key string) func(int, string, time.Time) {
	return func(seq int, turn string, at time.Time) {
		response := WSResponse{Type: "session.tail.updated", Payload: map[string]any{
			"root_id": rootID, "session_key": key, "seq": seq, "turn_id": turn, "updated_at": at.UTC(),
		}}
		for _, id := range h.GetSessionClientIDs(key, false) {
			h.SendToClient(id, response)
		}
	}
}
