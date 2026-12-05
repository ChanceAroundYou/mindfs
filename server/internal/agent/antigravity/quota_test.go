package antigravity

import "testing"

func TestParseQuotaOutput(t *testing.T) {
	raw := "Gemini Models\tWeekly Limit Remaining\t76%\t2026-12-11T07:02:31Z\n" +
		"Gemini Models\tFive Hour Limit Remaining\t68%\t2026-12-05T04:17:19Z\n" +
		"Claude and GPT models\tWeekly Limit Remaining\t100%\t1970-01-01T00:00:00Z\n" +
		"Claude and GPT models\tFive Hour Limit Remaining\t100%\t1970-01-01T00:00:00Z\n"

	quota := ParseQuotaOutput(raw)
	if !quota.Available {
		t.Fatal("quota should be available")
	}
	if len(quota.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(quota.Buckets))
	}

	gemini := quota.Buckets[0]
	if gemini.Name != "Gemini Models" || len(gemini.Windows) != 2 {
		t.Fatalf("gemini bucket = %#v", gemini)
	}
	weekly := gemini.Windows[0]
	if weekly.ID != "weekly" || weekly.UsedPercent != 24 || weekly.WindowDurationMins != 10080 {
		t.Fatalf("weekly window = %#v", weekly)
	}
	if weekly.ResetsAt != 1796972551 {
		t.Fatalf("weekly resets_at = %d", weekly.ResetsAt)
	}
	fiveHour := gemini.Windows[1]
	if fiveHour.ID != "five_hour" || fiveHour.UsedPercent != 32 || fiveHour.WindowDurationMins != 300 {
		t.Fatalf("five hour window = %#v", fiveHour)
	}

	gpt := quota.Buckets[1]
	for _, window := range gpt.Windows {
		if window.UsedPercent != 0 {
			t.Fatalf("full quota should map to 0 used: %#v", window)
		}
		if window.ResetsAt != 0 {
			t.Fatalf("epoch reset should map to no reset: %#v", window)
		}
	}
}

func TestParseQuotaOutputSkipsNonData(t *testing.T) {
	raw := "Welcome to Antigravity\n" +
		"\n" +
		"Gemini Models\tWeekly Limit Remaining\tabc\t2026-12-11T07:02:31Z\n" +
		"Gemini Models\tWeekly Limit Remaining\t0.5%\tnot-a-time\n"

	quota := ParseQuotaOutput(raw)
	if len(quota.Buckets) != 1 || len(quota.Buckets[0].Windows) != 1 {
		t.Fatalf("quota = %#v", quota)
	}
	window := quota.Buckets[0].Windows[0]
	if window.UsedPercent != 100 {
		t.Fatalf("used_percent = %d, want rounded 99.5 -> 100", window.UsedPercent)
	}
	if window.ResetsAt != 0 {
		t.Fatalf("unparsable reset should be omitted: %#v", window)
	}
}

func TestWindowKindKeepsUnknownLabels(t *testing.T) {
	id, duration := windowKind("Daily Limit Remaining")
	if id != "daily_limit_remaining" || duration != 0 {
		t.Fatalf("windowKind = %q, %d", id, duration)
	}
}
