package fold

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArchiveReadRangeValidatesAndSlices(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	text := "0123456789abcdef"
	path, err := store.Write(text)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(path)
	full, total, err := store.ReadRange(name, 0, 0)
	if err != nil || string(full) != text || total != int64(len(text)) {
		t.Fatalf("full read = %q %d %v", full, total, err)
	}
	part, total, err := store.ReadRange(name, 4, 6)
	if err != nil || string(part) != "456789" || total != int64(len(text)) {
		t.Fatalf("range read = %q %d %v", part, total, err)
	}
	tail, _, err := store.ReadRange(name, 12, 1000)
	if err != nil || string(tail) != "cdef" {
		t.Fatalf("tail read = %q %v", tail, err)
	}
	empty, _, err := store.ReadRange(name, int64(len(text)), 0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("eof read = %q %v", empty, err)
	}
	if _, _, err := store.ReadRange(name, int64(len(text)+1), 0); !errors.Is(err, ErrArchiveRange) {
		t.Fatalf("offset beyond EOF err = %v", err)
	}
	if _, _, err := store.ReadRange(name, -1, 0); !errors.Is(err, ErrArchiveRange) {
		t.Fatalf("negative offset err = %v", err)
	}
	if _, _, err := store.ReadRange("../"+name, 0, 0); !errors.Is(err, ErrArchiveInvalidName) {
		t.Fatalf("traversal err = %v", err)
	}
	if _, _, err := store.ReadRange("abcdef012345abcdef012345.txt", 0, 0); !errors.Is(err, ErrArchiveNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	linkName := "abcdefabcdefabcdefabcdef.txt"
	if err := os.Symlink(path, filepath.Join(dir, linkName)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadRange(linkName, 0, 0); !errors.Is(err, ErrArchiveNotRegular) {
		t.Fatalf("symlink err = %v", err)
	}
	dirName := "000000000000000000000000.txt"
	if err := os.Mkdir(filepath.Join(dir, dirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadRange(dirName, 0, 0); !errors.Is(err, ErrArchiveNotRegular) {
		t.Fatalf("directory err = %v", err)
	}
}

func TestFirstForwardReadStatsPersistWithoutContent(t *testing.T) {
	dir := t.TempDir()
	const sessionKey = "session-read-stats"
	secret := "TOP-SECRET-CONTENT-DO-NOT-LOG"
	events := []FirstForwardReadEvent{
		{TS: 10, Archive: "0123456789ab0123456789ab.txt", Offset: 0, Limit: 0, Returned: 100, Total: 100, OK: true},
		{TS: 11, Archive: "0123456789ab0123456789ab.txt", Offset: 10, Limit: 5, Returned: 5, Total: 100, OK: true},
		{TS: 12, Archive: "0123456789ab0123456789ab.txt", Offset: 0, Limit: 0, OK: false, FailureReason: "not_owned"},
	}
	for _, event := range events {
		AppendFirstForwardRead(dir, sessionKey, event)
	}
	stats := LoadFirstForwardReadStats(dir, sessionKey)
	if stats.Reads != 3 || stats.FullReads != 1 || stats.RangeReads != 1 ||
		stats.Failures != 1 || stats.Bytes != 105 || stats.FailureReasons["not_owned"] != 1 {
		t.Fatalf("read stats = %+v", stats)
	}
	logPath := filepath.Join(dir, FirstForwardReadLogDirName, SessionFileName(sessionKey))
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("read log leaked content")
	}
	if strings.Contains(string(raw), "TOP-SECRET") {
		t.Fatalf("read log leaked secret fixture")
	}
}

func TestFirstForwardStateRestoresFromLogAndTracksPreservation(t *testing.T) {
	dir := t.TempDir()
	const sessionKey = "session-restore"
	record := FirstForwardRecord{
		TS: 123, Name: "abcdef012345abcdef012345.txt", Category: FirstForwardRepeatedLog,
		OriginalBytes: 5000, CompactBytes: 400, Lines: 100,
	}
	log := NewFirstForwardLog(dir, sessionKey)
	log.Append([]FirstForwardRecord{record})
	state := NewFirstForwardState(NewFirstForwardLog(dir, sessionKey))
	if state.RestoredCount() != 1 {
		t.Fatalf("restored count = %d", state.RestoredCount())
	}
	got, ok := state.RestoredRecord(record.Name)
	if !ok || got != record {
		t.Fatalf("restored record = %+v ok=%v", got, ok)
	}
	if names := state.ProtectedNames(); len(names) != 1 || names[0] != record.Name {
		t.Fatalf("restored protected names = %v", names)
	}
	key := PointerCacheKey{1, 2}
	for _, reason := range []string{FirstForwardPreserveUser, FirstForwardPreserveSource, FirstForwardPreserveProof, FirstForwardPreserveResearch} {
		other := PointerCacheKey{uint64(len(reason)), 9}
		state.Keep(other, reason)
		if !state.blocksHistory(Candidate{Key: other, Recent: true}) {
			t.Fatalf("reason %q should be preserved", reason)
		}
	}
	state.Keep(key, FirstForwardPreserveUnknown)
	if state.blocksHistory(Candidate{Key: key}) {
		t.Fatalf("uncertain content must not be permanently excluded from historical folding")
	}
	entry := FirstForwardEntry{Record: record, Path: filepath.Join(dir, record.Name), Literal: PointerMarker + " x"}
	if !state.AdoptRestored(key, entry) {
		t.Fatalf("adopt restored failed")
	}
	if state.RestoredCount() != 0 || !state.Has(key) {
		t.Fatalf("after adopt restored=%d has=%v", state.RestoredCount(), state.Has(key))
	}
}

func TestArchiveSweepProtectsFirstForwardReferencedFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(100000, 0)
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	store.sweepEvery = 0
	path, err := store.Write("protected first-forward content")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(path)
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	record := FirstForwardRecord{TS: now.Unix() - 60, Name: name, Category: FirstForwardRepeatedLog, OriginalBytes: 30}
	NewFirstForwardLog(dir, "sweep-session").Append([]FirstForwardRecord{record})
	store.SweepProtected(now, nil)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("first-forward referenced archive was swept: %v", err)
	}
}
