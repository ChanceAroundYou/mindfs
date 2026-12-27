package proxy

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

func TestHistoryFormatDisableIndependentRefresh(t *testing.T) {
	dir := t.TempDir()
	s := &Server{liveCompact: fold.Config{DisableFile: filepath.Join(dir, "DISABLED")}}
	flag := filepath.Join(dir, "DISABLE_HISTORY_FORMAT")
	if s.historyFormatDisabled() || s.liveCompactDisabled() {
		t.Fatal("initially disabled")
	}
	if err := os.WriteFile(flag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if s.historyFormatDisabled() {
		t.Fatal("cached request changed")
	}
	s.formatDisableCheckedAt = time.Now().Add(-time.Second)
	if !s.historyFormatDisabled() || s.liveCompactDisabled() {
		t.Fatal("format flag not independent")
	}
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	if !s.historyFormatDisabled() {
		t.Fatal("cached flag changed")
	}
	s.formatDisableCheckedAt = time.Now().Add(-time.Second)
	if s.historyFormatDisabled() {
		t.Fatal("format flag did not refresh")
	}
}

func TestHistoryFormatFlagFrozenPerRequest(t *testing.T) {
	s, issue := issuedProjectionFixture(t)
	s.liveCompact.DisableFile = filepath.Join(t.TempDir(), "DISABLED")
	base := issue("one", probeItem)
	if err := s.commitCacheSample(base, usageTotals{Seen: true, InputTokens: 100}); err != nil {
		t.Fatal(err)
	}
	before := issue("one", probeItem+","+probeItem)
	flag := filepath.Join(filepath.Dir(s.liveCompact.DisableFile), "DISABLE_HISTORY_FORMAT")
	if err := os.WriteFile(flag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.formatDisableCheckedAt = time.Now().Add(-time.Second)
	if !s.historyFormatDisabled() || before.probe.trace.DisableFormat {
		t.Fatal("in-flight flag changed")
	}
	if err := s.commitCacheSample(before, usageTotals{Seen: true, InputTokens: 150}); err != nil {
		t.Fatal(err)
	}
	if before.probe.info.Acceptance != "accepted" {
		t.Fatal(before.probe.info)
	}
	paused := issue("one", probeItem+","+probeItem+","+probeItem)
	if !paused.probe.trace.DisableFormat || paused.probe.info.Reason != "ok" || paused.probe.info.Paired == 0 || paused.probe.info.CapacityMatch != "" {
		t.Fatal(paused.probe.info)
	}
	if err := s.commitCacheSample(paused, usageTotals{Seen: true, InputTokens: 200}); err != nil {
		t.Fatal(err)
	}
	if paused.probe.info.Acceptance != "accepted" {
		t.Fatal(paused.probe.info)
	}
}
