package kanban

import (
	"context"
	"errors"
	"sort"
	"strings"
)

// ── Workflow metadata (Phase 1, Task 1) ───────────────────────────────────
//
// 元数据与草稿/版本正文解耦：GetMeta/UpdateMeta 不推进 draft revision、
// 不产生版本，因此自动选择所需的信息可以独立演进。存量 workflows.json
// 没有 meta 段时按默认值读取（可用、名字取 id），与旧的「所有 workflow 都可选」
// 行为一致，零回填。

func defaultWorkflowMeta(id string) *WorkflowMeta {
	return &WorkflowMeta{
		ID:                id,
		Name:              id,
		UseCases:          []string{},
		Tags:              []string{},
		AutoSelectEnabled: true,
	}
}

func copyWorkflowMeta(m *WorkflowMeta) *WorkflowMeta {
	cp := *m
	cp.UseCases = append([]string{}, m.UseCases...)
	cp.Tags = append([]string{}, m.Tags...)
	return &cp
}

// workflowKnownLocked reports whether id names a draft or a published workflow.
// 调用方须持有 s.mu。
func workflowKnownLocked(f *workflowFile, id string) bool {
	if _, ok := f.Workflows[id]; ok {
		return true
	}
	if _, ok := f.Drafts[id]; ok {
		return true
	}
	for _, v := range f.Versions {
		if v.WorkflowID == id {
			return true
		}
	}
	return false
}

// GetMeta returns metadata for one workflow. Without a stored record, a known
// workflow falls back to defaults; an unknown id fails closed.
func (s *WorkflowStore) GetMeta(ctx context.Context, id string) (*WorkflowMeta, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("workflow id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if tomb := f.Deleted[id]; tomb != nil && !workflowHasBodyLocked(f, id) {
		return nil, ErrWorkflowMetaNotFound
	}
	if meta, ok := f.Meta[id]; ok && meta != nil {
		return copyWorkflowMeta(meta), nil
	}
	if !workflowKnownLocked(f, id) {
		return nil, ErrWorkflowMetaNotFound
	}
	meta := defaultWorkflowMeta(id)
	if w := f.Workflows[id]; w != nil && strings.TrimSpace(w.Name) != "" {
		meta.Name = w.Name
	}
	return meta, nil
}

// ListAvailable returns auto-select eligible workflows sorted by id. It only
// enumerates workflows that actually exist (draft or published version); a
// metadata row for a non-existent id is not "available".
func (s *WorkflowStore) ListAvailable(ctx context.Context) ([]*WorkflowMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for id := range f.Workflows {
		ids[id] = true
	}
	for id := range f.Drafts {
		ids[id] = true
	}
	for _, v := range f.Versions {
		ids[v.WorkflowID] = true
	}
	out := make([]*WorkflowMeta, 0, len(ids))
	for id := range ids {
		meta := defaultWorkflowMeta(id)
		if w := f.Workflows[id]; w != nil && strings.TrimSpace(w.Name) != "" {
			meta.Name = w.Name
			meta.Parameters = cloneWorkflowParameters(w.Parameters)
		}
		if stored, ok := f.Meta[id]; ok && stored != nil {
			meta = copyWorkflowMeta(stored)
			meta.ID = id
		}
		if !meta.AutoSelectEnabled {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateMeta upserts metadata for a workflow. The id argument is authoritative;
// nil collections are normalized to empty arrays for a stable JSON shape.
func (s *WorkflowStore) UpdateMeta(ctx context.Context, id string, meta *WorkflowMeta) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("workflow id required")
	}
	if meta == nil {
		return errors.New("workflow meta required")
	}
	stored := *meta
	stored.ID = id
	if err := ValidateWorkflowScope(stored.Scope); err != nil {
		return err
	}
	if stored.UseCases == nil {
		stored.UseCases = []string{}
	}
	if stored.Tags == nil {
		stored.Tags = []string{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if err := rejectWorkflowScopePromotionLocked(f, id, stored.Scope); err != nil {
		return err
	}
	f.Meta[id] = &stored
	return s.saveLocked(f)
}
