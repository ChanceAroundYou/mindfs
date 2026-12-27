package fold

import (
	"testing"
	"time"
)

func TestWindowPolicyEvidenceAndWeights(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		read        int
		want        bool
	}{
		{"anthropic", CacheHot, 7000, false},
		{"responses", CacheHot, 7000, true},
		{"anthropic", CacheHot, 2000, true},
		{"responses", CacheHot, 25000, false},
		{"responses", CacheHot, 0, false},
		{"responses", CacheUnobserved, 500, false},
		{"anthropic", CacheExpectedMiss, 100, false},
		{"responses", CacheMissingFields, 200, false},
		{"anthropic", CacheUnconfirmedMiss, 0, false},
	} {
		for _, preview := range []bool{false, true} {
			s := phase1Session()
			s.LastContext, s.LastCacheRead, s.CacheState = 90000, tc.read, tc.state
			e := NewEngine(phase1Config(), &harnessWindowAdapter{name: tc.name}, NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
			out, err := e.Fold(Request{Body: phase1Body(phase1Item('a', 40000)), Session: s, FoldAllowed: true, Preview: preview, LastActual: 90000, LastForwardEst: 90000})
			if err != nil || (out.NewBlocks > 0) != tc.want || (s.Commits.Len() > 0) != tc.want {
				t.Errorf("%+v preview=%t new=%d net=%d rebuild=%d reason=%s/%s err=%v", tc, preview, out.NewBlocks, out.NewNetTokens, out.EstimatedRebuildTokens, out.PolicyReason, out.DelayReason, err)
			}
		}
	}
}

func TestWindowPolicyRailsAndPressure(t *testing.T) {
	for _, tt := range []struct {
		name                         string
		window, rail, cold, pressure int
	}{
		{"anthropic", 200000, 70000, 50000, 150000},
		{"responses", 258400, 80000, 60000, 230000},
		{"responses", 475000, 475000 * 80000 / 258400, 475000 * 60000 / 258400, 475000 * 230000 / 258400},
		{"anthropic", 258400, 90440, 64600, 193800},
	} {
		e := NewEngine(Config{}.Normalized().Normalized(), &harnessWindowAdapter{name: tt.name}, nil, nil)
		cfg := e.withWindow(tt.window).cfg
		if cfg.RailTokens != tt.rail || cfg.ColdRailTokens != tt.cold || e.cfg.RailTokens != 100000 {
			t.Fatal(tt, cfg.RailTokens, cfg.ColdRailTokens)
		}
		for _, v := range []struct {
			at   int
			cold bool
			want string
		}{
			{tt.rail - 1, false, PolicyBelowRail}, {tt.rail, false, PolicyNetSavings},
			{tt.cold - 1, true, PolicyBelowRail}, {tt.cold, true, PolicyCold},
			{tt.pressure - 1, false, PolicyNetSavings}, {tt.pressure, false, PolicyWindowEmergency},
		} {
			in := policyInputAt(v.at)
			in.Cold, in.Window, in.RequestsSinceCommit = v.cold, tt.window, 10
			_, d := DecidePolicy(cfg, in)
			if d.PolicyReason != v.want || d.WindowEmergencyToken != tt.pressure {
				t.Fatal(tt, v, d)
			}
		}
		in := policyInputAt(tt.pressure)
		in.Window, in.PendingNet = tt.window, 4096
		b, d := DecidePolicy(cfg, in)
		if !d.PressureLatched || !b.CommitNew || b.eventLimit <= 0 {
			t.Fatal(b, d)
		}
		batch := NewBatchState(1, false)
		batch.NotePolicyHysteresis(d)
		in.PressureLatched, in.Current = batch.PressureLatched, tt.pressure-1
		b, d = DecidePolicy(cfg, in)
		if b.CommitNew || !d.PressureLatched || d.DelayReason != DelayBatchInterval {
			t.Fatal(b, d)
		}
		in.Current = tt.pressure * 90 / 100
		if _, d = DecidePolicy(cfg, in); d.PressureLatched {
			t.Fatal(d)
		}
		batch.Reset(2, false)
		if batch.PressureLatched {
			t.Fatal("pressure latch survived compaction")
		}
	}
	cfg := Config{Harnesses: map[string]HarnessOverride{"claude": {RailTokens: 100000, ColdRailTokens: 60000}}}.Normalized().ForHarness("claude")
	e := NewEngine(cfg, &harnessWindowAdapter{name: "anthropic"}, nil, nil).withWindow(475000)
	if e.cfg.RailTokens != 100000 || e.cfg.ColdRailTokens != 60000 {
		t.Fatal("explicit overrides lost")
	}
}

func TestWindowPolicyPartialRenderCost(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{{"anthropic", 0}, {"responses", 1}} {
		a := &harnessWindowAdapter{name: tc.name}
		a.blocks = true
		store := NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes)
		e := NewEngine(phase1Config(), a, store, NewPointerCache())
		s := phase2Session(25000, 25000, 0)
		s.CacheState = CacheHot
		x, y := phase1Item('a', 50000), phase1Item('b', 50000)
		store.RecordFailure(y)
		out, err := e.Fold(Request{Body: phase1Body(x, y), Session: s, FoldAllowed: true})
		if err != nil || out.ArchiveFailures != 1 || out.NewBlocks != tc.want || s.Commits.Len() != tc.want {
			t.Fatalf("%s failed=%d new=%d net=%d rebuild=%d benefit=%d err=%v", tc.name, out.ArchiveFailures, out.NewBlocks, out.NewNetTokens, out.EstimatedRebuildTokens, out.EstimatedNetBenefitTokens, err)
		}
	}
	b := Budget{rebuildWeight: 1}
	if b.score(8192, 16384) != 0 || b.score(8192, 16383) != 1 {
		t.Fatal("Codex half-token boundary")
	}
}

