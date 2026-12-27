package proxy

import (
	"net/http"

	"mindfs/server/internal/agent/fold"
)

// recordProxyResponseUsage is the compatibility entry point used by callers
// that do not carry a request binding. Production handlers use
// recordBoundProxyResponseUsage.
func (s *Server) recordProxyResponseUsage(resp *http.Response, scanner *usageScanner, token, chatStateKey string, turn *liveCompactTurn, messagesLedger, chatLedger *foldLedgerPending, chatConversation, trackMessages bool) {
	totals, missingReason := responseUsageSample(resp, scanner)
	if turn != nil && turn.ledger != nil {
		turn.ledger.completeCacheCounters = totals.HasUsageFields()
	}
	if chatLedger != nil {
		chatLedger.completeCacheCounters = totals.HasUsageFields()
	}
	if messagesLedger != nil {
		messagesLedger.completeCacheCounters = totals.HasUsageFields()
	}
	if turn != nil && turn.request != nil {
		_ = s.commitCacheSample(turn.request, totals)
		if !turn.request.auxiliary {
			return
		}
	} else if turn == nil {
		s.noteCacheMissing(token, missingReason)
	}
	if turn != nil {
		s.recordLiveCompactUsageWithReason(token, turn, totals, missingReason)
		return
	}
	if chatLedger != nil {
		chatLedger.afterMissingReason = missingReason
		s.writeFoldLedgerUsage(chatStateKey, chatLedger, totals.foldUsage(), chatLedger.upstream)
	}
	if messagesLedger != nil && (chatConversation || trackMessages) {
		messagesLedger.afterMissingReason = missingReason
		s.writeFoldLedgerUsage(token, messagesLedger, totals.foldUsage(), messagesLedger.upstream)
	}
}

func (s *Server) recordBoundProxyResponseUsage(resp *http.Response, scanner *usageScanner, token, chatStateKey string, turn *liveCompactTurn, request *cacheSampleRequest, messagesLedger, chatLedger *foldLedgerPending, chatConversation, trackMessages bool) {
	totals, missingReason := responseUsageSample(resp, scanner)
	if turn != nil && turn.ledger != nil {
		turn.ledger.completeCacheCounters = totals.HasUsageFields()
	}
	if chatLedger != nil {
		chatLedger.completeCacheCounters = totals.HasUsageFields()
	}
	if messagesLedger != nil {
		messagesLedger.completeCacheCounters = totals.HasUsageFields()
	}
	if request != nil {
		if !request.auxiliary {
			_ = s.commitCacheSample(request, totals)
		}
	}
	if turn != nil {
		s.recordLiveCompactUsageWithReason(token, turn, totals, missingReason)
		return
	}
	if request != nil && request.auxiliary {
		return
	}
	if chatConversation || chatLedger != nil {
		if chatLedger != nil {
			chatLedger.afterMissingReason = missingReason
			s.writeFoldLedgerUsage(chatStateKey, chatLedger, totals.foldUsage(), chatLedger.upstream)
		}
		return
	}
	if trackMessages && messagesLedger != nil {
		messagesLedger.afterMissingReason = missingReason
		s.writeFoldLedgerUsage(token, messagesLedger, totals.foldUsage(), messagesLedger.upstream)
	}
}

func responseUsageSample(resp *http.Response, scanner *usageScanner) (usageTotals, string) {
	if scanner != nil && scanner.interrupted {
		return usageTotals{MissingReason: "interrupted"}, "interrupted"
	}
	if scanner != nil && resp != nil && resp.StatusCode != 0 && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return usageTotals{MissingReason: fold.UsageMissingNoUsageBlock}, fold.UsageMissingNoUsageBlock
	}
	missingReason := fold.UsageMissingNotObserved
	if scanner != nil {
		missingReason = fold.UsageMissingNoUsageBlock
	} else if resp != nil && resp.Header.Get("Content-Encoding") != "" {
		missingReason = fold.UsageMissingContentEncoding
	} else if resp != nil && resp.StatusCode >= 400 {
		missingReason = fold.UsageMissingNotObserved
	}
	var totals usageTotals
	if scanner != nil {
		totals = scanner.Totals()
		if !totals.Seen && scanner.ParseFailed() {
			missingReason = cacheMissingParseFailed
		}
	}
	if totals.Seen {
		missingReason = ""
	}
	totals.MissingReason = missingReason
	return totals, missingReason
}

// finishUsageOnError closes a turn whose request never reached a response
// body. A bound request is handled by finishBoundUsageOnError before this
// compatibility path.
func (s *Server) finishUsageOnError(token, chatStateKey string, turn *liveCompactTurn, messagesLedger, chatLedger *foldLedgerPending, trackMessages bool) {
	totals := usageTotals{MissingReason: fold.UsageMissingUpstreamUnreachable}
	if turn != nil {
		s.recordLiveCompactUsageWithReason(token, turn, totals, totals.MissingReason)
		return
	}
	s.noteCacheMissing(token, totals.MissingReason)
	if chatLedger != nil {
		chatLedger.afterMissingReason = totals.MissingReason
		s.writeFoldLedgerUsage(chatStateKey, chatLedger, totals.foldUsage(), chatLedger.upstream)
	}
	if trackMessages && messagesLedger != nil {
		messagesLedger.afterMissingReason = totals.MissingReason
		s.writeFoldLedgerUsage(token, messagesLedger, totals.foldUsage(), messagesLedger.upstream)
	}
}

func (s *Server) finishBoundUsageOnError(stateKey string, request *cacheSampleRequest, totals usageTotals, token, chatStateKey string, turn *liveCompactTurn, messagesLedger, chatLedger *foldLedgerPending, trackMessages bool) {
	if request != nil && !request.auxiliary {
		_ = s.commitCacheSample(request, totals)
	}
	if turn != nil {
		s.recordLiveCompactUsageWithReason(token, turn, totals, totals.MissingReason)
		return
	}
	if request != nil && request.auxiliary {
		return
	}
	if chatLedger != nil {
		chatLedger.afterMissingReason = totals.MissingReason
		s.writeFoldLedgerUsage(chatStateKey, chatLedger, totals.foldUsage(), chatLedger.upstream)
	}
	if trackMessages && messagesLedger != nil {
		messagesLedger.afterMissingReason = totals.MissingReason
		s.writeFoldLedgerUsage(token, messagesLedger, totals.foldUsage(), messagesLedger.upstream)
	}
}
