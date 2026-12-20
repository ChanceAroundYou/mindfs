package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// W3 T2：把 Router 起草的 workflow **固化进目录**。
//
// 用户裁定：「发新的 / 改已有的 workflow 需要显式批准，项目级别、临时使用的可以
// 自由生成，但是固化、提升到全局的 workflow 需要批准」。所以分两档：
//
//   - 项目级**新**条目 → 直接落目录（草稿 + 发布），不需要人批准；
//   - 全局条目、或**修改**目录里已有的条目 → 先落一张待批准卡，人在任务详情里
//     批准后才真正写控制面。
//
// 批准必须是「批的就是看过的这一版」：请求里记下当时的草稿 revision，批准时按
// 同一个 revision 做 CAS；期间草稿被人改过就拒绝（ErrWorkflowPublishStale），
// 让人重新看一遍，而不是把旧内容盖到新草稿上。

var ErrWorkflowPublishStale = errors.New("workflow draft changed since the request; ask again")

// WorkflowPublishRequest 是「把这张图固化进目录」的完整请求。它同时是待批准卡
// 的载荷 —— 卡片上给人看的就是这些字段。
type WorkflowPublishRequest struct {
	WorkflowID  string             `json:"workflow_id"`
	Name        string             `json:"name,omitempty"`
	Scope       string             `json:"scope"` // project | global
	Graph       WorkflowDefinition `json:"graph"`
	DerivedFrom string             `json:"derived_from,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	// BaseDraftRevision 是提出请求时该 workflow 草稿的 revision；空 = 当时目录里
	// 没有这个 workflow。批准/直接发布时按它做 CAS。
	BaseDraftRevision string `json:"base_draft_revision,omitempty"`
	// SourceRunID/SourceNodes keep the successful execution that produced this
	// reusable workflow traceable without introducing a second persistence model.
	SourceRunID string                      `json:"source_run_id,omitempty"`
	SourceNodes []WorkflowPublishSourceNode `json:"source_nodes,omitempty"`
	// SourceRunRevision / SourceGraphHash 是 Runflow 另存请求钉住的那一版：批准时
	// 原子复核，Runflow 之后被编辑则请求失效（ErrWorkflowPublishStale）。旧 Draft
	// 发布卡这两个字段为零，仍走 commitWorkflowPublish 路径。
	SourceRunRevision int    `json:"source_run_revision,omitempty"`
	SourceGraphHash   string `json:"source_graph_hash,omitempty"`
	// SavedWorkflowID 由批准写入（创建的 Workflow id）；重复批准据此幂等返回。
	SavedWorkflowID string `json:"saved_workflow_id,omitempty"`
	// Task 11：成功 Run 提取的参数默认值、artifact refs 与权限要求。请求同时是
	// 待批准卡载荷，所以人能看到将要写入的同一份证据。
	Parameters         []WorkflowParameter `json:"parameters,omitempty"`
	SourceArtifactRefs []string            `json:"source_artifact_refs,omitempty"`
	SourcePermissions  []string            `json:"source_permissions,omitempty"`
}

type WorkflowPublishSourceNode struct {
	NodeID  string `json:"node_id"`
	Attempt int    `json:"attempt"`
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model,omitempty"`
}

// Normalize 补齐默认值并校验基本形状。scope 只认 project / global。
func (r WorkflowPublishRequest) Normalize() (WorkflowPublishRequest, error) {
	r.WorkflowID = strings.TrimSpace(r.WorkflowID)
	r.Name = strings.TrimSpace(r.Name)
	r.Scope = strings.TrimSpace(r.Scope)
	r.DerivedFrom = strings.TrimSpace(r.DerivedFrom)
	r.Reason = strings.TrimSpace(r.Reason)
	if r.WorkflowID == "" {
		return r, errors.New("workflow_id required")
	}
	switch r.Scope {
	case "":
		r.Scope = WorkflowScopeProject
	case WorkflowScopeProject, WorkflowScopeGlobal:
	default:
		return r, fmt.Errorf("scope must be %q or %q", WorkflowScopeProject, WorkflowScopeGlobal)
	}
	if r.Name == "" {
		r.Name = r.WorkflowID
	}
	params, err := normalizeWorkflowParameters(r.Parameters)
	if err != nil {
		return r, err
	}
	r.Parameters = params
	r.SourceArtifactRefs = uniqueSortedStrings(r.SourceArtifactRefs)
	r.SourcePermissions = uniqueSortedStrings(r.SourcePermissions)
	return r, nil
}

const (
	WorkflowScopeProject = "project"
	WorkflowScopeGlobal  = "global"
)

// RootIDForScope 把作用域翻译成图上的 root：空 = 全局。
func RootIDForScope(taskRootID, scope string) string {
	if scope == WorkflowScopeGlobal {
		return ""
	}
	return taskRootID
}

