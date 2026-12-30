package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mindfs/server/internal/agent/fold"
)

// Context read-back endpoint.
//
// The first-forward pointer names a content-addressed archive and a byte-range
// read-back URL. The endpoint is deliberately small: it serves only archives
// owned by the requesting session/context (commits + first-forward records),
// accepts only canonical archive base names under the store directory, and
// records counts/ranges/failure reasons without ever logging content.

func (s *Server) isContextReadPath(remainder string) bool {
	return remainder == "/context/read" || strings.HasSuffix(remainder, "/context/read")
}

func (s *Server) handleProxiedContextRead(w http.ResponseWriter, r *http.Request, token string) {
	stateKey := token
	s.mu.Lock()
	st, ok := s.sessions[token]
	harness := ""
	if ok && (st.agyNative || st.transport != nil && st.transport.agyNative) {
		s.mu.Unlock()
		writeReadError(w, http.StatusForbidden, "unknown_session")
		return
	}
	if ok {
		harness = st.harness
	}
	s.mu.Unlock()
	if ok && harness == harnessAntigravity {
		ids := r.URL.Query()["conversation_id"]
		if len(ids) != 1 || !validConversationID(ids[0]) {
			writeReadError(w, http.StatusForbidden, "unknown_session")
			return
		}
		stateKey = antigravityConversationStateKey(token, ids[0])
	}
	conversation := s.cacheSampleOwner(stateKey)
	if conversation == nil || st == nil || (conversation != st && conversation.transport != st) {
		writeReadError(w, http.StatusForbidden, "unknown_session")
		return
	}
	s.handleContextRead(w, r, stateKey, conversation)
}

func (s *Server) handleProviderContextRead(w http.ResponseWriter, r *http.Request) {
	threadID := providerThreadID(r)
	if threadID == "" {
		writeReadError(w, http.StatusForbidden, "thread_required")
		return
	}
	key := threadStateKey(threadID)
	s.mu.Lock()
	owner, known := s.sessions[key]
	s.mu.Unlock()
	if !known {
		writeReadError(w, http.StatusForbidden, "unknown_thread")
		return
	}
	s.handleContextRead(w, r, key, owner)
}

