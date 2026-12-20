package fs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/apperr"
	configpkg "mindfs/server/internal/config"
)

var ErrRootNameConflict = errors.New("root name already exists")

type Registry struct {
	mu    sync.Mutex
	path  string
	dirs  map[string]RootInfo
	order []string

	// metaRoot 非空表示本注册表属于某个非主账户：装载与新增的每个根都会被盖上
	// MetaRoot，其 meta（会话库/任务库/文件元数据）只落在这个账户私有目录下。
	metaRoot string
}

func NewRegistry(path string) *Registry {
	return &Registry{path: path, dirs: make(map[string]RootInfo)}
}

// NewRegistryAt 建一个归属指定账户的注册表。metaRoot 为空即主账户（沿用旧行为）。
func NewRegistryAt(path, metaRoot string) *Registry {
	return &Registry{path: path, dirs: make(map[string]RootInfo), metaRoot: strings.TrimSpace(metaRoot)}
}

func NewDefaultRegistry() (*Registry, error) {
	configDir, err := configpkg.MindFSConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(configDir, "registry.json")
	return NewRegistry(path), nil
}

// stamp 给根盖上本账户的 meta 根（主账户保持不动）。
func (r *Registry) stamp(info RootInfo) RootInfo {
	info.MetaRoot = r.metaRoot
	return info
}

// MetaRoot 返回本注册表的账户私有 meta 根（主账户为空串）。
func (r *Registry) MetaRoot() string {
	if r == nil {
		return ""
	}
	return r.metaRoot
}

func (r *Registry) Load() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	payload, err := os.ReadFile(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return apperr.Wrap("read", r.path, err)
	}
	var stored struct {
		Dirs  []RootInfo `json:"dirs"`
		Order []string   `json:"order"`
	}
	if err := json.Unmarshal(payload, &stored); err != nil {
		return err
	}
	r.dirs = make(map[string]RootInfo)
	r.order = nil
	seen := make(map[string]struct{})
	for _, info := range stored.Dirs {
		name := info.Name
		if name == "" {
			name = filepath.Base(info.RootPath)
		}
		id := info.ID
		if id == "" {
			id = name
		}
		if id == "" || id == "." || id == string(filepath.Separator) {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		info.Name = name
		info.ID = id
		info = r.stamp(info)
		r.dirs[id] = info
		r.order = append(r.order, id)
	}
	return nil
}

func (r *Registry) Save() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.saveLocked()
}

func (r *Registry) saveLocked() error {
	if r.path == "" {
		// 空工作区（app.emptyWorkspace）刻意不建注册表文件，所以任何写操作都不可能落盘。
		// 这里必须给一句人话：以前抛的是内部实现细节「registry path required」，
		// 用户在新节点上加第一个项目时只会看到这串字符，完全不知道发生了什么。
		return errors.New("这个账户在本机没有数据，无法修改项目列表")
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return apperr.Wrap("mkdir", filepath.Dir(r.path), err)
	}
	recs := make([]RootInfo, 0, len(r.dirs))
	for _, id := range r.order {
		if dir, ok := r.dirs[id]; ok {
			recs = append(recs, dir)
		}
	}
	payload, err := json.MarshalIndent(map[string]any{"dirs": recs, "order": r.order}, "", "  ")
	if err != nil {
		return err
	}
	return apperr.Wrap("write", r.path, os.WriteFile(r.path, payload, 0o644))
}

func (r *Registry) List() []RootInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]RootInfo, 0, len(r.order))
	for _, id := range r.order {
		if dir, ok := r.dirs[id]; ok {
			result = append(result, dir)
		}
	}
	return result
}

func (r *Registry) Get(id string) (RootInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir, ok := r.dirs[id]
	return dir, ok
}
func (r *Registry) Remove(root string) (RootInfo, error) {
	if root == "" {
		return RootInfo{}, errors.New("root required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cleaned := filepath.Clean(root)
	name := filepath.Base(cleaned)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return RootInfo{}, errors.New("invalid directory name")
	}
	dir, ok := r.dirs[name]
	if !ok {
		return RootInfo{}, errors.New("root not found")
	}
	if filepath.Clean(dir.RootPath) != cleaned {
		return RootInfo{}, errors.New("root not found")
	}
	rollback := r.snapshotLocked()
	delete(r.dirs, name)
	nextOrder := make([]string, 0, len(r.order))
	for _, id := range r.order {
		if id != name {
			nextOrder = append(nextOrder, id)
		}
	}
	r.order = nextOrder
	// 根所属的配置目录已经被删除时（例如进程退出清理 / 临时目录回收），
	// Remove 只更新内存，不再通过 saveLocked 的 MkdirAll 把目录重新造出来。
	if _, err := os.Stat(filepath.Dir(r.path)); err != nil {
		if os.IsNotExist(err) {
			return dir, nil
		}
		rollback()
		return RootInfo{}, apperr.Wrap("stat", filepath.Dir(r.path), err)
	}
	if err := r.saveLocked(); err != nil {
		rollback()
		return RootInfo{}, err
	}
	return dir, nil
}

func (r *Registry) Rename(id, name, rootPath string) (RootInfo, error) {
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if id == "" {
		return RootInfo{}, errors.New("root id required")
	}
	if name == "" {
		return RootInfo{}, errors.New("root name required")
	}
	if rootPath == "" {
		return RootInfo{}, errors.New("root required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	dir, ok := r.dirs[id]
	if !ok {
		return RootInfo{}, errors.New("root not found")
	}
	if existing, exists := r.dirs[name]; exists && existing.ID != id {
		return RootInfo{}, fmt.Errorf("%w: %q is already managed at %s", ErrRootNameConflict, name, existing.RootPath)
	}

	rollback := r.snapshotLocked()
	rollbackMeta, err := renameHomeMeta(dir, name, filepath.Clean(rootPath))
	if err != nil {
		return RootInfo{}, err
	}

	dir.ID = name
	dir.Name = name
	dir.RootPath = filepath.Clean(rootPath)
	dir.UpdatedAt = time.Now().UTC()
	dir = r.stamp(dir)
	delete(r.dirs, id)
	r.dirs[name] = dir
	for i, item := range r.order {
		if item == id {
			r.order[i] = name
			break
		}
	}
	if err := r.saveLocked(); err != nil {
		rollback()
		rollbackMeta()
		return RootInfo{}, err
	}
	return dir, nil
}

func (r *Registry) UpdateDisplayName(id, displayName string) (RootInfo, error) {
	id = strings.TrimSpace(id)
	displayName = strings.TrimSpace(displayName)
	if id == "" {
		return RootInfo{}, errors.New("root id required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	dir, ok := r.dirs[id]
	if !ok {
		return RootInfo{}, errors.New("root not found")
	}
	dir.DisplayName = displayName
	dir.UpdatedAt = time.Now().UTC()
	rollback := r.snapshotLocked()
	r.dirs[id] = dir
	if err := r.saveLocked(); err != nil {
		rollback()
		return RootInfo{}, err
	}
	return dir, nil
}
