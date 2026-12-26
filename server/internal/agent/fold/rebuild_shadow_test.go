package fold

import (
	"strings"
	"testing"
)

func TestNonTextShadowUsesWindowCeilingDespiteCacheGrowth(t *testing.T) {
	body := []byte(strings.Repeat("x", 100000))
	profile := &rebuildProfile{body: body, blocks: []Block{
		{Span: Span{Start: 1000, End: 5000}},
		{Span: Span{Start: 96000, End: 100000}, NonText: true},
	}}
	session := &Session{LastContext: 12000, LastCacheRead: 5000, LastCacheCreation: 2000, CacheState: CacheHot}
	if _, _, source, ok := estimateRebuildTokensWithProfile(len(body), 1000, 8000, session, profile); ok || source != RebuildSourceNonTextUnknown {
		t.Fatalf("baseline source=%s ok=%t", source, ok)
	}
	window := WindowResolution{Tokens: 16000, Source: WindowSourceObserved}
	bound := prepareNonTextRebuildBound(len(body), window, session, profile)
	if bound == nil {
		t.Fatal("measured non-text profile has no ceiling")
	}
	if got, ok := bound.estimate(1000); !ok || got != 16000 {
		t.Fatalf("ceiling=%d ok=%t", got, ok)
	}
	if _, ok := bound.estimate(1001); ok {
		t.Fatal("boundary inside a scanned block was treated as known")
	}
	items := []selectionItem{{start: 1000, width: 4000, net: 9000}}
	shadowProfile := *profile
	shadowProfile.shadowNonText = bound
	res := selectNetBenefit(items, len(body), session, Budget{MinNetTokens: 4096, rebuildWeight: 1}, &shadowProfile)
	if res.Rejected || res.RebuildTokens != 16000 || res.NetBenefit != 1000 || res.RebuildSource != RebuildSourceNonTextWindowCeiling {
		t.Fatalf("shadow selection = %+v", res)
	}
	if got := prepareNonTextRebuildBound(len(body), WindowResolution{Tokens: 16000, Source: WindowSourceFallback}, session, profile); got != nil {
		t.Fatal("fallback planning window was treated as a strict ceiling")
	}
	if got := prepareNonTextRebuildBound(len(body), WindowResolution{Tokens: 10000, Source: WindowSourceObserved}, session, profile); got != nil {
		t.Fatal("window contradictory to observed context was treated as a ceiling")
	}
	session.CacheUnknown = true
	if got := prepareNonTextRebuildBound(len(body), window, session, profile); got != nil {
		t.Fatal("missing cache usage was treated as a bound")
	}
}

func TestNonTextPrefixShadowChargesModelUpperBoundWithoutShrink(t *testing.T) {
	body := []byte(strings.Repeat("x", 80000))
	session := &Session{LastContext: 10000, LastCacheRead: 9000}
	profile := &rebuildProfile{body: body, blocks: []Block{
		{Span: Span{Start: 0, End: 20000}, NonText: true},
		{Span: Span{Start: 40000, End: 80000}},
	}, shadowPrefixModel: true}
	got, prefix, source, ok := estimateRebuildTokensWithProfile(len(body), 40000, 8000, session, profile)
	if !ok || source != RebuildSourceNonTextPrefixModelUpper || prefix != 3333 || got != 5667 {
		t.Fatalf("prefix model=%d prefix=%d source=%s ok=%t", got, prefix, source, ok)
	}
	for _, earliest := range []int{10000, 0} {
		if _, _, source, ok := estimateRebuildTokensWithProfile(len(body), earliest, 8000, session, profile); ok || source != RebuildSourceNonTextUnknown {
			t.Fatalf("suffix or intersecting non-text at %d: %s (ok=%t)", earliest, source, ok)
		}
	}
}
