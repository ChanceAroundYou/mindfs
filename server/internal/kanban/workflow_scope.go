package kanban

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"mindfs/server/internal/controlsync/projectref"
)

// ValidateWorkflowScope 接受空（按图推导）、project 与 global。
func ValidateWorkflowScope(scope string) error {
	switch strings.TrimSpace(scope) {
	case "", WorkflowScopeProject, WorkflowScopeGlobal:
		return nil
	default:
		return fmt.Errorf("workflow scope must be %q or %q", WorkflowScopeProject, WorkflowScopeGlobal)
	}
}

// WorkflowScopeOf 解析元数据/图的稳定作用域：显式声明优先；否则非空 root 属于项目，
// 空 root 是全局面定义。没有本地映射不改变作用域（不会把项目定义误升成全局）。
func WorkflowScopeOf(meta *WorkflowMeta, graph WorkflowDefinition) string {
	if meta != nil {
		if scope := strings.TrimSpace(meta.Scope); scope != "" {
			return scope
		}
	}
	if strings.TrimSpace(graph.RootID) != "" {
		return WorkflowScopeProject
	}
	return WorkflowScopeGlobal
}

// WorkflowProjectIndex 是本节点把本地根身份解析到稳定项目的映射。
// Refs 与 LocalRoots 分离存储：迁移/改名时旧 ID 经 Renamed 仍指向同一项目。
type WorkflowProjectIndex struct {
	LocalRoots map[string]string                `json:"local_roots,omitempty"`
	Refs       map[string]projectref.ProjectRef `json:"refs,omitempty"`
	Renamed    map[string]string                `json:"renamed,omitempty"`
}

// ResolveLocalRoot 把（可能是改名前旧 ID 的）项目 ID 解析到当前本地根 ID。
// 空索引按 ID 自身解析，兼容存量无映射调用。
func (idx WorkflowProjectIndex) ResolveLocalRoot(rootID string) (string, bool) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return "", false
	}
	current := rootID
	seen := map[string]bool{}
	for {
		if seen[current] {
			break
		}
		seen[current] = true
		next := strings.TrimSpace(idx.Renamed[current])
		if next == "" {
			break
		}
		current = next
	}
	if len(idx.LocalRoots) == 0 && len(idx.Renamed) == 0 && len(idx.Refs) == 0 {
		return current, true
	}
	if _, ok := idx.LocalRoots[current]; ok {
		return current, true
	}
	if _, ok := idx.Refs[current]; ok {
		return current, true
	}
	return current, false
}

// ResolveProjectRef 通过改名别名返回稳定项目引用（若节点已关联）。
func (idx WorkflowProjectIndex) ResolveProjectRef(rootID string) (projectref.ProjectRef, bool) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return projectref.ProjectRef{}, false
	}
	current := rootID
	seen := map[string]bool{}
	for {
		if seen[current] {
			break
		}
		seen[current] = true
		if ref, ok := idx.Refs[current]; ok {
			return ref, true
		}
		next := strings.TrimSpace(idx.Renamed[current])
		if next == "" {
			break
		}
		current = next
	}
	return projectref.ProjectRef{}, false
}

// WorkflowVisibleToProject 判断一条定义（按显式 scope/图 root）是否对稳定项目可见。
func WorkflowVisibleToProject(meta *WorkflowMeta, graph WorkflowDefinition, rootID string, idx WorkflowProjectIndex) bool {
	if WorkflowScopeOf(meta, graph) == WorkflowScopeGlobal {
		return true
	}
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return false
	}
	ownerRoot := strings.TrimSpace(graph.RootID)
	// 图里没有 root 但显式声明 project：用 meta 无法归属，只有查询 root 本身
	// 等于该定义存储位置时才可见；没有存储位置则保守不可见。
	if ownerRoot == "" {
		return false
	}
	resolvedOwner, ownerOK := idx.ResolveLocalRoot(ownerRoot)
	resolvedQuery, queryOK := idx.ResolveLocalRoot(rootID)
	if !ownerOK || !queryOK {
		return false
	}
	return resolvedOwner == resolvedQuery
}

// workflowGraphForLocked 找一条定义当前可用的图（canonical 优先，其次草稿/版本）。
func workflowGraphForLocked(f *workflowFile, id string) WorkflowDefinition {
	if w := f.Workflows[id]; w != nil {
		return w.Graph
	}
	if d := f.Drafts[id]; d != nil {
		return d.Graph
	}
	for _, v := range f.Versions {
		if v != nil && v.WorkflowID == id {
			return v.Graph
		}
	}
	return WorkflowDefinition{}
}

func workflowHasBodyLocked(f *workflowFile, id string) bool {
	if w := f.Workflows[id]; w != nil {
		return true
	}
	if d := f.Drafts[id]; d != nil {
		return true
	}
	for _, v := range f.Versions {
		if v != nil && v.WorkflowID == id {
			return true
		}
	}
	return false
}

// collectAvailableForProjectLocked 收集对稳定项目可见且开启自动选择的元数据。
func (s *WorkflowStore) collectAvailableForProjectLocked(f *workflowFile, rootID string, idx WorkflowProjectIndex) []*WorkflowMeta {
	ids := map[string]bool{}
	for id := range f.Workflows {
		ids[id] = true
	}
	for id := range f.Drafts {
		ids[id] = true
	}
	for _, v := range f.Versions {
		if v != nil {
			ids[v.WorkflowID] = true
		}
	}
	out := make([]*WorkflowMeta, 0, len(ids))
	for id := range ids {
		graph := workflowGraphForLocked(f, id)
		meta := defaultWorkflowMeta(id)
		if stored, ok := f.Meta[id]; ok && stored != nil {
			meta = copyWorkflowMeta(stored)
			meta.ID = id
		} else if w := f.Workflows[id]; w != nil && strings.TrimSpace(w.Name) != "" {
			meta.Name = w.Name
			meta.Parameters = cloneWorkflowParameters(w.Parameters)
		}
		if !meta.AutoSelectEnabled {
			continue
		}
		if !WorkflowVisibleToProject(meta, graph, rootID, idx) {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ListAvailableForProject 返回对给定项目可见且可自动选择的定义。
func (s *WorkflowStore) ListAvailableForProject(ctx context.Context, rootID string, idx WorkflowProjectIndex) ([]*WorkflowMeta, error) {
	_ = ctx
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	return s.collectAvailableForProjectLocked(f, rootID, idx), nil
}
