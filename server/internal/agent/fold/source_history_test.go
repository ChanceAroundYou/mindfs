package fold

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSourceAgesIntoHistoricalBatch(t *testing.T) {
	for _, tc := range []struct {
		name, user, marker string
		fold               bool
	}{
		{"source", "", "", true},
		{"requested", "请保留全文", "", false},
		{"proof", "", "证明", false},
		{"failure", "", "--- FAIL: TestUniqueFailure", false},
		{"json", "", "", false},
		{"research", "", "1,2,3\n2,4,5\n4,5,6\n6,7,9\n1,3,8\n3,7,8", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := phase1Config()
			cfg.KeepRounds = 3
			cfg.KeepTailTokens = 1000
			cfg.LargeBlockTokens = 2000
			dir := t.TempDir()
			adapter := &fakeAdapter{inputSummary: `{"file_path":"main.go"}`, lastUserText: tc.user}
			engine := newFirstForwardEngine(t, cfg, adapter, dir)
			session := phase1Session()
			source := strings.Repeat("func TestSample() { return }\n", 850) + tc.marker + "\n" + strings.Repeat("func End() { return }\n", 850)
			if tc.name == "json" {
				source = `{"experiment":"` + strings.Repeat("a", 48000) + `"}`
			}
			if tc.name == "research" {
				source = strings.Repeat(tc.marker+"\n", 1500)
			}
			items := []string{source}
			for i := 0; i < 5; i++ {
				body := phase1Body(items...)
				req := Request{Body: body, Session: session, FoldAllowed: true}
				out, err := engine.Fold(req)
				if err != nil {
					t.Fatal(err)
				}
				if i < 3 || !tc.fold {
					if out.Folded || !bytes.Equal(body, out.Body) {
						t.Fatalf("round %d: must remain verbatim", i)
					}
				} else {
					if !out.Folded || out.FirstForward.Blocks != 0 || (i == 3 && out.NewBlocks != 1) || (i == 4 && out.StickyBlocks != 1) {
						t.Fatalf("round %d: expected historical fold, got new=%d sticky=%d policy=%s", i, out.NewBlocks, out.StickyBlocks, out.PolicyReason)
					}
					raw, err := os.ReadFile(filepath.Join(dir, archiveName(source)))
					if err != nil || string(raw) != source {
						t.Fatalf("source archive mismatch: %v", err)
					}
				}
				adapter.lastUserText = ""
				items = append(items, "ok")
			}
		})
	}
}

