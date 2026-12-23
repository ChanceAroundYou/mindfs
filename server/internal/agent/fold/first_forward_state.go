package fold

import (
	"sync"
	"time"
)

// FirstForwardRecord is the persisted, content-addressed identity of one
// first-forward compaction. Like CommitRecord it stores only metadata and the
// archive file name — never the tool output, command, arguments, or session
// key.
type FirstForwardRecord struct {
	TS            int64  `json:"ts"`
	Name          string `json:"name"`
	Category      string `json:"category"`
	OriginalBytes int    `json:"original_bytes"`
	CompactBytes  int    `json:"compact_bytes"`
	Lines         int    `json:"lines"`
}

// FirstForwardEntry is the live representation reused on later requests.
type FirstForwardEntry struct {
	Record  FirstForwardRecord
	Path    string
	Literal string
}

// FirstForwardState is the per-session Phase 3 record. It is distinct from
// Commits (historical folding) so the two policies never consume each other's
// candidates, while restoration follows the same archive-name identity rule.
type FirstForwardState struct {
	mu       sync.Mutex
	log      *FirstForwardLog
	entries  map[PointerCacheKey]FirstForwardEntry
	kept     map[PointerCacheKey]string
	restored map[string]FirstForwardRecord
}

func NewFirstForwardState(log *FirstForwardLog) *FirstForwardState {
	state := &FirstForwardState{
		log:      log,
		entries:  make(map[PointerCacheKey]FirstForwardEntry),
		kept:     make(map[PointerCacheKey]string),
		restored: make(map[string]FirstForwardRecord),
	}
	if log != nil {
		for _, record := range log.Load() {
			if record.Name != "" {
				state.restored[record.Name] = record
			}
		}
	}
	return state
}

func (s *FirstForwardState) Has(key PointerCacheKey) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entries[key]
	return ok
}

func (s *FirstForwardState) Lookup(key PointerCacheKey) (FirstForwardEntry, bool) {
	if s == nil {
		return FirstForwardEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	return entry, ok
}

// KeepReason reports a block already decided to stay verbatim, so repeated
// identical requests do not fall back through classification again.
func (s *FirstForwardState) KeepReason(key PointerCacheKey) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reason, ok := s.kept[key]
	return reason, ok
}

// Preserved reports whether key was deliberately kept verbatim because the
// content class must stay original (source/proof/research/uncertain/user
// request). Operational fallbacks (below threshold, archive failure) are not
// preserved and remain eligible for later historical folding.
func (s *FirstForwardState) Preserved(key PointerCacheKey) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reason, ok := s.kept[key]
	if !ok {
		return false
	}
	switch reason {
	case FirstForwardPreserveUser, FirstForwardPreserveSource, FirstForwardPreserveProof,
		FirstForwardPreserveResearch, FirstForwardPreserveError, FirstForwardPreserveReadback:
		return true
	}
	return false
}

func (s *FirstForwardState) Keep(key PointerCacheKey, reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.entries[key]; !ok {
		s.kept[key] = reason
	}
}

func (s *FirstForwardState) Commit(key PointerCacheKey, entry FirstForwardEntry) {
	if s == nil {
		return
	}
	s.mu.Lock()
	record := entry.Record
	delete(s.restored, record.Name)
	_, existed := s.entries[key]
	s.entries[key] = entry
	delete(s.kept, key)
	s.mu.Unlock()
	if !existed && s.log != nil {
		s.log.Append([]FirstForwardRecord{record})
	}
}

func (s *FirstForwardState) RestoredCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.restored)
}

func (s *FirstForwardState) RestoredRecord(name string) (FirstForwardRecord, bool) {
	if s == nil || name == "" {
		return FirstForwardRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.restored[name]
	return record, ok
}

func (s *FirstForwardState) AdoptRestored(key PointerCacheKey, entry FirstForwardEntry) bool {
	if s == nil || entry.Record.Name == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.restored[entry.Record.Name]; !ok {
		return false
	}
	delete(s.restored, entry.Record.Name)
	s.entries[key] = entry
	delete(s.kept, key)
	return true
}

func (s *FirstForwardState) DropUnrestored() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.restored) > 0 {
		s.restored = make(map[string]FirstForwardRecord)
	}
}

func (s *FirstForwardState) ProtectedNames() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[string]struct{}, len(s.entries)+len(s.restored))
	for _, entry := range s.entries {
		if entry.Record.Name != "" {
			seen[entry.Record.Name] = struct{}{}
		}
	}
	for name := range s.restored {
		seen[name] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	return out
}

// FirstForwardReadEvent is one read-back attempt against an archived original.
// It records only the archive file name and byte range — never file content.
type FirstForwardReadEvent struct {
	TS            int64  `json:"ts"`
	Archive       string `json:"archive"`
	Offset        int64  `json:"offset"`
	Limit         int64  `json:"limit"`
	Returned      int    `json:"returned"`
	Total         int64  `json:"total"`
	OK            bool   `json:"ok"`
	FailureReason string `json:"failure_reason,omitempty"`
}

// FirstForwardReadStats is the cumulative read-back ledger for one session.
type FirstForwardReadStats struct {
	Reads          int            `json:"reads"`
	Bytes          int64          `json:"bytes"`
	FullReads      int            `json:"full_reads"`
	RangeReads     int            `json:"range_reads"`
	Failures       int            `json:"failures"`
	FailureReasons map[string]int `json:"failure_reasons,omitempty"`
}

// Clone returns an independent snapshot, including the failure-reason map, so
// ledger rows and diagnostics never share mutable map state with a session
// that may still be recording reads.
func (s FirstForwardReadStats) Clone() FirstForwardReadStats {
	out := s
	if s.FailureReasons != nil {
		out.FailureReasons = make(map[string]int, len(s.FailureReasons))
		for k, v := range s.FailureReasons {
			out.FailureReasons[k] = v
		}
	}
	return out
}

func (s *FirstForwardReadStats) Add(event FirstForwardReadEvent) {
	s.Reads++
	if event.OK {
		s.Bytes += int64(event.Returned)
		if event.Offset == 0 && (event.Limit <= 0 || event.Limit >= event.Total) {
			s.FullReads++
		} else {
			s.RangeReads++
		}
		return
	}
	s.Failures++
	if event.FailureReason != "" {
		if s.FailureReasons == nil {
			s.FailureReasons = make(map[string]int)
		}
		s.FailureReasons[event.FailureReason]++
	}
}

func newFirstForwardReadEvent(name string, offset, limit int64, returned int, total int64, reason string) FirstForwardReadEvent {
	return FirstForwardReadEvent{
		TS:            time.Now().Unix(),
		Archive:       name,
		Offset:        offset,
		Limit:         limit,
		Returned:      returned,
		Total:         total,
		OK:            reason == "",
		FailureReason: reason,
	}
}
