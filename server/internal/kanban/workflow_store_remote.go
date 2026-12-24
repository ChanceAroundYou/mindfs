package kanban

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// AppendPublishedVersion appends an immutable version published from a remote
// node (relay). It never touches drafts: the controller's manual draft stays
// intact. Same request_id within the same workflow returns the stored version.
func (s *WorkflowStore) AppendPublishedVersion(ctx context.Context, in WorkflowVersionAppend, publishedBy string) (WorkflowVersion, error) {
	workflowID := strings.TrimSpace(in.WorkflowID)
	requestID := strings.TrimSpace(in.RequestID)
	if workflowID == "" {
		return WorkflowVersion{}, errors.New("workflow id required")
	}
	if requestID == "" {
		return WorkflowVersion{}, errors.New("request_id required")
	}
	if err := ValidateWorkflowDefinitionForAuthoring(in.Graph); err != nil {
		return WorkflowVersion{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowVersion{}, err
	}
	for _, v := range f.Versions {
		if v != nil && v.WorkflowID == workflowID && v.RequestID == requestID {
			return *v, nil
		}
	}
	graphCopy := cloneGraph(in.Graph)
	if rootID := strings.TrimSpace(in.RootID); rootID != "" {
		graphCopy.RootID = rootID
	}
	params := filterWorkflowParametersReferencedByGraph(in.Parameters, graphCopy)
	if err := validateWorkflowParameterBindings(graphCopy, params, "publish workflow "+workflowID); err != nil {
		return WorkflowVersion{}, err
	}
	seq := f.NextSeq[workflowID]
	if seq < 1 {
		seq = 1
	}
	for id, v := range f.Versions {
		if v == nil || v.WorkflowID != workflowID {
			continue
		}
		if got, err := parseWorkflowVersionSeq(workflowID, id); err == nil && got >= seq {
			seq = got + 1
		}
	}
	verID := fmt.Sprintf("%s:v%d", workflowID, seq)
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = workflowID
	}
	v := &WorkflowVersion{
		Version:     verID,
		WorkflowID:  workflowID,
		Revision:    fmt.Sprintf("node-r%d", seq),
		Graph:       graphCopy,
		Parameters:  params,
		Author:      publishedBy,
		PublishedBy: publishedBy,
		PublishedAt: s.nowT(),
		RequestID:   requestID,
	}
	f.Versions[verID] = v
	meta, ok := f.Meta[workflowID]
	if !ok {
		meta = &WorkflowMeta{ID: workflowID}
		f.Meta[workflowID] = meta
	}
	meta.Name = name
	meta.Description = in.Description
	meta.Parameters = append([]WorkflowParameter(nil), params...)
	// 远端发布占用一个版本号，主控后续人工发布从下一个号开始，避免撞号。
	if f.NextSeq[workflowID] <= seq {
		f.NextSeq[workflowID] = seq + 1
	}
	if err := s.saveLocked(f); err != nil {
		return WorkflowVersion{}, err
	}
	return *v, nil
}

// DeleteWorkflow tombstones a workflow and everything the control plane stores
// for it: draft, published versions, publish proposals and metadata. Historical
// runs keep their own graph snapshots in each task's data-plane database.
func (s *WorkflowStore) DeleteWorkflow(ctx context.Context, workflowID string) error {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return errors.New("workflow id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	if err := s.tombstoneLocked(f, workflowID, "", "", ""); err != nil {
		return err
	}
	return s.saveLocked(f)
}

// DeletePublishedWorkflow 是主控 relay 删除：必须显式确认（confirm == id），
// 且请求方必须是 latestVersion 的发布节点。删除写墓碑并保留 NextSeq。
func (s *WorkflowStore) DeletePublishedWorkflow(ctx context.Context, workflowID, latestVersion, confirm, byNode string) error {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return errors.New("workflow id required")
	}
	if strings.TrimSpace(confirm) != workflowID {
		return ErrDeleteConfirmMismatch
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	v, ok := f.Versions[strings.TrimSpace(latestVersion)]
	if !ok || v.WorkflowID != workflowID {
		return ErrVersionNotFound
	}
	if strings.TrimSpace(byNode) == "" || v.PublishedBy != strings.TrimSpace(byNode) {
		return ErrDeleteForbidden
	}
	// 只有当前最新版本的发布者才能删除。否则一个发布过旧版本的节点只要在请求里
	// 塞上自己那版，就能把后来接手的节点发布的新版本一起删掉。
	if current := s.latestVersionLocked(f, workflowID); current != strings.TrimSpace(latestVersion) {
		return ErrDeleteForbidden
	}
	if err := s.tombstoneLocked(f, workflowID, latestVersion, byNode, nodeInstance(byNode)); err != nil {
		return err
	}
	return s.saveLocked(f)
}