// Compare the same growing transcript with source permanently pinned or
// eligible after the last three closed rounds. The prefix is static. The
// simulated cache hit rate and request sizes are inputs, not measurements.
func TestSourceHistoryReplay(t *testing.T) {
	type metrics struct{ peak, final, first160, commits, rebuilt, saved int }
	run := func(pin bool, hit int) metrics {
		cfg := Config{Mode: ModeOn, WindowTokens: 200000, RailTokens: 100000, KeepRounds: 3, KeepTailTokens: 20000, LargeBlockTokens: 32000}.Normalized()
		adapter := &fakeAdapter{blocks: true}
		engine := newFirstForwardEngine(t, cfg, adapter, t.TempDir())
		session := phase1Session()
		var m metrics
		items := []string{strings.Repeat("p", 360000)}
		adapter.lastUserText = "保留全文"
		prefix := phase1Body(items...)
		if _, err := engine.Fold(Request{Body: prefix, Session: session, Now: time.Unix(1699999999, 0), FoldAllowed: true}); err != nil {
			t.Fatal(err)
		}
		last := EstimateByteTokens(prefix)
		session.LastContext = last
		session.LastCacheRead = last * hit / 100
		session.LastUsageAt = time.Unix(1699999999, 0)
		for i := 0; i < 100; i++ {
			adapter.lastUserText = ""
			item := fmt.Sprintf("ok %d ", i) + strings.Repeat("x", 800)
			if i%4 == 0 {
				if pin {
					adapter.lastUserText = "保留全文"
				}
				item = fmt.Sprintf("// file %d\n", i) + strings.Repeat("func handleRequest() { return }\n", []int{210, 300, 420}[i/4%3])
			}
			items = append(items, item)
			body := phase1Body(items...)
			now := time.Unix(1700000000+int64(i), 0)
			out, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true, LastEstimate: last, LastActual: session.LastContext, LastForwardEst: session.LastContext})
			if err != nil {
				t.Fatal(err)
			}
			last = EstimateByteTokens(body)
			session.LastUsageAt = now
			session.LastContext = EstimateByteTokens(out.Body)
			session.LastCacheRead = session.LastContext * hit / 100
			m.final = session.LastContext
			m.peak = max(m.peak, m.final)
			if m.final >= 160000 && m.first160 == 0 {
				m.first160 = i + 1
			}
			if out.NewBlocks > 0 {
				m.commits++
				m.rebuilt += max(0, out.EstimatedRebuildTokens)
				m.saved += out.NewNetTokens
				if out.NewNetTokens < 8192 || out.EstimatedNetBenefitTokens <= 0 {
					t.Fatalf("unsafe hot batch: %+v", m)
				}
			}
		}
		return m
	}
	for _, hit := range []int{95, 98} {
		before, after := run(true, hit), run(false, hit)
		t.Logf("hit=%d pinned=%+v aged=%+v", hit, before, after)
		if before.first160 == 0 || after.first160 != 0 || after.peak >= before.peak || after.final >= before.final || after.commits == 0 || after.saved <= after.rebuilt {
			t.Fatal("source aging did not reduce pressure")
		}
	}
}

// Exercise the pressure branch itself. The large pinned prefix and all
// small replies are identical on the wire in both cases. Only one source
// read is eligible, too small to reach the ordinary 8192-token minimum.
func Test200kPressureReplay(t *testing.T) {
	cfg := Config{Mode: ModeOn, WindowTokens: 200000}.Normalized()
	a := &fakeAdapter{blocks: true, lastUserText: "保留全文"}
	engine := newFirstForwardEngine(t, cfg, a, t.TempDir())
	session := phase1Session()
	items := []string{strings.Repeat("p", 620000)}
	now := time.Unix(1700000000, 0)
	var lastRaw, commits, firstRaw167, firstFolded167, final, drained int
	for i := 0; i <= 50; i++ {
		if i == 1 {
			a.lastUserText = ""
			items = append(items, strings.Repeat("func handleRequest() { return }\n", 480))
		} else if i > 1 {
			items = append(items, strings.Repeat("x", 800))
		}
		body := phase1Body(items...)
		now = now.Add(time.Second)
		out, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true, LastEstimate: lastRaw, LastActual: session.LastContext, LastForwardEst: session.LastContext})
		if err != nil {
			t.Fatal(err)
		}
		lastRaw = EstimateByteTokens(body)
		final = EstimateByteTokens(out.Body)
		session.LastUsageAt = now
		session.LastContext = final
		session.LastCacheRead = final * 98 / 100
		if lastRaw >= 167000 && firstRaw167 == 0 {
			firstRaw167 = i
		}
		if final >= 167000 && firstFolded167 == 0 {
			firstFolded167 = i
		}
		if out.NewBlocks > 0 {
			commits++
			drained = out.NewNetTokens
			if out.PolicyReason != PolicyWindowEmergency || out.Projected < 160000 || final >= 160000 || drained <= 0 || drained >= 8192 {
				t.Fatalf("step=%d policy=%s projected=%d final=%d drained=%d", i, out.PolicyReason, out.Projected, final, drained)
			}
		}
	}
	t.Logf("raw=%d forwarded=%d first raw >=167k at step=%d commits=%d saved=%d", lastRaw, final, firstRaw167, commits, drained)
	if firstRaw167 == 0 || firstFolded167 != 0 || commits != 1 {
		t.Fatalf("first raw=%d first forwarded=%d commits=%d", firstRaw167, firstFolded167, commits)
	}
}
