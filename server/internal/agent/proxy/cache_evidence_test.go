package proxy

import (
	"mindfs/server/internal/agent/fold"
	"testing"
)

func TestCacheEvidenceContract(t *testing.T) {
	s := &Server{sessions: make(map[string]*sessionState)}
	s.RegisterSessionWithKey("tok", "", "key")
	check := func(want string) {
		t.Helper()
		got := s.foldSession("tok")
		if got.CacheState != want {
			t.Fatalf("cache state %q, want %q", got.CacheState, want)
		}
	}
	check(fold.CacheUnobserved)
	zero := usageTotals{Seen: true, InputTokens: 90000}
	s.noteActualContextWithReason("tok", zero, "")
	check(fold.CacheUnconfirmedMiss)
	s.noteFoldRewrite("tok")
	s.noteActualContextWithReason("tok", zero, "")
	check(fold.CacheExpectedMiss)
	s.noteActualContextWithReason("tok", zero, "")
	check(fold.CacheUnconfirmedMiss)
	s.noteActualContextWithReason("tok", zero, "")
	check(fold.CacheCold)
	s.noteActualContextWithReason("tok", usageTotals{Seen: true, InputTokens: 100, CacheReadInputTokens: 50000}, "")
	check(fold.CacheHot)
	s.noteActualContextWithReason("tok", usageTotals{}, "missing_fields")
	check(fold.CacheMissingFields)
	s.noteActualContextWithReason("tok", usageTotals{}, "parse_failed")
	check(fold.CacheUnobserved)
}