// nodeInstance 从 "node:<instance>" 身份里取出实例名，供审计墓碑。
func nodeInstance(byNode string) string {
	byNode = strings.TrimSpace(byNode)
	return strings.TrimPrefix(byNode, "node:")
}

// tombstoneLocked 删除工作流正文并写墓碑。NextSeq 故意保留且只前进：编号不复用。
func (s *WorkflowStore) tombstoneLocked(f *workflowFile, workflowID, latestVersion, deletedBy, instance string) error {
	if latestVersion == "" {
		latestVersion = s.latestVersionLocked(f, workflowID)
	}
	if seq, err := parseWorkflowVersionSeq(workflowID, latestVersion); err == nil && f.NextSeq[workflowID] <= seq {
		f.NextSeq[workflowID] = seq + 1
	}
	draftSeq := 0
	if d := f.Drafts[workflowID]; d != nil {
		if seq, err := workflowRevisionSeq(d.Revision); err == nil {
			draftSeq = seq
		}
	}
	canonicalSeq := 0
	if w := f.Workflows[workflowID]; w != nil {
		canonicalSeq = workflowCanonicalRevisionSeq(w.Revision)
	}
	found := false
	if _, ok := f.Workflows[workflowID]; ok {
		delete(f.Workflows, workflowID)
		found = true
	}
	if _, ok := f.Drafts[workflowID]; ok {
		delete(f.Drafts, workflowID)
		found = true
	}
	for id, v := range f.Versions {
		if v != nil && v.WorkflowID == workflowID {
			delete(f.Versions, id)
			found = true
		}
	}
	for id, p := range f.Proposals {
		if p != nil && p.WorkflowID == workflowID {
			delete(f.Proposals, id)
			found = true
		}
	}
	if _, ok := f.Meta[workflowID]; ok {
		delete(f.Meta, workflowID)
		found = true
	}
	if !found {
		return ErrDraftNotFound
	}
	if old := f.Deleted[workflowID]; old != nil {
		if old.LatestVersion != "" && workflowTombstoneVersionSeq(old) > workflowTombstoneVersionSeq(&WorkflowTombstone{LatestVersion: latestVersion}) {
			latestVersion = old.LatestVersion
		}
		if old.LatestDraftRevision > draftSeq {
			draftSeq = old.LatestDraftRevision
		}
		if old.LatestCanonicalRevision > canonicalSeq {
			canonicalSeq = old.LatestCanonicalRevision
		}
	}
	f.Deleted[workflowID] = nil
	updateWorkflowTombstoneLocked(f, workflowID, latestVersion, draftSeq, canonicalSeq, deletedBy, instance, s.nowT())
	return nil
}

// latestVersionLocked 返回某工作流当前最大版本 id；没有版本时为空。
func (s *WorkflowStore) latestVersionLocked(f *workflowFile, workflowID string) string {
	best, bestSeq := "", 0
	for id, v := range f.Versions {
		if v == nil || v.WorkflowID != workflowID {
			continue
		}
		seq, err := parseWorkflowVersionSeq(workflowID, id)
		if err != nil {
			continue
		}
		if seq > bestSeq {
			best, bestSeq = id, seq
		}
	}
	return best
}

// ListDeleted 返回全部墓碑（审计用），按 id 排序。
func (s *WorkflowStore) ListDeleted(ctx context.Context) ([]WorkflowTombstone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]WorkflowTombstone, 0, len(f.Deleted))
	for _, t := range f.Deleted {
		if t != nil {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
