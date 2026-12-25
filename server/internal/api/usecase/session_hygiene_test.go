package usecase

import (
	"testing"
	"time"
)

func hygieneConfig() HygieneConfig {
	return HygieneConfig{
		Enabled:        true,
		ActiveSeconds:  3600,
		ContextPercent: 70,
		IdleGapSeconds: 1800,
	}
}

// seedActive 用 30 分钟一格的观测把活跃时长堆到 hours 小时；格距在 idle gap
// 之内，所以每一格都计入。
func seedActive(tracker *HygieneTracker, root, key string, hours int) {
	base := time.Unix(1_700_000_000, 0)
	for i := 0; i <= hours*2; i++ {
		tracker.ObserveAt(root, key, "claude", base.Add(time.Duration(i)*30*time.Minute))
	}
}

// 三档行为是这次需求的全部：又久又大进入加强提示；只大提示；只久什么
// 都不做。任何一个判据写反，用户要么被永久静音，要么在不该压缩的时候被压缩。
func TestEvaluateHygieneBands(t *testing.T) {
	cfg := hygieneConfig()
	cases := []struct {
		name    string
		active  int
		context int
		want    string
	}{
		{"long and large", 3 * 3600, 200000, HygieneStateHint},
		{"large only", 1800, 200000, HygieneStateNotice},
		{"long only", 3 * 3600, 50000, HygieneStateNormal},
		{"neither", 1800, 50000, HygieneStateNormal},
		{"exactly at both thresholds", 3600, 140000, HygieneStateHint},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: tc.active, ContextTokens: tc.context, ContextWindow: 200000})
			if view.State != tc.want {
				t.Fatalf("state = %q, want %q", view.State, tc.want)
			}
		})
	}
}

// 「大」是窗口的百分比，不是绝对 token 数：同一个 140k 在 Claude 的 200k 窗口上
// 已是七成，在 Codex 的 272k 窗口上还不够。窗口未知时按 200k 基准，这样导入的
// 旧会话与不报窗口的中转也有确定行为，而不是永远进不了提示档。
func TestHygieneContextThresholdIsAPercentageOfTheWindow(t *testing.T) {
	cfg := hygieneConfig()
	// 272000 的 70% = 190400。
	if view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: 3 * 3600, ContextTokens: 190399, ContextWindow: 272000}); view.State != HygieneStateNormal {
		t.Fatalf("below the 272k line = %q, want normal", view.State)
	}
	if view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: 3 * 3600, ContextTokens: 190400, ContextWindow: 272000}); view.State != HygieneStateHint {
		t.Fatalf("at the 272k line = %q, want hint", view.State)
	}
	// 未上报窗口：按 200k 基准，70% = 140000。
	if view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: 3 * 3600, ContextTokens: 139999}); view.State != HygieneStateNormal {
		t.Fatalf("below the 200k fallback line = %q, want normal", view.State)
	}
	if view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: 3 * 3600, ContextTokens: 140000}); view.State != HygieneStateHint {
		t.Fatalf("at the 200k fallback line = %q, want hint", view.State)
	}
	view := EvaluateHygiene(cfg, HygieneSnapshot{ContextWindow: 272000})
	if view.ContextLimit != 190400 || view.ContextWindow != 272000 || view.ContextPercent != 70 {
		t.Fatalf("view does not expose the window arithmetic: %+v", view)
	}
}

func TestEvaluateHygieneDisabledStopsEverything(t *testing.T) {
	cfg := hygieneConfig()
	cfg.Enabled = false
	view := EvaluateHygiene(cfg, HygieneSnapshot{ActiveSeconds: 10 * 3600, ContextTokens: 900000})
	if view.State != HygieneStateDisabled {
		t.Fatalf("state = %q, want disabled", view.State)
	}
	if view.AutoCompactDue {
		t.Fatal("disabled hygiene must never be due")
	}
	if view.TurnsUntilAutoCompact >= 0 {
		t.Fatalf("turns until auto = %d, want -1 when disabled", view.TurnsUntilAutoCompact)
	}
}

func TestHygieneSnapshotDoesNotCreateRecord(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if len(tracker.records) != 0 {
		t.Fatal("snapshot created a record")
	}
}

