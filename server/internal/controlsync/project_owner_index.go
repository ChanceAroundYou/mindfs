package controlsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Project Router 1b 控制端负责人与工作上下文索引（G-WTQ）。
//
// 主控维护项目负责人（逻辑身份，不是会话编号）以及工作上下文到负责人的索引。
// 写入前复用 ProjectMap.VerifyRef 核对当前活动映射，过期/重建/解绑引用被拒；
// 同名异节点是不同 project_id，负责人与上下文互不串。负责人索引只记录归属事实，
// 不是访问许可。单 JSON 文件原子替换持久化，重新打开可恢复。

const (
	projectOwnerIndexFileName    = "project_owner_index.json"
	projectOwnerIndexFileVersion = 1
)

var (
	// ErrProjectOwnerIndexDirRequired 表示未提供索引目录。
	ErrProjectOwnerIndexDirRequired = errors.New("controlsync: project owner index dir required")
	// ErrProjectOwnerNotFound 表示项目尚未分配负责人，不能绑定工作上下文。
	ErrProjectOwnerNotFound = errors.New("controlsync: project owner not found")
	// ErrProjectOwnerRequired 表示负责人逻辑身份为空。
	ErrProjectOwnerRequired = errors.New("controlsync: project owner id required")
	// ErrProjectContextKeyRequired 表示工作上下文键为空。
	ErrProjectContextKeyRequired = errors.New("controlsync: project work context key required")
)

// ProjectOwnerBinding 是项目负责人的权威绑定，带签发时的项目引用。
type ProjectOwnerBinding struct {
	ProjectID    string `json:"project_id"`
	OwnerID      string `json:"owner_id"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	Revision     int64  `json:"revision"`
}

// ProjectWorkContext 是挂在项目负责人的工作上下文索引项。
type ProjectWorkContext struct {
	ProjectID    string `json:"project_id"`
	OwnerID      string `json:"owner_id"`
	ContextKey   string `json:"context_key"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	Revision     int64  `json:"revision"`
}

type projectOwnerIndexData struct {
	Version  int                                      `json:"version"`
	Owners   map[string]ProjectOwnerBinding           `json:"owners"`
	Contexts map[string]map[string]ProjectWorkContext `json:"contexts"`
	Mandates map[string]ProjectMandate                `json:"mandates,omitempty"`
}

// ProjectOwnerIndex 是控制端负责人与工作上下文的持久索引。
type ProjectOwnerIndex struct {
	mu   sync.RWMutex
	path string
	data projectOwnerIndexData
}

func NewProjectOwnerIndexAt(dir string) (*ProjectOwnerIndex, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, ErrProjectOwnerIndexDirRequired
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("controlsync: create project owner index dir: %w", err)
	}
	idx := &ProjectOwnerIndex{path: filepath.Join(dir, projectOwnerIndexFileName)}
	raw, err := os.ReadFile(idx.path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("controlsync: read project owner index: %w", err)
		}
		idx.data = newProjectOwnerIndexData()
		return idx, nil
	}
	var data projectOwnerIndexData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("controlsync: decode project owner index: %w", err)
	}
	data.normalize()
	if data.Version != projectOwnerIndexFileVersion {
		return nil, fmt.Errorf("controlsync: unsupported project owner index version %d", data.Version)
	}
	idx.data = data
	return idx, nil
}

func newProjectOwnerIndexData() projectOwnerIndexData {
	return projectOwnerIndexData{
		Version:  projectOwnerIndexFileVersion,
		Owners:   map[string]ProjectOwnerBinding{},
		Contexts: map[string]map[string]ProjectWorkContext{},
		Mandates: map[string]ProjectMandate{},
	}
}

func (d *projectOwnerIndexData) normalize() {
	if d.Version == 0 {
		d.Version = projectOwnerIndexFileVersion
	}
	if d.Owners == nil {
		d.Owners = map[string]ProjectOwnerBinding{}
	}
	if d.Contexts == nil {
		d.Contexts = map[string]map[string]ProjectWorkContext{}
	}
	for projectID, contexts := range d.Contexts {
		if contexts == nil {
			d.Contexts[projectID] = map[string]ProjectWorkContext{}
		}
	}
	if d.Mandates == nil {
		d.Mandates = map[string]ProjectMandate{}
	}
}

func (d projectOwnerIndexData) clone() projectOwnerIndexData {
	next := newProjectOwnerIndexData()
	next.Version = d.Version
	for k, v := range d.Owners {
		next.Owners[k] = v
	}
	for projectID, contexts := range d.Contexts {
		copied := make(map[string]ProjectWorkContext, len(contexts))
		for key, ctx := range contexts {
			copied[key] = ctx
		}
		next.Contexts[projectID] = copied
	}
	for k, v := range d.Mandates {
		v.Scopes = append([]string(nil), v.Scopes...)
		next.Mandates[k] = v
	}
	return next
}

