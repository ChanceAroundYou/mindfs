package kanban

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 同步内核专用入口：整份控制面投影 + 按实体精确落库。
//
// 与 CreateDraft / UpdateDraft / PublishDraft 的差别：不推进 revision、不做 CAS、
// 不盖时间戳 —— 同步的是「这条记录的内容」，任何本地重算都会让两边 hash 永远对不上，
// 于是每次对账都以为对方又改了。
//
// 版本只追加：同一条版本记录重复应用是空操作，内容不同则显式失败（fail closed）。

// ErrWorkflowVersionImmutable 表示同一版本 id 已存在且内容不同。
var ErrWorkflowVersionImmutable = errors.New("workflow version immutable")

// WorkflowSyncState 是控制面工作流库的可同步投影：每个存在的 workflow 恰好一条 meta，
// 有草稿的带一条草稿，每个版本一条。发布提案不进同步（见计划「不做」）。
type WorkflowSyncState struct {
	Metas     []*WorkflowMeta
	Drafts    []WorkflowDraft
	Versions  []WorkflowVersion
	Canonical []Workflow
}

// ExportForSync 导出全部工作流实体，顺序稳定（按 id / 版本号排序）。
//
// 「存在」的判定与 ListAvailable 一致：有草稿或已发布版本才算工作流；
// 只挂在 Meta 里、没有正文的孤儿条目不算 —— 否则同步会把一条空壳带到对方机器上。
func (s *WorkflowStore) ExportForSync() (WorkflowSyncState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowSyncState{}, err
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
	out := WorkflowSyncState{
		Metas:     make([]*WorkflowMeta, 0, len(ids)),
		Drafts:    make([]WorkflowDraft, 0, len(f.Drafts)),
		Versions:  make([]WorkflowVersion, 0, len(f.Versions)),
		Canonical: make([]Workflow, 0, len(f.Workflows)),
	}
	for id := range ids {
		meta := defaultWorkflowMeta(id)
		if stored, ok := f.Meta[id]; ok && stored != nil {
			meta = copyWorkflowMeta(stored)
			meta.ID = id
		}
		out.Metas = append(out.Metas, meta)
	}
	for _, d := range f.Drafts {
		if d != nil {
			out.Drafts = append(out.Drafts, *d)
		}
	}
	for _, v := range f.Versions {
		if v != nil {
			out.Versions = append(out.Versions, *v)
		}
	}
	for _, w := range f.Workflows {
		if w != nil {
			cp := *w
			cp.Graph = cloneGraph(w.Graph)
			cp.Parameters = cloneWorkflowParameters(w.Parameters)
			out.Canonical = append(out.Canonical, cp)
		}
	}
	sort.Slice(out.Metas, func(i, j int) bool { return out.Metas[i].ID < out.Metas[j].ID })
	sort.Slice(out.Drafts, func(i, j int) bool { return out.Drafts[i].WorkflowID < out.Drafts[j].WorkflowID })
	sort.Slice(out.Versions, func(i, j int) bool { return out.Versions[i].Version < out.Versions[j].Version })
	sort.Slice(out.Canonical, func(i, j int) bool { return out.Canonical[i].ID < out.Canonical[j].ID })
	return out, nil
}

// ApplyMetaForSync 原样落一条元数据（nil 集合不归一化，避免本地与远端载荷不一致）。
func (s *WorkflowStore) ApplyMetaForSync(meta WorkflowMeta) error {
	id := strings.TrimSpace(meta.ID)
	if id == "" {
		return errors.New("workflow id required")
	}
	if err := ValidateWorkflowScope(meta.Scope); err != nil {
		return err
	}
	cp := meta
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if err := rejectWorkflowScopePromotionLocked(f, id, cp.Scope); err != nil {
		return err
	}
	if cur, ok := f.Meta[id]; ok && cur != nil {
		same, err := sameWorkflowJSON(*cur, cp)
		if err != nil {
			return err
		}
		if same {
			return nil
		}
	}
	f.Meta[id] = &cp
	return s.saveLocked(f)
}

// ApplyDraftForSync 原样落一条草稿，并把 seq 游标推到不小于该 revision。
//
// 比本地现有草稿更旧的记录直接忽略：应用顺序由 rev 决定，但断点续拉与
// 重放都可能把旧记录送到，回退草稿等于丢掉对方已经看到的新内容。
func (s *WorkflowStore) ApplyDraftForSync(d WorkflowDraft) error {
	id := strings.TrimSpace(d.WorkflowID)
	if id == "" {
		return errors.New("workflow id required")
	}
	seq, err := workflowRevisionSeq(d.Revision)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if tombstoneBlocksDraft(f.Deleted[id], seq) {
		return nil
	}
	if cur, ok := f.Drafts[id]; ok && cur != nil {
		if curSeq, curErr := workflowRevisionSeq(cur.Revision); curErr == nil && curSeq > seq {
			return nil
		}
		if same, sameErr := sameWorkflowJSON(*cur, d); sameErr == nil && same {
			return nil
		}
	}
	cp := d
	f.Drafts[id] = &cp
	if f.NextSeq[id] < seq {
		f.NextSeq[id] = seq
	}
	return s.saveLocked(f)
}

