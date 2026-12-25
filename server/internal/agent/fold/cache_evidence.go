package fold

// CacheState values shared by policy, transport and diagnostics. A zero read
// alone is ambiguous, especially when the previous request rewrote a prefix.
const (
	CacheHot             = "hot"
	CacheCold            = "confirmed_cold"
	CacheUnconfirmedMiss = "unconfirmed_miss"
	CacheExpectedMiss    = "expected_rebuild_miss"
	CacheUnobserved      = "unobserved"
	CacheMissingFields   = "missing_fields"
)