// WorkflowExists 报告目录里是否已经有这个 id（草稿或任一已发布版本）。
func (s *WorkflowStore) WorkflowExists(ctx context.Context, workflowID string) (bool, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return false, errors.New("workflow id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	return workflowKnownLocked(f, workflowID), nil
}

// HasPublishedVersions 报告该 workflow 是否已有任一已发布版本。草稿不算：
// draft-first 发布流程里，Agent 先落草稿，项目级首发仍然是免批的。
func (s *WorkflowStore) HasPublishedVersions(ctx context.Context, workflowID string) (bool, error) {
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" {
		return false, errors.New("workflow id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	if _, ok := f.Workflows[workflowID]; ok {
		return true, nil
	}
	for _, v := range f.Versions {
		if v != nil && v.WorkflowID == workflowID {
			return true, nil
		}
	}
	return false, nil
}

// workflowPublishNeedsApproval 用户裁定（2026-12-12，Scope 见提交）：彻底去掉
// workflow 发布审批。任何 scope、任何已有发布版本都直接固化，不再落待批准卡；
// Router 与 worker 都能自由新建 / 修改 / 发布 workflow，不需要人工介入。
// 保留原签名与 store 判空，因为既有注册锚点与历史待批准卡的解析路径仍引用它。
func workflowPublishNeedsApproval(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest) (bool, error) {
	if store == nil {
		return false, errors.New("workflow control-plane store unavailable")
	}
	_, _ = ctx, req
	return false, nil
}

// commitWorkflowPublish 真正写控制面：CAS 住请求时看到的草稿 revision，写图，
// 再发布成一个新版本。目录里没有这个 workflow 时先建 r1。
//
// 它同时服务两条路：项目级新条目在 Router 回合里直接调；需要批准的那一档在
// 人点「批准」时调。两条路走同一份实现，避免「批准后的写入」和「免批写入」
// 出现两套语义。
func commitWorkflowPublish(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest, taskRootID, publishedBy string) (WorkflowVersion, error) {
	if store == nil {
		return WorkflowVersion{}, errors.New("workflow control-plane store unavailable")
	}
	// 最后一道门：无论图来自哪条路径（新起草、派生、旧待批准卡），写进目录的
	// 版本都必须是能直接跑的 —— 缺 agent 的节点执行时会以 "agent required" 失败。
	graph := cloneWorkflowDefinition(req.Graph)
	graph.RootID = RootIDForScope(taskRootID, req.Scope)
	fillDefaultNodeAgent(graph.Nodes)

	revision := ""
	draft, err := store.GetDraft(ctx, req.WorkflowID)
	switch {
	case err == nil:
		// BaseDraftRevision 为空 = 提出请求时目录里没有这个 id（新条目）。现在有了，
		// 说明等待批准期间别人刚建过，人眼看过的那一版已不存在：按 stale 处理，
		// 绝不静默覆盖别人的草稿。
		if req.BaseDraftRevision == "" {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		if draft.Revision != req.BaseDraftRevision {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		updated, err := store.UpdateDraft(ctx, req.WorkflowID, draft.Revision, publishedBy, graph)
		if err != nil {
			if errors.Is(err, ErrDraftConflict) {
				return WorkflowVersion{}, ErrWorkflowPublishStale
			}
			return WorkflowVersion{}, err
		}
		revision = updated.Revision
	case errors.Is(err, ErrDraftNotFound):
		if req.BaseDraftRevision != "" {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		created, err := store.CreateDraft(ctx, req.WorkflowID, graph.RootID, publishedBy, graph)
		if err != nil {
			if strings.Contains(err.Error(), "draft already exists") {
				return WorkflowVersion{}, ErrWorkflowPublishStale
			}
			return WorkflowVersion{}, err
		}
		revision = created.Revision
	default:
		return WorkflowVersion{}, err
	}

	// 动态 Workflow 即使没提取到参数，也要显式覆盖草稿里的旧参数；普通编辑
	// 发布（params == nil）则沿用草稿参数，保持现有编辑/发布语义。
	publishParams := req.Parameters
	if publishParams == nil && req.SourceRunID != "" {
		publishParams = []WorkflowParameter{}
	}
	version, err := store.PublishDraftWithParameters(ctx, req.WorkflowID, revision, publishedBy, publishParams)
	if err != nil {
		if errors.Is(err, ErrPublishStale) || errors.Is(err, ErrDraftConflict) {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		return WorkflowVersion{}, err
	}
	if req.Name != "" {
		meta, err := store.GetMeta(ctx, req.WorkflowID)
		if err != nil && !errors.Is(err, ErrWorkflowMetaNotFound) {
			return WorkflowVersion{}, err
		}
		if meta == nil {
			meta = defaultWorkflowMeta(req.WorkflowID)
		}
		meta.Name = req.Name
		meta.SourceRunID = req.SourceRunID
		meta.SourceNodes = append([]WorkflowPublishSourceNode(nil), req.SourceNodes...)
		meta.Parameters = append([]WorkflowParameter(nil), version.Parameters...)
		meta.SourceArtifactRefs = append([]string(nil), req.SourceArtifactRefs...)
		meta.SourcePermissions = append([]string(nil), req.SourcePermissions...)
		if req.DerivedFrom != "" && len(meta.Tags) == 0 {
			meta.Tags = []string{"derived:" + req.DerivedFrom}
		}
		if err := store.UpdateMeta(ctx, req.WorkflowID, meta); err != nil {
			return WorkflowVersion{}, err
		}
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = req.WorkflowID
	}
	finalMeta, metaErr := store.GetMeta(ctx, req.WorkflowID)
	if metaErr != nil {
		finalMeta = defaultWorkflowMeta(req.WorkflowID)
	}
	finalMeta.Name = name
	if _, err := syncCanonicalWorkflow(ctx, store, req.WorkflowID, name, publishedBy, version.Graph, version.Parameters, finalMeta); err != nil {
		return WorkflowVersion{}, err
	}
	return version, nil
}
