package kanban

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// workflowProgressNode resolves a node's 1-based position and display name.
// Loop internals are flattened right after their container so nested progress
// still has a meaningful numerator.
func workflowProgressNode(run *WorkflowRun, nodeID string) (index, total int, name string, ok bool) {
	if run == nil {
		return 0, 0, "", false
	}
	nodes := make([]WorkflowNode, 0, len(run.Graph.Nodes))
	for _, n := range run.Graph.Nodes {
		nodes = append(nodes, n)
		if n.Kind != NodeKindLoop {
			continue
		}
		if inner, err := workflowLoopGraph(n); err == nil {
			nodes = append(nodes, inner.Nodes...)
		}
	}
	for i, n := range nodes {
		if n.ID != nodeID {
			continue
		}
		name = strings.TrimSpace(n.Name)
		if name == "" {
			name = n.ID
		}
		return i + 1, len(nodes), name, true
	}
	return 0, 0, "", false
}

// resolveWorkflowVersion picks the immutable version a run snapshots.
//
// Resolution order follows the API's workflowDraftReadStores: draft references
// are matched against the local data plane first (workers), then the control
// store (controller/edge authoring), then the pulled mirror; published versions
// resolve against the control plane and mirror.
func (s *ActivityService) resolveWorkflowVersion(ctx context.Context, userInput, choice string, versionID *string) (WorkflowVersion, error) {
	if s.workflows == nil && s.localWorkflows == nil && s.mirrorWorkflows == nil {
		return WorkflowVersion{}, errors.New("workflow control-plane store unavailable")
	}
	if choice == CommentWorkflowChoiceSpecified {
		if versionID == nil || strings.TrimSpace(*versionID) == "" {
			return WorkflowVersion{}, errors.New("workflow_version_id required when workflow_choice=specified")
		}
		id := strings.TrimSpace(*versionID)
		if draft, ok, err := s.draftVersion(ctx, id); ok {
			if err != nil {
				return WorkflowVersion{}, err
			}
			return draft, nil
		}
		// 选择器列的是 workflow（id+name），只传 workflow id 时解析到最新发布版本；
		// 传已发布的版本 id 则原样使用。
		if version, err := s.getVersionInOrder(ctx, id); err == nil {
			return version, nil
		}
		if latest, ok := s.latestVersion(ctx, id); ok {
			return s.getVersionInOrder(ctx, latest)
		}
		// P3：本地（含镜像）miss 时向主控拉一次目录再重试；拉取失败不改变
		// specified 的可见错误语义。
		if s.pullWorkflowCatalog(ctx) {
			if version, err := s.getVersionInOrder(ctx, id); err == nil {
				return version, nil
			}
			if latest, ok := s.latestVersion(ctx, id); ok {
				return s.getVersionInOrder(ctx, latest)
			}
		}
		// 裸 ID（只回传 workflow id，不带 :vN/:draft-rN）走到这里说明任何发布库
		// 都没有该 workflow 的版本：只有此时才退回本地草稿库的最新草案，让 worker
		// 上的临时 workflow 可以直接被选择。显式版本/草稿引用不做此回退。
		if draft, ok, err := s.bareDraftVersion(ctx, id); ok {
			if err != nil {
				return WorkflowVersion{}, err
			}
			return draft, nil
		}
		return WorkflowVersion{}, ErrVersionNotFound
	}
	// empty = let the recommender choose. A recommendation failure must not pick
	// an arbitrary workflow: the caller turns ErrNoRecommendation into a direct
	// agent turn (the same behavior as "no catalog"), never a silent wrong plan.
	// 本地还没有任何库时先拉一次主控目录，自动选择才能看到远端 available。
	s.ensureWorkflowCatalog(ctx)
	if s.recommender != nil {
		rec, recErr := s.recommender.Recommend(ctx, userInput)
		if recErr == nil && rec != nil {
			if id, ok := s.latestVersion(ctx, rec.WorkflowID); ok {
				return s.getVersionInOrder(ctx, id)
			}
		}
		// 没有任何可自动选择的 workflow 是「库空」，要与「有库但无法推荐」区分：
		// worker 无库回落直连（ErrNoAvailableWorkflows），有库但不该乱选
		// （ErrNoRecommendation）。
		if errors.Is(recErr, ErrNoAvailableWorkflows) {
			return WorkflowVersion{}, ErrNoAvailableWorkflows
		}
	}
	return WorkflowVersion{}, ErrNoRecommendation
}

