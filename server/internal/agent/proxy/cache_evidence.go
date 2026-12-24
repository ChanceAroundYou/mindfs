package proxy

import "mindfs/server/internal/agent/fold"

// Caller holds the server lock. Never resurrect an old hot sample on a gap.
func (st *liveCompactState) cacheEvidence() string {
	if st.cacheUnknown {
		if st.cacheMissingReason == "missing_fields" {
			return fold.CacheMissingFields
		}
		return fold.CacheUnobserved
	}
	if st.lastCacheState != "" {
		return st.lastCacheState
	}
	return fold.CacheUnobserved
}