// ApplyVersionForSync 追加一条版本；同一条重复应用是空操作，内容不同则失败。
func (s *WorkflowStore) ApplyVersionForSync(v WorkflowVersion) error {
	id := strings.TrimSpace(v.WorkflowID)
	version := strings.TrimSpace(v.Version)
	if id == "" || version == "" {
		return errors.New("workflow id and version required")
	}
	seq, err := parseWorkflowVersionSeq(id, version)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if cur, ok := f.Versions[version]; ok && cur != nil {
		same, err := sameWorkflowJSON(*cur, v)
		if err != nil {
			return err
		}
		if same {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrWorkflowVersionImmutable, version)
	}
	if tombstoneBlocksVersion(f.Deleted[id], seq) {
		return nil
	}
	if err := validateWorkflowParameterBindings(v.Graph, v.Parameters, "sync workflow version "+version); err != nil {
		return err
	}
	cp := v
	f.Versions[version] = &cp
	if f.NextSeq[id] < seq {
		f.NextSeq[id] = seq
	}
	return s.saveLocked(f)
}

// RemoveForSync 删掉一个工作流及其全部正文（同步墓碑）。不存在即成功。
func (s *WorkflowStore) RemoveForSync(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("workflow id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	// 先按现存最高版本推进 NextSeq，再删正文：墓碑之后再次发布不得复用旧版本号。
	latest := s.latestVersionLocked(f, id)
	if latest != "" {
		if seq, err := parseWorkflowVersionSeq(id, latest); err == nil && f.NextSeq[id] <= seq {
			f.NextSeq[id] = seq + 1
		}
	}
	draftSeq := 0
	if d := f.Drafts[id]; d != nil {
		if n, err := workflowRevisionSeq(d.Revision); err == nil {
			draftSeq = n
		}
	}
	canonicalSeq := 0
	if w := f.Workflows[id]; w != nil {
		canonicalSeq = workflowCanonicalRevisionSeq(w.Revision)
	}
	changed := false
	for version, v := range f.Versions {
		if v != nil && v.WorkflowID == id {
			delete(f.Versions, version)
			changed = true
		}
	}
	for proposal, p := range f.Proposals {
		if p != nil && p.WorkflowID == id {
			delete(f.Proposals, proposal)
			changed = true
		}
	}
	if _, ok := f.Drafts[id]; ok {
		delete(f.Drafts, id)
		changed = true
	}
	if _, ok := f.Meta[id]; ok {
		delete(f.Meta, id)
		changed = true
	}
	// NextSeq 故意保留：墓碑之后再次发布不得复用旧版本号。
	if !changed {
		// 墓碑已在库中清干净时不再重写：墓碑永久保留，每次拉取都重写会让
		// 磁盘代价随删除历史线性增长。
		return nil
	}
	updateWorkflowTombstoneLocked(f, id, latest, draftSeq, canonicalSeq, "sync", "", s.nowT())
	return s.saveLocked(f)
}

// updateWorkflowTombstoneLocked 创建或推进墓碑中的最高版本/草稿/目录修订，
// 使删除后迟到的离线记录被拦住，同时保留已有墓碑的删除证据。
func updateWorkflowTombstoneLocked(f *workflowFile, id, latestVersion string, draftSeq, canonicalSeq int, deletedBy, instance string, now time.Time) {
	tomb := f.Deleted[id]
	if tomb == nil {
		tomb = &WorkflowTombstone{ID: id, DeletedAt: now, DeletedBy: deletedBy, Instance: instance}
		f.Deleted[id] = tomb
	}
	if vseq, err := parseWorkflowVersionSeq(id, latestVersion); err == nil && vseq >= workflowTombstoneVersionSeq(tomb) {
		tomb.LatestVersion = latestVersion
	}
	if draftSeq >= tomb.LatestDraftRevision {
		tomb.LatestDraftRevision = draftSeq
	}
	if canonicalSeq >= tomb.LatestCanonicalRevision {
		tomb.LatestCanonicalRevision = canonicalSeq
	}
}

// workflowRevisionSeq 解析 "rN"。
func workflowRevisionSeq(revision string) (int, error) {
	revision = strings.TrimSpace(revision)
	if !strings.HasPrefix(revision, "r") {
		return 0, fmt.Errorf("invalid workflow revision %q", revision)
	}
	seq, err := strconv.Atoi(revision[1:])
	if err != nil || seq <= 0 {
		return 0, fmt.Errorf("invalid workflow revision %q", revision)
	}
	return seq, nil
}

// WorkflowVersionSeq 解析 "<workflowID>:vN" 并校验 id 归属。
func WorkflowVersionSeq(workflowID, version string) (int, error) {
	return parseWorkflowVersionSeq(workflowID, version)
}

func parseWorkflowVersionSeq(workflowID, version string) (int, error) {
	prefix := workflowID + ":v"
	if !strings.HasPrefix(version, prefix) {
		return 0, fmt.Errorf("invalid workflow version %q for %q", version, workflowID)
	}
	seq, err := strconv.Atoi(version[len(prefix):])
	if err != nil || seq <= 0 {
		return 0, fmt.Errorf("invalid workflow version %q", version)
	}
	return seq, nil
}

// sameWorkflowJSON 用规范化 JSON 比较两个实体（time.Time 的 Location 不同不该算不同）。
func sameWorkflowJSON(a, b any) (bool, error) {
	ab, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ab, bb), nil
}