// publishedStores returns the stores that hold immutable published versions,
// control plane first. Local drafts are not published and never appear here.
func (s *ActivityService) publishedStores() []*WorkflowStore {
	out := make([]*WorkflowStore, 0, 2)
	if s.workflows != nil {
		out = append(out, s.workflows)
	}
	if s.mirrorWorkflows != nil {
		out = append(out, s.mirrorWorkflows)
	}
	return out
}

// getVersionInOrder resolves an immutable version id: control plane, then mirror.
func (s *ActivityService) getVersionInOrder(ctx context.Context, version string) (WorkflowVersion, error) {
	stores := s.publishedStores()
	for _, store := range stores {
		if v, err := store.GetVersion(ctx, version); err == nil {
			return v, nil
		}
	}
	if v, matched, err := canonicalWorkflowForVersion(ctx, stores, version); matched {
		return v, err
	}
	return WorkflowVersion{}, ErrVersionNotFound
}

// draftReadStores is the ordered draft read path. It mirrors the API's
// workflowDraftReadStores: local data plane (workers) first, then the control
// store (the authoring store on controller/edge), then the pulled mirror. Nil
// and duplicate stores are skipped.
func (s *ActivityService) draftReadStores() []*WorkflowStore {
	out := make([]*WorkflowStore, 0, 3)
	seen := make(map[*WorkflowStore]bool, 3)
	for _, store := range []*WorkflowStore{s.localWorkflows, s.workflows, s.mirrorWorkflows} {
		if store == nil || seen[store] {
			continue
		}
		seen[store] = true
		out = append(out, store)
	}
	return out
}

// draftVersion resolves "<workflowID>:draft-rN" against the ordered draft
// stores. The boolean reports whether ref looked like a draft reference at all;
// when it did, a missing/stale draft is a visible ErrVersionNotFound, not a miss
// that falls through to published stores. A store that holds the draft at a
// different revision is skipped so a later store can still match.
func (s *ActivityService) draftVersion(ctx context.Context, ref string) (WorkflowVersion, bool, error) {
	workflowID, revision, isDraft := parseDraftVersionRef(ref)
	if !isDraft {
		return WorkflowVersion{}, false, nil
	}
	for _, store := range s.draftReadStores() {
		draft, err := store.GetDraft(ctx, workflowID)
		if err != nil {
			if errors.Is(err, ErrDraftNotFound) {
				continue
			}
			// ok=true：store 故障必须可见，不能被后续 store 的成功掩盖。
			return WorkflowVersion{}, true, err
		}
		if draft.Revision != revision {
			continue
		}
		return draftSnapshot(ref, draft), true, nil
	}
	return WorkflowVersion{}, true, ErrVersionNotFound
}

// bareDraftVersion resolves a bare workflow id to the latest draft in the
// ordered draft stores; the first store that holds the draft wins. It is the
// draft-only fallback: callers invoke it only after every published store
// (including a pull-through retry) missed, so a workflow with a published
// version anywhere keeps resolving to that version. Explicit references that
// contain a colon are never rewritten to a draft.
func (s *ActivityService) bareDraftVersion(ctx context.Context, workflowID string) (WorkflowVersion, bool, error) {
	if strings.Contains(workflowID, ":") {
		return WorkflowVersion{}, false, nil
	}
	for _, store := range s.draftReadStores() {
		draft, err := store.GetDraft(ctx, workflowID)
		if err != nil {
			if errors.Is(err, ErrDraftNotFound) {
				continue
			}
			// ok=true 与显式草稿引用一致：store 故障必须可见，不能被当成
			// ErrVersionNotFound 静默吞掉。
			return WorkflowVersion{}, true, err
		}
		return draftSnapshot(workflowID+":draft-"+draft.Revision, draft), true, nil
	}
	return WorkflowVersion{}, false, nil
}

