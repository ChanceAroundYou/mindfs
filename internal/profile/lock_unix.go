//go:build !windows

package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockStateFile 对 <root>/profiles/.state.json.lock 加阻塞式独占 flock，
// 覆盖「读状态 → 改状态 → 写状态 → 写 active 指针」整个临界区。
//
// 锁文件必须独立于 .state.json：状态是用临时文件 + rename 原子替换的，
// 直接 flock 状态文件会让不同进程锁到不同 inode，形同没锁。
func lockStateFile(statePath string) (func(), error) {
	lockPath := statePath + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("profile: create lock dir: %w", err)
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("profile: open state lock %s: %w", lockPath, err)
	}
	fd := int(file.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("profile: lock state %s: %w", lockPath, err)
	}
	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
