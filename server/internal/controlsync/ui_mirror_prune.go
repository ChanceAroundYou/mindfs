package controlsync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

)

func (m *UIMirror) readPointer() string {
	raw, err := os.ReadFile(filepath.Join(m.dir, uiMirrorPointerName))
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(raw))
	if !validUIVersionName(v) {
		return ""
	}
	return v
}

// writePointer 原子替换指针文件。
//
// 先写 `current.new` 再 rename：读指针的一方要么看到旧内容、要么看到新内容，
// 不会读到半行。Windows 上 rename 不能覆盖已存在的目标，退化成「先删后改名」——
// 有一个极短的空窗，但指针缺失的后果是回落到安装目录，不是白屏。
func (m *UIMirror) writePointer(version string) error {
	path := filepath.Join(m.dir, uiMirrorPointerName)
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(version+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err == nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("controlsync: ui mirror pointer: %w", err)
	}
	return nil
}

// prune 只保留当前版本与最近一份完整版本，并清掉所有残留的 tmp 目录。
func (m *UIMirror) prune(keep string) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	type candidate struct {
		name string
		at   time.Time
	}
	var complete []candidate
	for _, e := range entries {
		if !e.IsDir() {
			if strings.HasSuffix(e.Name(), ".tmp") {
				// 文件形态的 tmp（指针写入中断）也清掉。
				os.RemoveAll(filepath.Join(m.dir, e.Name()))
			}
			continue
		}
		name := e.Name()
		dir := filepath.Join(m.dir, name)
		if strings.HasSuffix(name, ".tmp") {
			os.RemoveAll(dir)
			continue
		}
		if name == keep || !m.isComplete(dir) {
			if name != keep && !m.isComplete(dir) {
				// 没写完的版本目录留着只会占空间，也不会被任何指针选中。
				os.RemoveAll(dir)
			}
			continue
		}
		info, statErr := os.Stat(filepath.Join(dir, uiMirrorCompleteMarker))
		at := time.Time{}
		if statErr == nil {
			at = info.ModTime()
		}
		complete = append(complete, candidate{name: name, at: at})
	}
	sort.Slice(complete, func(i, j int) bool { return complete[i].at.After(complete[j].at) })
	for i, c := range complete {
		if i < uiMirrorKeepVersions-1 {
			continue
		}
		os.RemoveAll(filepath.Join(m.dir, c.name))
	}
}
