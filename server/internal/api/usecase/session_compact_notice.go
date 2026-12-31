package usecase

import agenttypes "mindfs/server/internal/agent/types"

// Claude uses auto/manual (and older notices omit status) for completed boundaries.
// Codex uses running for both started and updated items.
func completedCompactNotice(update agenttypes.Event) (agenttypes.CompactNotice, bool) {
	notice, ok := update.Data.(agenttypes.CompactNotice)
	return notice, update.Type == agenttypes.EventTypeCompact && ok && notice.Status != "running"
}
