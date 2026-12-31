package codexsync

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// managedTargetLink falls back to tracked copies on Windows when symlink
// creation is unavailable. The marker prevents adopting an unrelated folder.
func managedTargetLink(p Paths, slot, target string, roots ...string) error {
	err := managedLink(slot, target, roots...)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	info, e := os.Stat(target)
	if e != nil {
		return err
	}
	if !info.IsDir() {
		data, e := os.ReadFile(target)
		if e != nil {
			return e
		}
		return managedTrackedWriteMode(p, slot, data, info.Mode().Perm())
	}
	st, e := os.Lstat(slot)
	created := false
	if os.IsNotExist(e) {
		if e = os.MkdirAll(filepath.Dir(slot), 0755); e != nil {
			return e
		}
		if e = os.Mkdir(slot, 0755); e != nil {
			return e
		}
		created = true
	} else if e != nil {
		return e
	} else if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return err
	}
	marker := filepath.Join(slot, ".mindfs-managed-copy")
	if created {
		if e = os.WriteFile(marker, []byte(target), 0600); e != nil {
			return e
		}
	} else {
		data, e := os.ReadFile(marker)
		if e != nil || string(data) != target {
			return fmt.Errorf("managed adapter: unrecognized copy directory %s", slot)
		}
	}
	wanted := map[string]bool{".mindfs-managed-copy": true}
	e = filepath.WalkDir(target, func(src string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if src == target {
			return nil
		}
		rel, e := filepath.Rel(target, src)
		if e != nil {
			return e
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("managed adapter: unsupported copy source %s", src)
		}
		wanted[rel] = true
		info, e := entry.Info()
		if e != nil {
			return e
		}
		data, e := os.ReadFile(src)
		if e != nil {
			return e
		}
		return managedTrackedWriteMode(p, filepath.Join(slot, rel), data, info.Mode().Perm())
	})
	if e != nil {
		return e
	}
	return filepath.WalkDir(slot, func(path string, entry fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if entry.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(slot, path)
		if e != nil {
			return e
		}
		if !wanted[rel] {
			return fmt.Errorf("managed adapter: stale or local file in copy %s", path)
		}
		return nil
	})
}
