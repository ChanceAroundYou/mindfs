package mindfs

// 文件修改时间仅能描述工作区，不能排除外部副作用，也不能授权重发。

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
)

var errWriteEvidenceFound = errors.New("write evidence found")

// runflowNodeWorkspaceWritesSinceStart 扫描节点实际使用的物理目录。
// known=false 表示无法判断（路径解析失败、StartedAt 缺失、遍历出错），
// 调用方必须按「可能有副作用」处理。
func (s *Service) runflowNodeWorkspaceWritesSinceStart(ctx context.Context, store *TaskStore, taskID string, nr RunflowNode) (wrote, known bool) {
	started := nr.StartedAt
	if started.IsZero() {
		return false, false
	}
	dir := strings.TrimSpace(nr.WorktreePath)
	if dir == "" {
		task, err := store.GetTask(ctx, taskID)
		if err != nil {
			return false, false
		}
		dir = strings.TrimSpace(task.WorktreePath)
		if dir == "" && s != nil && s.Roots != nil {
			root, err := s.Roots.GetRoot(task.RootID)
			if err != nil {
				return false, false
			}
			dir = strings.TrimSpace(root.RootPath)
		}
	}
	if dir == "" {
		return false, false
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(started) {
			return errWriteEvidenceFound
		}
		return nil
	})
	if errors.Is(err, errWriteEvidenceFound) {
		return true, true
	}
	if err != nil {
		return false, false
	}
	return false, true
}
