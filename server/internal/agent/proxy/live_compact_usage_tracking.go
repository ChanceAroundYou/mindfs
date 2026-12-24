package proxy

import (
	"net/http"

	"mindfs/server/internal/agent/fold"
)

// recordProxyResponseUsage turns the scanner sample (or its absence) into the
// session cache state and, when a rewrite happened, the pending ledger row.
func (s *Server) recordProxyResponseUsage(resp *http.Response, scanner *usageScanner, token, chatStateKey string, turn *liveCompactTurn, messagesLedger, chatLedger *foldLedgerPending, chatConversation, trackMessages bool, metadata *liveCompactMetadataRequest) {
	var totals usageTotals
	missingReason := fold.UsageMissingNotObserved
	if scanner != nil {
		// This turn's own totals: the log line pairs them with this request's
		// estimate. A stream with no usage block leaves Seen false, and the
		// turn still closes with actual_in=-1.
		totals = scanner.Totals()
		missingReason = fold.UsageMissingNoUsageBlock
	} else if resp.Header.Get("Content-Encoding") != "" {
		missingReason = fold.UsageMissingContentEncoding
	} else if resp.StatusCode >= 400 {
		missingReason = fold.UsageMissingNotObserved
	}
	if totals.Seen {
		missingReason = ""
	}
	switch {
	case turn != nil:
		s.recordLiveCompactUsageWithReason(token, turn, totals, missingReason)
	case chatConversation || chatLedger != nil:
		s.noteActualContextWithReason(chatStateKey, totals, missingReason)
		if chatLedger != nil {
			chatLedger.afterMissingReason = missingReason
			s.writeFoldLedger(chatStateKey, chatLedger, totals)
		}
	case trackMessages:
		s.noteActualContextWithReason(token, totals, missingReason)
		if messagesLedger != nil {
			messagesLedger.afterMissingReason = missingReason
			s.writeFoldLedger(token, messagesLedger, totals)
		}
	}
	if metadata != nil {
		usage := fold.Usage{Source: fold.UsageSourceMissing, RewriteTokens: -1, MissingReason: missingReason}
		if totals.Seen {
			usage = fold.Usage{
				ContextTokens: totals.ContextTokens(), CacheRead: totals.CacheReadInputTokens,
				CacheWrite: totals.CacheCreationInputTokens, Output: totals.OutputTokens,
				RewriteTokens: totals.InputTokens + totals.CacheCreationInputTokens,
				Source:        fold.UsageSourceResponse,
			}
		}
		metadata.complete(resp.StatusCode, usage, s.cacheState(token))
		metadata.emit(s, token)
	}
}

// finishUsageOnError keeps cache/missing diagnostics honest when a request
// never reached a response body.
func (s *Server) finishUsageOnError(token, chatStateKey string, turn *liveCompactTurn, messagesLedger, chatLedger *foldLedgerPending, trackMessages bool, metadata ...*liveCompactMetadataRequest) {
	reason := fold.UsageMissingNotObserved
	switch {
	case turn != nil:
		s.recordLiveCompactUsageWithReason(token, turn, usageTotals{}, reason)
	case chatLedger != nil:
		s.noteActualContextWithReason(chatStateKey, usageTotals{}, reason)
		chatLedger.afterMissingReason = reason
		s.writeFoldLedger(chatStateKey, chatLedger, usageTotals{})
	case trackMessages:
		s.noteActualContextWithReason(token, usageTotals{}, reason)
		if messagesLedger != nil {
			messagesLedger.afterMissingReason = reason
			s.writeFoldLedger(token, messagesLedger, usageTotals{})
		}
	}
	if len(metadata) > 0 && metadata[0] != nil {
		missing := reason
		if missing == fold.UsageMissingNotObserved {
			missing = fold.UsageMissingUpstreamUnreachable
		}
		metadata[0].complete(0, fold.Usage{Source: fold.UsageSourceMissing, RewriteTokens: -1, MissingReason: missing}, s.cacheState(token))
		metadata[0].emit(s, token)
	}
}
