package kanban

import (
	"errors"
	"fmt"
	"strings"
)

// rejectWorkflowScopePromotionLocked 阻止通过元数据把既有项目作用域定义提升为全局。
// 全局身份只能由显式全局批准入口创建，不能靠一次 scope 字段改写绕过审批。
func rejectWorkflowScopePromotionLocked(f *workflowFile, id, incomingScope string) error {
	if err := ValidateWorkflowScope(incomingScope); err != nil {
		return err
	}
	if strings.TrimSpace(incomingScope) != WorkflowScopeGlobal {
		return nil
	}
	var curMeta *WorkflowMeta
	if m := f.Meta[id]; m != nil {
		curMeta = m
	}
	if curMeta == nil && !workflowHasBodyLocked(f, id) {
		return nil
	}
	graph := workflowGraphForLocked(f, id)
	if WorkflowScopeOf(curMeta, graph) != WorkflowScopeProject {
		return nil
	}
	return fmt.Errorf("cannot promote workflow %s from project to global scope without global approval", id)
}

// tombstoneHasKnownVersion 判定墓碑是否记录了可比较的版本基线。
func tombstoneBlocksVersion(t *WorkflowTombstone, seq int) bool {
	if t == nil {
		return false
	}
	return t.LatestVersion == "" || seq <= workflowTombstoneVersionSeq(t)
}

func workflowTombstoneVersionSeq(t *WorkflowTombstone) int {
	if t == nil || strings.TrimSpace(t.LatestVersion) == "" {
		return 0
	}
	idx := strings.LastIndex(t.LatestVersion, ":v")
	if idx < 0 {
		return 0
	}
	seq := 0
	for _, ch := range t.LatestVersion[idx+2:] {
		if ch < '0' || ch > '9' {
			return 0
		}
		seq = seq*10 + int(ch-'0')
	}
	if seq <= 0 {
		return 0
	}
	return seq
}

func tombstoneBlocksDraft(t *WorkflowTombstone, seq int) bool {
	if t == nil {
		return false
	}
	return t.LatestDraftRevision == 0 || seq <= t.LatestDraftRevision
}

func tombstoneBlocksCanonical(t *WorkflowTombstone, seq int) bool {
	if t == nil {
		return false
	}
	return t.LatestCanonicalRevision == 0 || seq <= t.LatestCanonicalRevision
}

func workflowCanonicalRevisionSeq(revision string) int {
	revision = strings.TrimSpace(revision)
	if !strings.HasPrefix(revision, "r") {
		return 0
	}
	seq := 0
	for _, ch := range revision[1:] {
		if ch < '0' || ch > '9' {
			return 0
		}
		seq = seq*10 + int(ch-'0')
	}
	return seq
}

// ApplyCanonicalForSync 原样落一条静态 Workflow 模板定义（canonical 表）。
// 相同 JSON 不重写；墓碑后的迟到旧修订被忽略，真正更新的修订可以重建定义。
func (s *WorkflowStore) ApplyCanonicalForSync(w Workflow) error {
	id := strings.TrimSpace(w.ID)
	if id == "" || strings.TrimSpace(w.Revision) == "" {
		return errors.New("workflow id and revision required")
	}
	seq := workflowCanonicalRevisionSeq(w.Revision)
	if seq <= 0 {
		return fmt.Errorf("invalid workflow revision %q", w.Revision)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if tombstoneBlocksCanonical(f.Deleted[id], seq) {
		return nil
	}
	if cur, ok := f.Workflows[id]; ok && cur != nil {
		if same, err := sameWorkflowJSON(*cur, w); err == nil && same {
			return nil
		}
	}
	cp := w
	cp.Graph = cloneGraph(w.Graph)
	cp.Parameters = cloneWorkflowParameters(w.Parameters)
	f.Workflows[id] = &cp
	if f.NextSeq[id] < seq {
		f.NextSeq[id] = seq
	}
	return s.saveLocked(f)
}