func (s *Server) handleContextRead(w http.ResponseWriter, r *http.Request, stateKey string, owner *sessionState) {
	if r.Method != http.MethodGet {
		writeReadError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	owner.foldMu.Lock()
	if s.cacheSampleOwner(stateKey) != owner || owner.turnArchive != nil {
		owner.foldMu.Unlock()
		writeReadError(w, http.StatusForbidden, "unknown_session")
		return
	}
	defer func() {
		if owner != nil {
			owner.foldMu.Unlock()
		}
	}()
	query := r.URL.Query()
	archiveName := query.Get("archive")
	offset, limit, err := parseReadRange(query)
	if err != nil {
		s.recordContextRead(stateKey, archiveName, 0, 0, 0, 0, "invalid_range")
		writeReadError(w, http.StatusBadRequest, "invalid_range")
		return
	}
	if !fold.ValidateArchiveName(archiveName) {
		s.recordContextRead(stateKey, archiveName, offset, limit, 0, 0, "invalid_archive")
		writeReadError(w, http.StatusBadRequest, "invalid_archive")
		return
	}

	foldAllowed, harness := owner.foldAllowed, owner.harness
	if !foldAllowed {
		s.recordContextRead(stateKey, archiveName, offset, limit, 0, 0, "permission_denied")
		writeReadError(w, http.StatusForbidden, "permission_denied")
		return
	}
	if !s.sessionOwnsArchive(stateKey, archiveName) {
		s.recordContextRead(stateKey, archiveName, offset, limit, 0, 0, "not_owned")
		writeReadError(w, http.StatusForbidden, "not_owned")
		return
	}
	rt := s.harnessRuntimeFor(harness)
	if rt.archive == nil {
		s.recordContextRead(stateKey, archiveName, offset, limit, 0, 0, "archive_unavailable")
		writeReadError(w, http.StatusServiceUnavailable, "archive_unavailable")
		return
	}
	content, total, err := rt.archive.ReadRange(archiveName, offset, limit)
	if err != nil {
		reason, status := readErrorMapping(err)
		s.recordContextRead(stateKey, archiveName, offset, limit, 0, total, reason)
		writeReadError(w, status, reason)
		return
	}
	s.recordContextRead(stateKey, archiveName, offset, limit, len(content), total, "")
	owner.foldMu.Unlock()
	owner = nil
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-MindFS-Read-Archive", archiveName)
	w.Header().Set("X-MindFS-Read-Offset", strconv.FormatInt(offset, 10))
	w.Header().Set("X-MindFS-Read-Limit", strconv.FormatInt(limit, 10))
	w.Header().Set("X-MindFS-Read-Returned", strconv.Itoa(len(content)))
	w.Header().Set("X-MindFS-Read-Total", strconv.FormatInt(total, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

func parseReadRange(query map[string][]string) (int64, int64, error) {
	parse := func(key string) (int64, error) {
		values := query[key]
		if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
			return 0, nil
		}
		value, err := strconv.ParseInt(strings.TrimSpace(values[0]), 10, 64)
		if err != nil || value < 0 {
			return 0, fmt.Errorf("invalid %s", key)
		}
		return value, nil
	}
	offset, err := parse("offset")
	if err != nil {
		return 0, 0, err
	}
	limit, err := parse("limit")
	if err != nil {
		return 0, 0, err
	}
	return offset, limit, nil
}

func readErrorMapping(err error) (string, int) {
	switch {
	case errors.Is(err, fold.ErrArchiveInvalidName):
		return "invalid_archive", http.StatusBadRequest
	case errors.Is(err, fold.ErrArchiveNotFound):
		return "not_found", http.StatusNotFound
	case errors.Is(err, fold.ErrArchiveNotRegular):
		return "not_regular", http.StatusForbidden
	case errors.Is(err, fold.ErrArchiveRange):
		return "invalid_range", http.StatusRequestedRangeNotSatisfiable
	default:
		return "read_failed", http.StatusInternalServerError
	}
}

func writeReadError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-MindFS-Read-Error", reason)
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"ok":false,"error":%q}`, reason)
}

func (s *Server) sessionOwnsArchive(stateKey, archiveName string) bool {
	if commits := s.sessionFoldCommits(stateKey); commits != nil {
		for _, name := range commits.ProtectedNames() {
			if name == archiveName {
				return true
			}
		}
	}
	if state := s.sessionFirstForward(stateKey); state != nil {
		for _, name := range state.ProtectedNames() {
			if name == archiveName {
				return true
			}
		}
	}
	return false
}

// recordContextRead appends the event to the session's read log and updates
// the in-memory cumulative counters that are snapshotted into later ledger rows.
func (s *Server) recordContextRead(stateKey, archiveName string, offset, limit int64, returned int, total int64, reason string) {
	label := archiveName
	if !fold.ValidateArchiveName(label) {
		label = "invalid"
	}
	event := fold.FirstForwardReadEvent{
		TS:            time.Now().Unix(),
		Source:        fold.FirstForwardReadSourceInterface,
		Archive:       label,
		Offset:        offset,
		Limit:         limit,
		Returned:      returned,
		Total:         total,
		OK:            reason == "",
		FailureReason: reason,
	}
	s.mu.Lock()
	st, ok := s.sessions[stateKey]
	if !ok {
		s.mu.Unlock()
		return
	}
	harness := st.harness
	sessionKey := st.sessionKey
	foldAllowed := st.foldAllowed
	s.mu.Unlock()
	// Make sure the session's first-forward state has finished loading its
	// persisted read stats before adding to the live counters; otherwise the
	// load could overwrite this event. sessionFirstForward takes readMu itself.
	if foldAllowed && sessionKey != "" {
		s.sessionFirstForward(stateKey)
	}
	st.readMu.Lock()
	defer st.readMu.Unlock()
	s.mu.Lock()
	if s.sessions[stateKey] != st {
		s.mu.Unlock()
		return
	}
	st.firstForwardReads.Add(event)
	s.mu.Unlock()
	if !foldAllowed || sessionKey == "" {
		return
	}
	if rt := s.harnessRuntimeFor(harness); rt.archive != nil {
		fold.AppendFirstForwardRead(rt.archive.Dir(), sessionKey, event)
	}
}

// recordFirstForwardToolSignals persists read-back signals detected through
// tool calls. The engine already deduplicated them per session; the read log
// also deduplicates their logical archive/range against interface reads.
func (s *Server) recordFirstForwardToolSignals(stateKey string, ledger *fold.FirstForwardLedger) {
	if ledger == nil || ledger.Preview || len(ledger.ToolReadSignals) == 0 {
		return
	}
	s.mu.Lock()
	st, ok := s.sessions[stateKey]
	if !ok {
		s.mu.Unlock()
		return
	}
	harness := st.harness
	sessionKey := st.sessionKey
	foldAllowed := st.foldAllowed
	s.mu.Unlock()
	if !foldAllowed || sessionKey == "" {
		return
	}
	s.sessionFirstForward(stateKey)
	events := make([]fold.FirstForwardReadEvent, 0, len(ledger.ToolReadSignals))
	st.readMu.Lock()
	defer st.readMu.Unlock()
	s.mu.Lock()
	if s.sessions[stateKey] != st {
		s.mu.Unlock()
		return
	}
	now := time.Now().Unix()
	for _, signal := range ledger.ToolReadSignals {
		if !fold.ValidateArchiveName(signal.Archive) {
			continue
		}
		event := fold.FirstForwardReadEvent{
			TS:      now,
			Source:  fold.FirstForwardReadSourceTool,
			Archive: signal.Archive,
			Offset:  signal.Offset,
			Limit:   signal.Limit,
			OK:      true,
		}
		st.firstForwardReads.Add(event)
		events = append(events, event)
	}
	s.mu.Unlock()
	if rt := s.harnessRuntimeFor(harness); rt.archive != nil {
		for _, event := range events {
			fold.AppendFirstForwardRead(rt.archive.Dir(), sessionKey, event)
		}
	}
}