func TestWindowPolicyPressureBoundAndSticky(t *testing.T) {
	for _, preview := range []bool{false, true} {
		cfg := phase1Config()
		cfg.MaxFoldBytes = 25000
		e := NewEngine(cfg, &harnessWindowAdapter{name: "anthropic"}, NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		s := phase1Session()
		s.CacheState = CacheUnconfirmedMiss
		s.LastUsageAt = time.Now().Add(-time.Hour)
		req := Request{Session: s, Preview: preview, FoldAllowed: true, LastActual: 150000, LastForwardEst: 150000, Body: phase1Body(phase1Item('a', 20000), phase1Item('b', 20000))}
		out, err := e.Fold(req)
		if err != nil || out.Cold || out.NewBlocks != 1 || out.PolicyReason != PolicyWindowEmergency {
			t.Fatal(err, out.Cold, out.NewBlocks, out.PolicyReason)
		}
		out, err = e.Fold(req)
		if err != nil || out.NewBlocks != 0 || out.StickyBlocks != 1 || out.DelayReason != DelayBatchInterval {
			t.Fatal(err, out.NewBlocks, out.StickyBlocks, out.DelayReason)
		}
	}
}

func TestCodexPressureUsesLastUsageWithLargeWireEstimate(t *testing.T) {
	for _, preview := range []bool{false, true} {
		cfg := phase1Config()
		cfg.RailTokens = 80000
		e := NewEngine(cfg, &harnessWindowAdapter{name: "responses"}, NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		s := phase1Session()
		s.CacheState = CacheUnobserved
		req := Request{
			Session: s, Preview: preview, FoldAllowed: true,
			ContextWindowTokens: 258400, LastActual: 240000, LastForwardEst: 524100,
			Body: phase1Body(phase1Item('a', 20000)),
		}
		out, err := e.Fold(req)
		if err != nil || out.PolicyReason != PolicyWindowEmergency || out.WindowEmergencyToken != 230000 ||
			out.Projected != 240000 || out.NewBlocks != 1 {
			t.Fatalf("preview=%v reason=%s projected=%d line=%d new=%d err=%v", preview, out.PolicyReason, out.Projected, out.WindowEmergencyToken, out.NewBlocks, err)
		}
	}
}

func TestPressureMinimumWithEmergencyEscape(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window int
	}{{"anthropic", 200000}, {"responses", 258400}, {"responses", 475000}} {
		cfg := phase1Config()
		cfg.BatchInterval, cfg.NetSavingsTokens = 10, 8192
		cfg.windowPolicy = policyForWindow(tc.name, tc.window)
		in := policyInputAt(cfg.windowPolicy.pressure)
		in.Window = tc.window
		in.PendingNet = 4095
		b, d := DecidePolicy(cfg, in)
		if b.CommitNew || !d.PressureLatched || d.DelayReason != DelayBelowNetSavings {
			t.Fatalf("small rescue accepted %v %+v", tc, b)
		}
		in.PendingNet++
		b, d = DecidePolicy(cfg, in)
		if !b.CommitNew || b.MinNetTokens != 4096 || d.PolicyReason != PolicyWindowEmergency {
			t.Fatalf("floor lost %v %+v", tc, b)
		}
		in.PressureLatched = true
		in.Current = tc.window*95/100 - 1
		b, d = DecidePolicy(cfg, in)
		if b.CommitNew || d.DelayReason != DelayBatchInterval {
			t.Fatalf("interval lost: %+v", d)
		}
		in.Current++
		in.PendingNet = 1200
		if b, _ = DecidePolicy(cfg, in); b.CommitNew {
			t.Fatal("unverified current size bypassed savings floor")
		}
		in.Estimate.Actual = in.Current
		b, d = DecidePolicy(cfg, in)
		if !b.CommitNew || b.MinNetTokens != 0 || b.eventLimit <= 0 || d.PolicyReason != PolicyWindowEmergency {
			t.Fatalf("blocked at 95%%: %+v", d)
		}
		in.Current = cfg.windowPolicy.pressure
		// Rehearsal receives the full upstream usage but removes the
		// simulated sticky savings from Current before judging pressure.
		if b, _ = DecidePolicy(cfg, in); b.CommitNew {
			t.Fatal("preview ignored already simulated sticky savings")
		}
		in.Estimate.Actual = in.Current
		in.Estimate.Est = tc.window * 10
		if b, _ = DecidePolicy(cfg, in); b.CommitNew {
			t.Fatal("wire size by itself bypassed savings floor")
		}
		in.Estimate.Growth = tc.window
		if b, _ = DecidePolicy(cfg, in); b.CommitNew {
			t.Fatal("unverified growth bypassed savings floor")
		}
		in.Estimate.ForwardEst = in.Current
		if b, _ = DecidePolicy(cfg, in); !b.CommitNew {
			t.Fatal("calibrated growth did not unlock rescue")
		}
	}
}
