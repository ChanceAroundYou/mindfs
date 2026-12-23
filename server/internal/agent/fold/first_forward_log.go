package fold

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	FirstForwardLogDirName     = "first-forward"
	FirstForwardReadLogDirName = "first-forward-reads"
	firstForwardLogMaxBytes    = 1 << 20
	firstForwardLogKeepLines   = 4000
)

// FirstForwardLog persists first-forward compactions per session so a proxy
// restart can restore the same compact representation by archive name.
type FirstForwardLog struct {
	dir  string
	path string
	mu   sync.Mutex
}

func NewFirstForwardLog(archiveDir, sessionKey string) *FirstForwardLog {
	if archiveDir == "" || sessionKey == "" {
		return nil
	}
	dir := filepath.Join(archiveDir, FirstForwardLogDirName)
	return &FirstForwardLog{dir: dir, path: filepath.Join(dir, SessionFileName(sessionKey))}
}

func (l *FirstForwardLog) Append(records []FirstForwardRecord) {
	if l == nil || len(records) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return
	}
	_ = os.Chmod(l.dir, 0o700)
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	encoder := json.NewEncoder(file)
	for _, record := range records {
		if record.Name == "" {
			continue
		}
		if err := encoder.Encode(record); err != nil {
			break
		}
	}
	info, statErr := file.Stat()
	_ = file.Close()
	if statErr == nil && info.Size() > firstForwardLogMaxBytes {
		l.compactLocked()
	}
}

func (l *FirstForwardLog) compactLocked() {
	records, err := readFirstForwardLog(l.path, firstForwardLogKeepLines)
	if err != nil {
		return
	}
	writeFirstForwardLog(l.path, records)
}

func (l *FirstForwardLog) Load() []FirstForwardRecord {
	if l == nil {
		return nil
	}
	records, err := readFirstForwardLog(l.path, 0)
	if err != nil {
		return nil
	}
	return records
}

func readFirstForwardLog(path string, keep int) ([]FirstForwardRecord, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()
	var records []FirstForwardRecord
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var record FirstForwardRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil || record.Name == "" {
			continue
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		return records, err
	}
	if keep > 0 && len(records) > keep {
		records = records[len(records)-keep:]
	}
	return records, nil
}

func writeFirstForwardLog(path string, records []FirstForwardRecord) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".first-forward-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			_ = temp.Close()
			return err
		}
		if _, err := temp.Write(append(line, '\n')); err != nil {
			_ = temp.Close()
			return err
		}
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// AppendFirstForwardRead records one read-back event in a per-session JSONL
// log. Content is never accepted by this API, so it cannot leak into logs.
func AppendFirstForwardRead(archiveDir, sessionKey string, event FirstForwardReadEvent) {
	if archiveDir == "" || sessionKey == "" {
		return
	}
	dir := filepath.Join(archiveDir, FirstForwardReadLogDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = os.Chmod(dir, 0o700)
	path := filepath.Join(dir, SessionFileName(sessionKey))
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	line, err := json.Marshal(event)
	if err != nil {
		return
	}
	_, _ = file.Write(append(line, '\n'))
}

// LoadFirstForwardReadStats replays the read-back log into cumulative counters.
func LoadFirstForwardReadStats(archiveDir, sessionKey string) FirstForwardReadStats {
	var stats FirstForwardReadStats
	if archiveDir == "" || sessionKey == "" {
		return stats
	}
	path := filepath.Join(archiveDir, FirstForwardReadLogDirName, SessionFileName(sessionKey))
	file, err := os.Open(path)
	if err != nil {
		return stats
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		var event FirstForwardReadEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			continue
		}
		if event.Archive == "" {
			continue
		}
		stats.Add(event)
	}
	return stats
}

// firstForwardLogFiles lists persisted first-forward and read-back logs for
// sweep protection and retention pruning.
func (a *ArchiveStore) firstForwardLogFiles() []string {
	if a == nil || a.dir == "" {
		return nil
	}
	var paths []string
	for _, name := range []string{FirstForwardLogDirName, FirstForwardReadLogDirName} {
		dir := filepath.Join(a.dir, name)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
				continue
			}
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

func (a *ArchiveStore) referencedFirstForwardAfter(cutoff time.Time) map[string]struct{} {
	out := make(map[string]struct{})
	for _, path := range a.firstForwardLogFiles() {
		if strings.HasSuffix(path, ".jsonl") && filepath.Base(filepath.Dir(path)) == FirstForwardReadLogDirName {
			continue
		}
		records, err := readFirstForwardLog(path, 0)
		if err != nil {
			continue
		}
		for _, record := range records {
			if record.Name == "" || record.TS < cutoff.Unix() {
				continue
			}
			out[record.Name] = struct{}{}
		}
	}
	return out
}
