package fold

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The sweep deletes archives by age and by disk pressure. A pointer already
// inside the model's context cannot survive its archive disappearing: the next
// request would either point at a missing file or — because renderPointer
// refuses a missing archive — silently unfold the block and resend the whole
// prefix. So a referenced archive is never deleted, in either phase.

func writeArchive(t *testing.T, store *ArchiveStore, text string) string {
	t.Helper()
	path, err := store.Write(text)
	if err != nil {
		t.Fatalf("archive write: %v", err)
	}
	return path
}

func ageFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestSweepKeepsReferencedArchive(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	kept := writeArchive(t, store, strings.Repeat("kept", 100))
	dropped := writeArchive(t, store, strings.Repeat("dropped", 100))
	ageFile(t, kept, 2*time.Hour)
	ageFile(t, dropped, 2*time.Hour)

	store.SweepProtected(time.Now(), map[string]struct{}{filepath.Base(kept): {}})

	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("referenced archive was swept: %v", err)
	}
	if _, err := os.Stat(dropped); !os.IsNotExist(err) {
		t.Fatalf("unreferenced archive survived the retention sweep: %v", err)
	}
}

// Protection wins over the byte cap too: going over the cap only degrades new
// folds (they stay whole), while deleting a referenced file corrupts the
// conversation that is already running.
func TestSweepProtectionWinsOverByteCap(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, 1)
	kept := writeArchive(t, store, strings.Repeat("kept", 100))
	dropped := writeArchive(t, store, strings.Repeat("dropped", 100))

	store.SweepProtected(time.Now(), map[string]struct{}{filepath.Base(kept): {}})

	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("referenced archive was swept under cap pressure: %v", err)
	}
	if _, err := os.Stat(dropped); !os.IsNotExist(err) {
		t.Fatalf("unreferenced archive survived cap pressure: %v", err)
	}
}

// A session that has not folded since the last restart has no in-memory set;
// its commit log is the only record that the archive is still referenced.
func TestSweepProtectsArchiveNamedByCommitLog(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	path := writeArchive(t, store, strings.Repeat("persisted", 100))
	ageFile(t, path, 2*time.Hour)

	log := NewCommitLog(dir, "session-persisted")
	log.Append([]CommitRecord{{TS: time.Now().Unix(), Name: filepath.Base(path), Bytes: 900}})

	store.SweepProtected(time.Now(), nil)

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("archive named by a live commit log was swept: %v", err)
	}
}

// Once a commit is outside the retention window the protection it grants is
// gone as well — otherwise the commit logs would pin archives forever.
func TestSweepDropsArchiveWhoseCommitExpired(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	path := writeArchive(t, store, strings.Repeat("expired", 100))
	ageFile(t, path, 3*time.Hour)

	log := NewCommitLog(dir, "session-expired")
	log.Append([]CommitRecord{{TS: time.Now().Add(-3 * time.Hour).Unix(), Name: filepath.Base(path), Bytes: 900}})
	ageFile(t, filepath.Join(dir, CommitLogDirName, filepath.Base(log.path)), 3*time.Hour)

	store.SweepProtected(time.Now(), nil)

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("archive of an expired commit survived: %v", err)
	}
	if _, err := os.Stat(log.path); !os.IsNotExist(err) {
		t.Fatalf("expired commit log was not pruned: %v", err)
	}
}

// SweepProtectedLazy defers the live-set computation until the sweep has
// actually won the rate-limit gate: callers on every fold no longer pay for
// the protection set on throttled calls.
func TestSweepProtectedLazySkipsCallbackWhenThrottled(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	now := time.Now()
	store.SweepProtected(now, nil) // consume the first sweep window

	var called int32
	store.SweepProtectedLazy(now.Add(time.Minute), func() map[string]struct{} {
		atomic.AddInt32(&called, 1)
		return nil
	})
	if got := atomic.LoadInt32(&called); got != 0 {
		t.Fatalf("callback ran inside the throttle window: calls=%d", got)
	}

	store.SweepProtectedLazy(now.Add(archiveScanInterval), func() map[string]struct{} {
		atomic.AddInt32(&called, 1)
		return nil
	})
	if got := atomic.LoadInt32(&called); got != 1 {
		t.Fatalf("callback did not run after the window expired: calls=%d", got)
	}
}

// The callback result must feed the same protection path: a live-set name is
// kept even under retention pressure.
func TestSweepProtectedLazyAppliesCallbackProtection(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	kept := writeArchive(t, store, strings.Repeat("kept", 100))
	dropped := writeArchive(t, store, strings.Repeat("dropped", 100))
	ageFile(t, kept, 2*time.Hour)
	ageFile(t, dropped, 2*time.Hour)

	store.SweepProtectedLazy(time.Now(), func() map[string]struct{} {
		return map[string]struct{}{filepath.Base(kept): {}}
	})

	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("lazy-protected archive was swept: %v", err)
	}
	if _, err := os.Stat(dropped); !os.IsNotExist(err) {
		t.Fatalf("unprotected archive survived the retention sweep: %v", err)
	}
}

// Concurrent callers at the edge of the window must sweep once and invoke the
// callback exactly once: lastSweep is claimed under the lock before the
// callback runs.
func TestSweepProtectedLazyConcurrentCallbackRunsOnce(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	now := time.Now()

	var calls int64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store.SweepProtectedLazy(now, func() map[string]struct{} {
				atomic.AddInt64(&calls, 1)
				return nil
			})
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt64(&calls); got != 1 {
		t.Fatalf("callback ran %d times concurrently, want exactly 1", got)
	}
}

// nil-safety and a nil callback are no-ops, matching SweepProtected.
func TestSweepProtectedLazyNilSafe(t *testing.T) {
	var missing *ArchiveStore
	missing.SweepProtectedLazy(time.Now(), func() map[string]struct{} { return nil })

	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	store.SweepProtectedLazy(time.Now(), nil) // must not panic; nothing to protect
}
