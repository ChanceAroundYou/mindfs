package fold

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"
)

func TestHistoryFormatPauseAndColdResume(t *testing.T) {
	baseBody := `{"input":[{"x":1}]}`
	nextBody := `{"input":[{"x":1},{"x":2}]}`
	whitespace := `{ "input" : [ {"x":1}, {"x":2} ]}`
	base := historyScan(baseBody, HistoryPoint{})
	scan := func(body string, point HistoryPoint, disabled bool) HistoryProbe {
		p := HistoryProbe{Base: point, DisableFormat: disabled}
		b := []byte(body)
		p.scan(b, &Conversation{HistoryEnd: len(b) - 2})
		p.verified(b, b, nil, nil, nil, -1)
		return p
	}
	enabled := scan(nextBody, base.Current, false)
	paused := scan(nextBody, base.Current, true)
	if enabled.Reason != paused.Reason || enabled.Tail != paused.Tail || enabled.Fresh != paused.Fresh || enabled.Affected != paused.Affected {
		t.Fatalf("strict fields changed: %+v %+v", enabled, paused)
	}
	if paused.HistoryDetail != "" || paused.CapacityMatch != "" {
		t.Fatalf("diagnostics not paused: %+v", paused)
	}
	changed := scan(whitespace, base.Current, true)
	if changed.Reason != "history_changed" || changed.CapacityMatch != "" {
		t.Fatalf("paused whitespace: %+v", changed)
	}
	cold := scan(whitespace, paused.Current, false)
	if cold.CapacityMatch != "" {
		t.Fatalf("resumed without baseline: %+v", cold)
	}
	warm := scan(whitespace, cold.Current, false)
	if warm.CapacityMatch != "strict" {
		t.Fatalf("baseline not rebuilt: %+v", warm)
	}
}

func TestHistoryFormatPausePreservesReplayAndReadback(t *testing.T) {
	dir := t.TempDir()
	archive := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	engine := NewEngine(phase1Config(), &fakeAdapter{}, archive, NewPointerCache())
	session := phase1Session()
	a, b := phase1Item('a', 20000), phase1Item('b', 20000)
	body := phase1Body(a, b)
	now := time.Now()
	first, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true, HistoryProbe: &HistoryProbe{}})
	if err != nil || first.NewBlocks != 2 {
		t.Fatalf("initial fold: %+v %v", first, err)
	}
	on, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true, HistoryProbe: &HistoryProbe{}})
	if err != nil {
		t.Fatal(err)
	}
	off, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true, HistoryProbe: &HistoryProbe{DisableFormat: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(on.Body, off.Body) || on.Verdict != off.Verdict || on.StickyBlocks != off.StickyBlocks || off.StickyBlocks != 2 {
		t.Fatal("pause changed replay or gate")
	}
	for _, original := range []string{a, b} {
		data, _, err := archive.ReadRange(filepath.Base(archive.PathFor(original)), 0, int64(len(original)))
		if err != nil || string(data) != original {
			t.Fatalf("readback mismatch: %v", err)
		}
	}
}
