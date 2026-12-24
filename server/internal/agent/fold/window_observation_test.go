package fold

import "testing"

func TestResolveRequestWindowPrecedenceAndSources(t *testing.T) {
	cases := []struct {
		name                                    string
		observed, session, configured, fallback int
		wantTokens                              int
		wantSource                              string
	}{
		{"observed wins", 475000, 300000, 200000, 258400, 475000, WindowSourceObserved},
		{"session wins", 0, 300000, 200000, 258400, 300000, WindowSourceSession},
		{"config wins", 0, 0, 200000, 258400, 200000, WindowSourceConfig},
		{"fallback", 0, 0, 0, 258400, 258400, WindowSourceFallback},
		{"invalid observed is ignored", -1, 300000, 200000, 258400, 300000, WindowSourceSession},
		{"unknown", 0, 0, 0, 0, 0, WindowSourceUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveRequestWindow(tc.observed, tc.session, tc.configured, tc.fallback)
			if got.Tokens != tc.wantTokens || got.Source != tc.wantSource {
				t.Fatalf("resolution = %+v, want %d/%s", got, tc.wantTokens, tc.wantSource)
			}
		})
	}
}

func TestFallbackWindowKeysOnlyOnHarness(t *testing.T) {
	if got := FallbackWindowForHarness("claude"); got != 200000 {
		t.Fatalf("claude fallback = %d, want 200000", got)
	}
	if got := FallbackWindowForHarness("codex"); got != 258400 {
		t.Fatalf("codex fallback = %d, want 258400", got)
	}
	if got := FallbackWindowForHarness("gpt-6-luna"); got != 0 {
		t.Fatalf("model-like key must not select a fallback: %d", got)
	}
}

func TestMergeWindowObservationRejectsStaleAndCrossSession(t *testing.T) {
	base := WindowState{Tokens: 475000, Source: WindowSourceObserved, Generation: 10, ContextEpoch: 2}
	for _, tc := range []struct {
		name string
		next WindowObservation
	}{
		{"stale generation", WindowObservation{WindowTokens: 200000, Generation: 9, ContextEpoch: 2}},
		{"older generation", WindowObservation{WindowTokens: 201000, Generation: 8, ContextEpoch: 2}},
		{"old epoch", WindowObservation{WindowTokens: 200000, Generation: 11, ContextEpoch: 1}},
		{"cross owner", WindowObservation{WindowTokens: 200000, Generation: 11, ContextEpoch: 2, OwnerKey: "other"}},
		{"invalid", WindowObservation{WindowTokens: 0, Generation: 11, ContextEpoch: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := MergeWindowObservation(base, tc.next, "owner")
			if changed || got != base {
				t.Fatalf("got %+v changed=%v, want untouched %+v", got, changed, base)
			}
		})
	}
}

func TestMergeWindowObservationResetsWindowWithoutUsingUsage(t *testing.T) {
	base := WindowState{Tokens: 475000, Source: WindowSourceObserved, Generation: 10, ContextEpoch: 2}
	reset, changed := MergeWindowObservation(base, WindowObservation{Generation: 11, ContextEpoch: 3, Reset: true}, "owner")
	if !changed || reset.Tokens != 0 || reset.Source != WindowSourceUnknown || reset.Generation != 11 || reset.ContextEpoch != 3 {
		t.Fatalf("reset = %+v changed=%v", reset, changed)
	}
	next, changed := MergeWindowObservation(reset, WindowObservation{WindowTokens: 200000, UsageTokens: 150000, Generation: 12, ContextEpoch: 3, OwnerKey: "owner"}, "owner")
	if !changed || next.Tokens != 200000 || next.Source != WindowSourceObserved {
		t.Fatalf("next = %+v changed=%v", next, changed)
	}
}
