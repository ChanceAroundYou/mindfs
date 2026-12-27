package fold

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Content-addressed archive for folded tool output.
//
// Layout: <config-dir>/context/<sha256(text)[:24]>.txt
//
// No session segment, deliberately. The session key changes on worktree
// repoint, fork, and idle-close-reopen; putting it in the path would make every
// existing pointer reference a different path the moment the key changes,
// which is a full prefix-cache break plus orphaned archives. Content addressing
// is also what makes folded text deduplicated for free: the same file read
// twice in two sessions is stored once.
//
// The archive lives in the same trust domain as the transcript (the account is
// a configuration profile, not a security boundary — AGENTS.md fact 4). It is
// still 0700/0600 so other local users cannot read it.
const (
	archiveDirName    = "context"
	archiveMinHash    = 24
	ArchiveSuffix     = ".txt"
	archiveTempPrefix = ".tmp-"
	// archiveScanInterval is the minimum gap between GC runs. The proxy may
	// restart often; a startup scan plus one per hour is enough.
	archiveScanInterval = time.Hour
)

type ArchiveStore struct {
	dir        string
	retention  time.Duration
	maxBytes   int64
	sweepEvery time.Duration

	mu        sync.Mutex
	lastSweep time.Time
	// failedKeys memoizes texts that could not be written, so the same block is
	// not retried on every turn of a long session. A disk-full node would
	// otherwise retry a multi-megabyte write on every request.
	failed map[[archiveMinHash]byte]struct{}
}

func NewArchiveStore(dir string, retention time.Duration, maxBytes int64) *ArchiveStore {
	if retention <= 0 {
		retention = DefaultRetention
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxArchiveBytes
	}
	return &ArchiveStore{
		dir:        dir,
		retention:  retention,
		maxBytes:   maxBytes,
		sweepEvery: archiveScanInterval,
		failed:     make(map[[archiveMinHash]byte]struct{}),
	}
}

func archiveName(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12]) + ArchiveSuffix
}

// Dir is the directory the store writes into. Callers that derive their own
// files from the archive layout (the per-session commit logs) need it; the
// directory itself is fixed at construction.
func (a *ArchiveStore) Dir() string {
	if a == nil {
		return ""
	}
	return a.dir
}

func (a *ArchiveStore) path(text string) string {
	return filepath.Join(a.dir, archiveName(text))
}

// PathFor returns the content-addressed path a text would be archived at,
// without writing the file. The probe path uses it to render the same pointer
// card the real render would produce, so its token cost matches.
func (a *ArchiveStore) PathFor(text string) string {
	if a == nil || a.dir == "" {
		return ""
	}
	return a.path(text)
}

