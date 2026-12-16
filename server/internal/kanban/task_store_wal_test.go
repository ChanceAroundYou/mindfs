package kanban

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"mindfs/server/internal/fs"
)

func TestTaskStoreEnablesWALAndBusyTimeout(t *testing.T) {
	root := fs.NewRootInfo("wal-root", "wal-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var mode string
	if err := store.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var timeout int
	if err := store.db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if timeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", timeout)
	}
}

// 两个 Store 同时写同一个库文件：没有 WAL + busy_timeout 时并发写会立刻拿到
// SQLITE_BUSY（database is locked），这里断言它们按 busy_timeout 排队通过。
func TestTaskStoreConcurrentWritersDoNotHitDatabaseLocked(t *testing.T) {
	root := fs.NewRootInfo("wal-concurrent", "wal-concurrent", t.TempDir())
	first, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore first: %v", err)
	}
	second, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore second: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })
	t.Cleanup(func() { _ = second.Close() })
	if _, err := first.db.Exec(`CREATE TABLE IF NOT EXISTS wal_probe(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT NOT NULL)`); err != nil {
		t.Fatalf("create probe table: %v", err)
	}

	const writers, rows = 2, 40
	var wg sync.WaitGroup
	errs := make(chan error, writers*rows)
	for w, store := range []*TaskStore{first, second} {
		wg.Add(1)
		go func(worker int, s *TaskStore) {
			defer wg.Done()
			for i := 0; i < rows; i++ {
				if _, err := s.db.Exec(`INSERT INTO wal_probe(v) VALUES(?)`, fmt.Sprintf("w%d-%d", worker, i)); err != nil {
					errs <- err
					return
				}
			}
		}(w, store)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent write failed: %v", err)
	}
	var n int
	if err := first.db.QueryRow(`SELECT COUNT(*) FROM wal_probe`).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if n != writers*rows {
		t.Fatalf("rows = %d, want %d", n, writers*rows)
	}
}