// DraftWorkflowVersion synthesizes the immutable snapshot for
// "<workflowID>:draft-rN". ok=false means ref is not a draft reference at all;
// when store is nil or the draft/revision is gone, the error is visible.
func DraftWorkflowVersion(ctx context.Context, store *WorkflowStore, ref string) (WorkflowVersion, bool, error) {
	workflowID, revision, isDraft := parseDraftVersionRef(ref)
	if !isDraft {
		return WorkflowVersion{}, false, nil
	}
	if store == nil {
		return WorkflowVersion{}, true, ErrVersionNotFound
	}
	draft, err := store.GetDraft(ctx, workflowID)
	if err != nil {
		if errors.Is(err, ErrDraftNotFound) {
			return WorkflowVersion{}, true, ErrVersionNotFound
		}
		return WorkflowVersion{}, true, err
	}
	if draft.Revision != revision {
		return WorkflowVersion{}, true, ErrVersionNotFound
	}
	return draftSnapshot(ref, draft), true, nil
}

// draftSnapshot builds the immutable version snapshot for a draft reference.
func draftSnapshot(ref string, draft WorkflowDraft) WorkflowVersion {
	return WorkflowVersion{
		Version:     ref,
		WorkflowID:  draft.WorkflowID,
		Revision:    draft.Revision,
		Graph:       draft.Graph,
		Parameters:  draft.Parameters,
		Author:      draft.Author,
		PublishedAt: draft.UpdatedAt,
	}
}

// parseDraftVersionRef splits "<workflowID>:draft-rN" into the workflow id and
// the draft revision ("rN"). Workflow ids with colons are not supported; the
// last ":draft-" wins so the workflow id stays intact.
func parseDraftVersionRef(ref string) (workflowID, revision string, ok bool) {
	const marker = ":draft-"
	idx := strings.LastIndex(ref, marker)
	if idx <= 0 {
		return "", "", false
	}
	revision = ref[idx+len(marker):]
	if !strings.HasPrefix(revision, "r") || len(revision) <= 1 {
		return "", "", false
	}
	if _, err := strconv.Atoi(revision[1:]); err != nil {
		return "", "", false
	}
	return ref[:idx], revision, true
}

// ensureWorkflowCatalog reports whether this node has any workflow library at
// all (control cache, local drafts or mirror). Only an empty catalog permits
// falling back to a direct turn, and only for the empty choice.
func (s *ActivityService) ensureWorkflowCatalog(ctx context.Context) bool {
	if s == nil {
		return false
	}
	if s.hasWorkflowCatalog() {
		return true
	}
	// 本地三库都为空才算「没有库」；worker 先向下拉一次再决定是否降级直连。
	if !s.pullWorkflowCatalog(ctx) {
		return false
	}
	return s.hasWorkflowCatalog()
}

func (s *ActivityService) hasWorkflowCatalog() bool {
	return s.workflows.hasCatalog() || s.localWorkflows.hasCatalog() || s.mirrorWorkflows.hasCatalog()
}

// pullWorkflowCatalog 触发一次远端拉取（TTL 内是缓存命中）。没有远端来源时
// 返回 false，调用方按「没有库」处理。
func (s *ActivityService) pullWorkflowCatalog(ctx context.Context) bool {
	if s == nil || s.workflowRemote == nil {
		return false
	}
	return s.workflowRemote.EnsureCatalog(ctx, false) == nil
}

// latestVersion returns the highest published sequence for a workflow id.
func (s *ActivityService) latestVersion(ctx context.Context, workflowID string) (string, bool) {
	best, bestSeq := "", -1
	for _, store := range s.publishedStores() {
		versions, err := store.ListVersions(ctx)
		if err != nil {
			continue
		}
		for _, v := range versions {
			if v.WorkflowID != workflowID {
				continue
			}
			seq := workflowVersionSeq(v.Version)
			if seq > bestSeq {
				best, bestSeq = v.Version, seq
			}
		}
	}
	if best != "" {
		return best, true
	}
	return latestCanonicalVersion(ctx, s.publishedStores(), workflowID)
}

// workflowVersionSeq parses the ":vN" suffix produced by PublishDraft.
func workflowVersionSeq(version string) int {
	idx := strings.LastIndex(version, ":v")
	if idx < 0 {
		return 0
	}
	n, err := strconv.Atoi(version[idx+2:])
	if err != nil {
		return 0
	}
	return n
}