func TestHygieneCompactionClearsHint(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	seedActive(tracker, "root", "s1", 3)
	// 压缩之后上下文仍然很大（真实压缩只是把历史摘要掉）：清提示不能靠
	// 「掉出大档」这条分支顺带完成，MarkCompacted 必须自己把状态清干净。
	base := time.Unix(1_700_000_000, 0)
	tracker.markCompactedAt("root", "s1", base)
	view := tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if view.ActiveSeconds != 0 || view.TurnsOverLine != 0 || view.State != HygieneStateNotice {
		t.Fatalf("snapshot after compaction = %+v, want fresh active time and no hint", view)
	}
	// 压缩后重新积累够「久」才重新进提示档。
	for i := 1; i <= 4; i++ {
		tracker.ObserveAt("root", "s1", "claude", base.Add(time.Duration(i)*30*time.Minute))
	}
	first := tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if first.State != HygieneStateHint {
		t.Fatalf("state after re-accumulating active time = %q, want hint", first.State)
	}
}

// 活跃时长按间隔累计，空闲超过 idle gap 的那一段不算 —— 挂着过夜不是"持续久"。
func TestHygieneActiveTimeIgnoresIdleGaps(t *testing.T) {
	cfg := hygieneConfig()
	cfg.ActiveSeconds = 3600
	cfg.ContextPercent = 1
	tracker := NewHygieneTracker(cfg)
	base := time.Unix(1_700_000_000, 0)
	tracker.ObserveAt("root", "s1", "claude", base)
	tracker.ObserveAt("root", "s1", "claude", base.Add(30*time.Minute))
	tracker.ObserveAt("root", "s1", "claude", base.Add(30*time.Minute+5*time.Minute))
	// 挂机 4 小时后回来：这一段不能计入。
	tracker.ObserveAt("root", "s1", "claude", base.Add(4*time.Hour+35*time.Minute))
	view := tracker.Snapshot("root", "s1", "claude", 1, 200000)
	if view.ActiveSeconds != 35*60 {
		t.Fatalf("active seconds = %d, want %d", view.ActiveSeconds, 35*60)
	}
}

func TestHygieneSessionsAreIsolated(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	seedActive(tracker, "root", "s1", 3)
	view := tracker.Snapshot("root", "s2", "claude", 200000, 200000)
	// 另一个会话只共享配置，不共享任何计数；它够大但不够久，停在 notice 档。
	if view.State != HygieneStateNotice || view.TurnsOverLine != 0 || view.TurnsUntilAutoCompact != -1 {
		t.Fatalf("session s2 inherited s1 state: %+v", view)
	}
}

func TestHygieneConfigHarnessOverride(t *testing.T) {
	cfg := HygieneConfig{
		Enabled:        true,
		ActiveSeconds:  3600,
		ContextPercent: 70,
		Harness: map[string]HygieneConfig{
			"codex": {ContextPercent: 80},
		},
	}
	tracker := NewHygieneTracker(cfg)
	codex := tracker.ConfigFor("codex")
	if codex.ContextPercent != 80 {
		t.Fatalf("codex override = %+v", codex)
	}
	if codex.ActiveSeconds != 3600 || !codex.Enabled {
		t.Fatalf("codex override dropped global fields: %+v", codex)
	}
	claude := tracker.ConfigFor("claude")
	if claude.ContextPercent != 70 {
		t.Fatalf("claude inherited codex override: %+v", claude)
	}
}

func TestCompactPendingAndErrorAreVisibleInSnapshot(t *testing.T) {
	tracker := NewHygieneTracker(hygieneConfig())
	view := tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if view.CompactPending || view.CompactError != "" {
		t.Fatalf("fresh snapshot = %+v", view)
	}

	tracker.MarkCompactPending("root", "s1")
	view = tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if !view.CompactPending {
		t.Fatalf("compact pending not visible: %+v", view)
	}

	tracker.FinishCompact("root", "s1", "codex thread error: token expired\nplease sign in again")
	view = tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if view.CompactPending {
		t.Fatalf("finished compact still pending: %+v", view)
	}
	if want := "codex thread error: token expired please sign in again"; view.CompactError != want {
		t.Fatalf("compact error = %q, want %q", view.CompactError, want)
	}

	tracker.MarkCompactPending("root", "s1")
	view = tracker.Snapshot("root", "s1", "claude", 200000, 200000)
	if !view.CompactPending || view.CompactError != "" {
		t.Fatalf("a new compact must clear the previous error: %+v", view)
	}
}

func TestHygieneWindowSourceAndReminderAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		window, limit int
		reported      bool
	}{
		{258400, 180880, true},
		{200000, 140000, true},
		{475000, 332500, true},
		{0, 140000, false},
	} {
		view := EvaluateHygiene(hygieneConfig(), HygieneSnapshot{ContextTokens: 240000, ContextWindow: tc.window})
		if view.ContextWindowReported != tc.reported || view.ContextLimit != tc.limit ||
			(tc.reported && view.ContextWindow != tc.window) || view.AutoCompactDue {
			t.Fatalf("window %d: %+v", tc.window, view)
		}
	}
}