// write stores text and returns its absolute path. It is idempotent: a second
// write of the same text is a stat, not a copy.
//
// A write failure is reported to the caller so the block stays unfolded; the
// pointer would otherwise reference a file that does not exist, which is worse
// than not folding at all (the model would be told to Read a missing file).
func (a *ArchiveStore) Write(text string) (string, error) {
	if a == nil || a.dir == "" {
		return "", fmt.Errorf("archive: no directory configured")
	}
	name := archiveName(text)
	path := filepath.Join(a.dir, name)

	a.mu.Lock()
	if a.failed != nil {
		key := sha256.Sum256([]byte(text))
		var prefix [archiveMinHash]byte
		copy(prefix[:], key[:archiveMinHash])
		if _, bad := a.failed[prefix]; bad {
			a.mu.Unlock()
			return "", fmt.Errorf("archive: write previously failed")
		}
	}
	a.mu.Unlock()

	if info, err := os.Stat(path); err == nil && info.Size() == int64(len(text)) {
		return path, nil
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		a.RecordFailure(text)
		return "", err
	}
	// MkdirAll leaves an existing directory's mode alone, and <config-dir> is
	// user-controlled (a permissive umask or a hand-made directory would leave
	// 0755). Tighten it; a failure here is not fatal for the write.
	_ = os.Chmod(a.dir, 0o700)
	temp, err := os.CreateTemp(a.dir, archiveTempPrefix+"*")
	if err != nil {
		a.RecordFailure(text)
		return "", err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if _, err := io.WriteString(temp, text); err != nil {
		_ = temp.Close()
		a.RecordFailure(text)
		return "", err
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		a.RecordFailure(text)
		return "", err
	}
	if err := temp.Close(); err != nil {
		a.RecordFailure(text)
		return "", err
	}
	if err := os.Rename(tempName, path); err != nil {
		a.RecordFailure(text)
		return "", err
	}
	return path, nil
}

func (a *ArchiveStore) RecordFailure(text string) {
	sum := sha256.Sum256([]byte(text))
	var prefix [archiveMinHash]byte
	copy(prefix[:], sum[:archiveMinHash])
	a.mu.Lock()
	if a.failed == nil {
		a.failed = make(map[[archiveMinHash]byte]struct{})
	}
	a.failed[prefix] = struct{}{}
	a.mu.Unlock()
}

// sweep enforces the retention window and the byte cap without a protection
// set. Kept for callers that have no sessions to protect (tests, diagnostics).
func (a *ArchiveStore) Sweep(now time.Time) {
	a.SweepProtected(now, nil)
}

// sweepProtected enforces the retention window and the byte cap. It runs at
// most once per archiveScanInterval; callers may call it on every fold without
// paying for a directory walk each time.
//
// Order of deletion: files older than the retention window first, then oldest
// first until the total fits under the cap.
//
// Files still referenced are never deleted, in either phase: `live` carries the
// archive names of this process's commitments, and the persisted commit logs
// (within the same retention window) cover sessions that have not folded since
// the last restart. Deleting a referenced archive is the one failure that
// cannot be repaired: the pointer is already inside the model's context, so the
// block would silently unfold and the prefix would be resent at full price.
// When protection alone keeps the directory over the cap it stays over the cap
// and says so; folding then degrades (new blocks stay whole) instead.
func (a *ArchiveStore) SweepProtected(now time.Time, live map[string]struct{}) {
	if a == nil || a.dir == "" {
		return
	}
	a.mu.Lock()
	if !a.lastSweep.IsZero() && now.Sub(a.lastSweep) < a.sweepEvery {
		a.mu.Unlock()
		return
	}
	a.lastSweep = now
	a.mu.Unlock()

	a.runSweep(now, live)
}

// SweepProtectedLazy is SweepProtected with the live set computed on demand.
// Callers on every fold no longer pay to build the protection set when the
// sweep is throttled: `live` runs only after this call has claimed the sweep
// window under the lock and released it, and at most one concurrent caller
// wins the window, so the callback runs at most once per window.
func (a *ArchiveStore) SweepProtectedLazy(now time.Time, live func() map[string]struct{}) {
	if a == nil || a.dir == "" {
		return
	}
	a.mu.Lock()
	if !a.lastSweep.IsZero() && now.Sub(a.lastSweep) < a.sweepEvery {
		a.mu.Unlock()
		return
	}
	a.lastSweep = now
	a.mu.Unlock()

	var set map[string]struct{}
	if live != nil {
		set = live()
	}
	a.runSweep(now, set)
}

// runSweep is the sweep body shared by SweepProtected and SweepProtectedLazy;
// callers must have claimed the window and released the lock first.
func (a *ArchiveStore) runSweep(now time.Time, live map[string]struct{}) {
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[live-compact] archive-sweep read=%v", err)
		}
		return
	}
	cutoff := now.Add(-a.retention)
	protected := a.referencedAfter(cutoff)
	for name := range live {
		protected[name] = struct{}{}
	}
	type candidate struct {
		name    string
		path    string
		size    int64
		modTime time.Time
	}
	var files []candidate
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ArchiveSuffix) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, candidate{
			name:    entry.Name(),
			path:    filepath.Join(a.dir, entry.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
	}
	removed, keptProtected, freed := 0, 0, int64(0)
	drop := func(item candidate) {
		if _, ok := protected[item.name]; ok {
			keptProtected++
			return
		}
		if err := os.Remove(item.path); err != nil {
			return
		}
		removed++
		freed += item.size
		total -= item.size
	}
	kept := files[:0]
	for _, item := range files {
		if now.Sub(item.modTime) > a.retention {
			drop(item)
			continue
		}
		kept = append(kept, item)
	}
	files = kept
	if total > a.maxBytes {
		sort.Slice(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
		for _, item := range files {
			if total <= a.maxBytes {
				break
			}
			drop(item)
		}
	}
	if removed > 0 || keptProtected > 0 {
		log.Printf("[live-compact] archive-sweep removed=%d freed_bytes=%d remaining_bytes=%d protected=%d over_cap=%t",
			removed, freed, total, keptProtected, total > a.maxBytes)
	}
	a.pruneCommitLogs(cutoff)
}

// pruneCommitLogs drops commit logs that have not been written for longer than
// the archive retention window. Their records are already outside the
// protection horizon, so the archives they name are sweepable; keeping the logs
// would only pin dead sessions' file names forever.
func (a *ArchiveStore) pruneCommitLogs(cutoff time.Time) {
	paths := append(a.commitLogFiles(), a.firstForwardLogFiles()...)
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(path)
	}
}

// ValidateArchiveName accepts only the content-addressed base name produced by
// ArchiveStore. Rejecting separators and any other shape keeps read-back
// strictly inside the archive directory.
func ValidateArchiveName(name string) bool {
	if len(name) != archiveMinHash+len(ArchiveSuffix) || !strings.HasSuffix(name, ArchiveSuffix) {
		return false
	}
	for i := 0; i < archiveMinHash; i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

var (
	ErrArchiveInvalidName = fmt.Errorf("archive: invalid name")
	ErrArchiveNotFound    = fmt.Errorf("archive: not found")
	ErrArchiveNotRegular  = fmt.Errorf("archive: not a regular file")
	ErrArchiveRange       = fmt.Errorf("archive: invalid range")
)

// ReadRange reads a byte range from an archived original. offset is a
// zero-based byte offset; limit <= 0 reads through the end. The path is
// validated as a canonical archive basename and opened only after an Lstat
// regular-file check, so a symlink or traversal cannot escape the store.
func (a *ArchiveStore) ReadRange(name string, offset, limit int64) ([]byte, int64, error) {
	if a == nil || a.dir == "" || !ValidateArchiveName(name) {
		return nil, 0, ErrArchiveInvalidName
	}
	path := filepath.Join(a.dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrArchiveNotFound
		}
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, 0, ErrArchiveNotRegular
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, ErrArchiveNotFound
		}
		return nil, 0, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	total := stat.Size()
	if offset < 0 || limit < 0 || offset > total {
		return nil, total, ErrArchiveRange
	}
	end := total
	if limit > 0 && limit < total-offset {
		end = offset + limit
	}
	if end < offset {
		end = offset
	}
	size := end - offset
	if size == 0 {
		return []byte{}, total, nil
	}
	buf := make([]byte, size)
	n, err := file.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, total, err
	}
	return buf[:n], total, nil
}