func (idx *ProjectOwnerIndex) persistLocked(data projectOwnerIndexData) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("controlsync: encode project owner index: %w", err)
	}
	dir := filepath.Dir(idx.path)
	tmp, err := os.CreateTemp(dir, ".project_owner_index-*.tmp")
	if err != nil {
		return fmt.Errorf("controlsync: create project owner index temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("controlsync: chmod project owner index temp: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("controlsync: write project owner index temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("controlsync: close project owner index temp: %w", err)
	}
	if err := os.Rename(tmpName, idx.path); err != nil {
		cleanup()
		return fmt.Errorf("controlsync: replace project owner index: %w", err)
	}
	return nil
}

func ownerBindingFromRef(ref ProjectRef, ownerID string) ProjectOwnerBinding {
	return ProjectOwnerBinding{
		ProjectID: ref.ProjectID, OwnerID: ownerID, NodeID: ref.NodeID,
		RootID: ref.RootID, RootInstance: ref.RootInstance, Revision: ref.Revision,
	}
}

// AssignOwner 把项目负责人写入索引；必须先通过当前活动映射校验。
func (idx *ProjectOwnerIndex) AssignOwner(m *ProjectMap, ref ProjectRef, ownerID string) (ProjectOwnerBinding, error) {
	if idx == nil {
		return ProjectOwnerBinding{}, errors.New("controlsync: project owner index not initialized")
	}
	if m == nil {
		return ProjectOwnerBinding{}, errors.New("controlsync: project map required")
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ProjectOwnerBinding{}, ErrProjectOwnerRequired
	}
	if err := m.VerifyRef(ref); err != nil {
		return ProjectOwnerBinding{}, err
	}
	binding := ownerBindingFromRef(ref, ownerID)

	idx.mu.Lock()
	defer idx.mu.Unlock()
	next := idx.data.clone()
	next.Owners[ref.ProjectID] = binding
	for key, ctx := range next.Contexts[ref.ProjectID] {
		ctx.OwnerID = ownerID
		ctx.NodeID = binding.NodeID
		ctx.RootID = binding.RootID
		ctx.RootInstance = binding.RootInstance
		ctx.Revision = binding.Revision
		next.Contexts[ref.ProjectID][key] = ctx
	}
	if err := idx.persistLocked(next); err != nil {
		return ProjectOwnerBinding{}, err
	}
	idx.data = next
	return binding, nil
}

func (idx *ProjectOwnerIndex) Owner(projectID string) (ProjectOwnerBinding, bool, error) {
	if idx == nil {
		return ProjectOwnerBinding{}, false, errors.New("controlsync: project owner index not initialized")
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	owner, ok := idx.data.Owners[strings.TrimSpace(projectID)]
	return owner, ok, nil
}

// BindWorkContext 把上下文键挂到项目负责人下；无负责人或引用过期结合法校验拒绝。
func (idx *ProjectOwnerIndex) BindWorkContext(m *ProjectMap, ref ProjectRef, contextKey string) (ProjectWorkContext, error) {
	if idx == nil {
		return ProjectWorkContext{}, errors.New("controlsync: project owner index not initialized")
	}
	if m == nil {
		return ProjectWorkContext{}, errors.New("controlsync: project map required")
	}
	contextKey = strings.TrimSpace(contextKey)
	if contextKey == "" {
		return ProjectWorkContext{}, ErrProjectContextKeyRequired
	}
	if err := m.VerifyRef(ref); err != nil {
		return ProjectWorkContext{}, err
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()
	owner, ok := idx.data.Owners[ref.ProjectID]
	if !ok {
		return ProjectWorkContext{}, fmt.Errorf("%w: %s", ErrProjectOwnerNotFound, ref.ProjectID)
	}
	next := idx.data.clone()
	if next.Contexts[ref.ProjectID] == nil {
		next.Contexts[ref.ProjectID] = map[string]ProjectWorkContext{}
	}
	entry := ProjectWorkContext{
		ProjectID: ref.ProjectID, OwnerID: owner.OwnerID, ContextKey: contextKey,
		NodeID: ref.NodeID, RootID: ref.RootID, RootInstance: ref.RootInstance, Revision: ref.Revision,
	}
	next.Contexts[ref.ProjectID][contextKey] = entry
	if err := idx.persistLocked(next); err != nil {
		return ProjectWorkContext{}, err
	}
	idx.data = next
	return entry, nil
}

func (idx *ProjectOwnerIndex) Contexts(projectID string) ([]ProjectWorkContext, error) {
	if idx == nil {
		return nil, errors.New("controlsync: project owner index not initialized")
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	contexts := idx.data.Contexts[strings.TrimSpace(projectID)]
	out := make([]ProjectWorkContext, 0, len(contexts))
	for _, ctx := range contexts {
		out = append(out, ctx)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ContextKey < out[j].ContextKey })
	return out, nil
}

func (idx *ProjectOwnerIndex) ResolveContext(projectID, contextKey string) (ProjectWorkContext, bool, error) {
	if idx == nil {
		return ProjectWorkContext{}, false, errors.New("controlsync: project owner index not initialized")
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	contexts := idx.data.Contexts[strings.TrimSpace(projectID)]
	ctx, ok := contexts[strings.TrimSpace(contextKey)]
	return ctx, ok, nil
}
