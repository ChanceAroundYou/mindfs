package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPoolAntigravityQuotaRunsCLIAndCaches(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell script")
	}
	dir := t.TempDir()
	counter := filepath.Join(dir, "counter")
	command := filepath.Join(dir, "agy")
	script := "#!/bin/sh\n" +
		"echo x >> \"$QUOTA_COUNTER\"\n" +
		"printf 'Gemini Models\\tWeekly Limit Remaining\\t76%%\\t2026-12-11T07:02:31Z\\n'\n" +
		"printf 'Gemini Models\\tFive Hour Limit Remaining\\t68%%\\t2026-12-05T04:17:19Z\\n'\n"
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(Config{Agents: []Definition{{
		Name:     "antigravity",
		Command:  command,
		Protocol: ProtocolACP,
		Env:      map[string]string{"QUOTA_COUNTER": counter},
	}}})
	defer pool.CloseAll()

	quota, err := pool.AntigravityQuota(context.Background(), "antigravity")
	if err != nil {
		t.Fatalf("AntigravityQuota: %v", err)
	}
	if len(quota.Buckets) != 1 || len(quota.Buckets[0].Windows) != 2 {
		t.Fatalf("quota = %#v", quota)
	}
	if got := quota.Buckets[0].Windows[0].UsedPercent; got != 24 {
		t.Fatalf("used_percent = %d, want 24", got)
	}

	// A second read inside the TTL must not spawn the CLI again.
	if _, err := pool.AntigravityQuota(context.Background(), "antigravity"); err != nil {
		t.Fatalf("cached AntigravityQuota: %v", err)
	}
	runs, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(runs), "x"); count != 1 {
		t.Fatalf("CLI ran %d times, want 1 (cached)", count)
	}
}

func TestPoolAntigravityQuotaRejectsOtherAgents(t *testing.T) {
	pool := NewPool(Config{Agents: []Definition{{
		Name:     "codex",
		Command:  "codex",
		Protocol: ProtocolCodexSDK,
	}}})
	defer pool.CloseAll()

	if _, err := pool.AntigravityQuota(context.Background(), "codex"); err == nil {
		t.Fatal("expected non-antigravity agent to be rejected")
	}
}
