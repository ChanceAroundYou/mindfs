package controlsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Project Router 1a 的项目身份与映射。
//
// 控制端分配稳定 project_id，活动映射 (node_id, root_id) -> (project_id, root_instance, revision)
// 唯一；根重建会换新 project_id，旧根实例永远不会被别的项目复用。这里只维护项目身份与
// 必要关联，候选只展示、不按同名/路径/同仓自动合并。ProjectRef 不是权限凭证，关联与解绑
// 本身也不授予任何访问权。
const (
	projectMapFileName      = "project_map.json"
	projectMapFileVersion   = 1
	projectIDPrefix         = "proj_"
	projectKeyPrefix        = "project:"
	projectRevisionPrefix   = "revision:"
	projectInstancePrefix   = "rootinstance:"
	projectMappingPrefix    = "rootmap:"
	maxProjectRootPartBytes = 180
	maxRootInstanceBytes    = 128
	maxProjectNameBytes     = 256
)

var (
	// ErrInvalidProjectRoot 表示节点/根 ID、根实例或显示名不合法。
	ErrInvalidProjectRoot = errors.New("controlsync: invalid project root observation")
	// ErrProjectNotFound 表示 project_id 或活动映射不存在。
	ErrProjectNotFound = errors.New("controlsync: project not found")
	// ErrProjectInUse 表示项目仍被映射或历史根实例引用，不能删除。
	ErrProjectInUse = errors.New("controlsync: project still has mappings")
	// ErrRootInstanceReused 表示同一根实例已被别的插槽/项目占用，或已解绑的根不能靠自动发现复活。
	ErrRootInstanceReused = errors.New("controlsync: root instance already belongs to another project mapping")
	// ErrProjectMappingConflict 表示同一 revision 对应了不同的映射内容。
	ErrProjectMappingConflict = errors.New("controlsync: project mapping revision conflict")
	// ErrProjectRefStale 表示下游拿的项目引用已被更新、重建或解绑。
	ErrProjectRefStale = errors.New("controlsync: project reference is stale")
	// ErrProjectRefMismatch 表示引用与当前活动映射的项目或根实例不一致。
	ErrProjectRefMismatch = errors.New("controlsync: project reference does not match active mapping")
)

// RootObservation 是节点上报的项目根观测。Name 只用于候选展示，不参与身份判断。
type RootObservation struct {
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	Name         string `json:"name,omitempty"`
}

// ProjectRef 是交给下游核对的稳定项目引用，带根实例与修订号；它不是访问许可。
type ProjectRef struct {
	ProjectID    string `json:"project_id"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	Revision     int64  `json:"revision"`
}

// BindRequest 是显式把某个根实例关联到已有项目的请求。调用方必须先完成权限审批。
type BindRequest struct {
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	ProjectID    string `json:"project_id"`
}

type ProjectIdentity struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
}

type ProjectSlot struct {
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	ProjectID    string `json:"project_id"`
	Revision     int64  `json:"revision"`
	Active       bool   `json:"active"`
}

// ProjectRevision 是映射插槽的版本记录：解绑后映射删除，但版本与根实例归属仍随它同步。
type ProjectRevision struct {
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	ProjectID    string `json:"project_id"`
	Revision     int64  `json:"revision"`
	Active       bool   `json:"active"`
}

// ProjectMapping 是活动映射记录；解绑时由 Store 删除记录（墓碑）表达。
type ProjectMapping struct {
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	ProjectID    string `json:"project_id"`
	Revision     int64  `json:"revision"`
}

// RootInstanceOwner 固定根实例的归属，防止旧根实例被别的插槽或项目复用。
type RootInstanceOwner struct {
	RootInstance string `json:"root_instance"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	ProjectID    string `json:"project_id"`
}

type projectMapData struct {
	Version       int                          `json:"version"`
	Projects      map[string]ProjectIdentity   `json:"projects"`
	Slots         map[string]ProjectSlot       `json:"slots"`
	RootInstances map[string]RootInstanceOwner `json:"root_instances"`
	Tombstones    map[string]bool              `json:"tombstones,omitempty"`
}

// ProjectMap 是控制端的项目身份与映射权威存储（单 JSON 文件，原子替换写入）。
type ProjectMap struct {
	mu   sync.RWMutex
	path string
	data projectMapData
}

// NewProjectMapAt 打开或创建目录下的项目映射文件。空目录初始化，已有文件必须完整可解析。
func NewProjectMapAt(dir string) (*ProjectMap, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("controlsync: project map dir required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("controlsync: create project map dir: %w", err)
	}
	m := &ProjectMap{path: filepath.Join(dir, projectMapFileName)}
	raw, err := os.ReadFile(m.path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("controlsync: read project map: %w", err)
		}
		m.data = newProjectMapData()
		return m, nil
	}
	var data projectMapData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("controlsync: decode project map: %w", err)
	}
	data.normalize()
	if err := validateProjectMapData(data); err != nil {
		return nil, err
	}
	m.data = data
	return m, nil
}

func newProjectMapData() projectMapData {
	return projectMapData{
		Version:       projectMapFileVersion,
		Projects:      map[string]ProjectIdentity{},
		Slots:         map[string]ProjectSlot{},
		RootInstances: map[string]RootInstanceOwner{},
		Tombstones:    map[string]bool{},
	}
}

func (d *projectMapData) normalize() {
	if d.Version == 0 {
		d.Version = projectMapFileVersion
	}
	if d.Projects == nil {
		d.Projects = map[string]ProjectIdentity{}
	}
	if d.Slots == nil {
		d.Slots = map[string]ProjectSlot{}
	}
	if d.RootInstances == nil {
		d.RootInstances = map[string]RootInstanceOwner{}
	}
	if d.Tombstones == nil {
		d.Tombstones = map[string]bool{}
	}
}

func (d projectMapData) clone() projectMapData {
	next := newProjectMapData()
	next.Version = d.Version
	for k, v := range d.Projects {
		next.Projects[k] = v
	}
	for k, v := range d.Slots {
		next.Slots[k] = v
	}
	for k, v := range d.RootInstances {
		next.RootInstances[k] = v
	}
	for k, v := range d.Tombstones {
		next.Tombstones[k] = v
	}
	if next.Tombstones == nil {
		next.Tombstones = map[string]bool{}
	}
	return next
}

func (m *ProjectMap) persistLocked(data projectMapData) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("controlsync: encode project map: %w", err)
	}
	dir := filepath.Dir(m.path)
	tmp, err := os.CreateTemp(dir, ".project_map-*.tmp")
	if err != nil {
		return fmt.Errorf("controlsync: create project map temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("controlsync: chmod project map temp: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("controlsync: write project map temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("controlsync: close project map temp: %w", err)
	}
	if err := os.Rename(tmpName, m.path); err != nil {
		cleanup()
		return fmt.Errorf("controlsync: replace project map: %w", err)
	}
	return nil
}

func (m *ProjectMap) mutateLocked(fn func(*projectMapData) (bool, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.data.clone()
	changed, err := fn(&next)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	if err := m.persistLocked(next); err != nil {
		return err
	}
	m.data = next
	return nil
}