// PruneForSync 在同一把锁里按墓碑批量清理：对 id 只做一次 load/save，
// 且库里存在比墓碑 latestVersion 更新的版本时保留该工作流。
// latestByID 记录每个墓碑的 latestVersion（缺失按空处理）。
func (s *WorkflowStore) PruneForSync(ids []string, latestByID map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	changed := false
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if s.hasVersionNewerThanLocked(f, id, latestByID[id]) {
			continue
		}
		removed := false
		if _, ok := f.Workflows[id]; ok {
			removed = true
		}
		if _, ok := f.Drafts[id]; ok {
			removed = true
		}
		for _, v := range f.Versions {
			if v != nil && v.WorkflowID == id {
				removed = true
				break
			}
		}
		if !removed {
			continue
		}
		latest := s.latestVersionLocked(f, id)
		if latest != "" {
			if seq, err := parseWorkflowVersionSeq(id, latest); err == nil && f.NextSeq[id] <= seq {
				f.NextSeq[id] = seq + 1
			}
		}
		draftSeq := 0
		if d := f.Drafts[id]; d != nil {
			if n, err := workflowRevisionSeq(d.Revision); err == nil {
				draftSeq = n
			}
		}
		canonicalSeq := 0
		if w := f.Workflows[id]; w != nil {
			canonicalSeq = workflowCanonicalRevisionSeq(w.Revision)
		}
		if inputLatest := strings.TrimSpace(latestByID[id]); inputLatest != "" {
			if latest == "" {
				latest = inputLatest
			} else if inputSeq, err := parseWorkflowVersionSeq(id, inputLatest); err == nil {
				if curSeq, curErr := parseWorkflowVersionSeq(id, latest); curErr != nil || inputSeq > curSeq {
					latest = inputLatest
				}
			}
		}
		for version, v := range f.Versions {
			if v != nil && v.WorkflowID == id {
				delete(f.Versions, version)
				changed = true
			}
		}
		for proposal, p := range f.Proposals {
			if p != nil && p.WorkflowID == id {
				delete(f.Proposals, proposal)
				changed = true
			}
		}
		if _, ok := f.Drafts[id]; ok {
			delete(f.Drafts, id)
			changed = true
		}
		if _, ok := f.Workflows[id]; ok {
			delete(f.Workflows, id)
			changed = true
		}
		if _, ok := f.Meta[id]; ok {
			delete(f.Meta, id)
			changed = true
		}
		updateWorkflowTombstoneLocked(f, id, latest, draftSeq, canonicalSeq, "sync", "", s.nowT())
	}
	if !changed {
		return nil
	}
	return s.saveLocked(f)
}

// hasVersionNewerThanLocked 报告库内是否已有该工作流高于墓碑 latestVersion 的版本。
// latestVersion 为空或解析失败时视为没有存活版本（返回 false）。
func (s *WorkflowStore) hasVersionNewerThanLocked(f *workflowFile, id, latestVersion string) bool {
	tombSeq, err := parseWorkflowVersionSeq(id, strings.TrimSpace(latestVersion))
	if err != nil {
		return false
	}
	for version, v := range f.Versions {
		if v == nil || v.WorkflowID != id {
			continue
		}
		if seq, err := parseWorkflowVersionSeq(id, version); err == nil && seq > tombSeq {
			return true
		}
	}
	return false
}
