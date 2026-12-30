package proxy

import (
	"encoding/json"
	"io"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/fold/anthropic"
)

func (s *Server) ProjectCompactEnabled(harness string) bool {
	if s == nil || (harness != harnessClaude && harness != harnessCodex) || s.liveCompactDisabled() {
		return false
	}
	rt := s.harnessRuntimeFor(harness)
	return rt.cfg.Mode == LiveCompactOn && rt.archive != nil && rt.ledger != nil
}

// Project bindings never acquire the ordinary HTTP archive grant. Both the
// commitment set and rendered cards must be fresh even on a resumed session.
func (s *Server) RegisterProjectTurn(token, base, key, harness string, archive *fold.TurnArchive) {
	s.registerSession(token, base, key, harness, false, archive, false)
}

// Report the actual wire-model guard, including aliases resolved by the CLI.
// Retain status only. Neither a binding nor an archive survives the turn.
type ProjectCompactView struct {
	Status      string `json:"status"`
	SavedTokens int    `json:"saved_tokens,omitempty"`
	SavedBytes  int    `json:"saved_bytes,omitempty"`
}

func (s *Server) ProjectCompactSnapshot(host, key string) ProjectCompactView {
	if !s.ProjectCompactEnabled(host) {
		return ProjectCompactView{Status: "off"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if status, ok := s.projectCompact[key]; ok {
		return status
	}
	return ProjectCompactView{Status: "unknown"}
}

func (s *Server) projectCanFold(body []byte, owner *sessionState) bool {
	host, a := owner.harness, owner.turnArchive
	var req struct {
		Model string
		Tools []struct{ Name string }
	}
	if !s.ProjectCompactEnabled(host) || json.Unmarshal(body, &req) != nil {
		return false
	}
	status := "off"
	for _, tool := range req.Tools {
		if tool.Name == a.Reader() {
			status = "ready"
			break
		}
	}
	if host == harnessClaude && anthropic.New().Guard(req.Model, s.harnessRuntimeFor(host).cfg).Block {
		status = "guarded"
	}
	s.mu.Lock()
	if s.projectCompact == nil {
		s.projectCompact = map[string]ProjectCompactView{}
	}
	if _, ok := s.projectCompact[owner.sessionKey]; !ok && len(s.projectCompact) >= 512 {
		for key := range s.projectCompact {
			delete(s.projectCompact, key)
			break
		}
	}
	view := s.projectCompact[owner.sessionKey]
	view.Status = status
	s.projectCompact[owner.sessionKey] = view
	s.mu.Unlock()
	return status == "ready" && a.Ready()
}

// The existing workspace refresh can show a running turn's latest savings
// without polling the full ledger or exposing any tool arguments.
func (s *Server) noteProjectSavings(key string, entry fold.LedgerEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if view, ok := s.projectCompact[key]; ok {
		view.SavedBytes = entry.SavedBytes
		view.SavedTokens = entry.WireNetSavedTokensEst
		s.projectCompact[key] = view
	}
}

// FoldRouterResponses runs inside the one-shot Codex provider, after the
// Router's request filter. It never forwards, retries or alters SSE events.
func (s *Server) FoldRouterResponses(token string, archive *fold.TurnArchive, body []byte) ([]byte, io.Writer, func(error)) {
	owner := s.cacheSampleOwner(token)
	if owner == nil || archive == nil || owner.turnArchive != archive || owner.harness != harnessCodex {
		return body, io.Discard, func(error) {}
	}
	sent, _, pending, _, meta := s.foldForOwner(token, adapterResponses, body, owner.realBaseURL, owner)
	if meta.sample == nil || meta.sample.auxiliary {
		return sent, io.Discard, func(error) {}
	}
	stream := newResponsesStream()
	return sent, stream, func(err error) {
		_, totals := stream.result(err, false, false)
		s.commitCacheSample(meta.sample, totals)
		if pending != nil && err == nil {
			pending.strictCacheCounters = true
			pending.completeCacheCounters = totals.HasUsageFields()
			s.writeFoldLedgerUsage(token, pending, totals.foldUsage(), owner.realBaseURL)
		}
	}
}
