//go:build windows

package profile

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// lockStateFile 与 lock_unix.go 同一语义：阻塞式独占 LockFileEx，锁的是
// <root>/profiles/.state.json.lock（状态文件本身会被 rename 替换）。
func lockStateFile(statePath string) (func(), error) {
	lockPath := statePath + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("profile: create lock dir: %w", err)
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("profile: open state lock %s: %w", lockPath, err)
	}
	handle := windows.Handle(file.Fd())
	var overlapped windows.Overlapped
	// 不设 LOCKFILE_FAIL_IMMEDIATELY：等前一个写者释放，而不是让状态写入失败。
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &overlapped); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("profile: lock state %s: %w", lockPath, err)
	}
	return func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &overlapped)
		_ = file.Close()
	}, nil
}
