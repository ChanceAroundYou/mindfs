package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// W3 T2：把 Router 起草的 workflow **固化进目录**。
//
// 2026-12-19 计划执行口径：「保存抽象后的定义须绑定 revision 并经用户审批」。
// Router 起源的可复用定义写入 —— 新条目、派生、原位编辑 —— 一律先落一张
// 待批准卡，人在任务详情里批准后才真正写控制面；批准前目录不动。取代
// 2026-12-12 的免批裁定（当时项目级新条目直接写目录）。
//
// 批准必须是「批的就是看过的这一版」：请求里记下当时的 revision（草稿或目录），
// 批准时按同一个 revision 做 CAS；期间被人改过就拒绝（ErrWorkflowPublishStale /
// ErrWorkflowRevisionConflict），让人重新看一遍，而不是把旧内容盖上去。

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
	// 没有这个 workflow。批准时按它做 CAS。
	BaseDraftRevision string `json:"base_draft_revision,omitempty"`
	// TemplateBaseRevision 只对「原位编辑」卡有意义：Router 在 inspect_workflow
	// 里看到的目录 revision。非空 = 这张卡决议时按它做目录 CAS 原地覆盖；
	// 目录被改过则批准失效。与 BaseDraftRevision 分属两条 revision 序列。
	TemplateBaseRevision string `json:"template_base_revision,omitempty"`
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
	// Binding 是全局审批卡的稳定身份：绑定规范化内容摘要与审批时目录基线。
	Binding *WorkflowPublishBinding `json:"binding,omitempty"`
}

type WorkflowPublishSourceNode struct {
	NodeID string `json:"node_id"`
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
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
// draft-first 发布流程里，Agent 先落草稿，发布才进版本链。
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

// commitWorkflowPublish 真正写控制面：CAS 住请求时看到的草稿 revision，写图，
// 再发布成一个新版本。目录里没有这个 workflow 时先建 r1。
//
// 项目作用域必须有任务根；带 Binding 的请求在写任何东西前核对内容摘要与目录基线，
// 审批后基线或内容变化均拒绝，保证「批的就是写的那一版」。
func commitWorkflowPublish(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest, taskRootID, publishedBy string) (WorkflowVersion, error) {
	if store == nil {
		return WorkflowVersion{}, errors.New("workflow control-plane store unavailable")
	}
	norm, graph, params, err := prepareWorkflowPublishContent(req, taskRootID)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if norm.Binding != nil {
		if err := verifyWorkflowPublishBinding(ctx, store, norm, graph, params); err != nil {
			return WorkflowVersion{}, err
		}
	}
	if norm.Scope == WorkflowScopeProject && strings.TrimSpace(taskRootID) == "" {
		return WorkflowVersion{}, ErrWorkflowProjectRootRequired
	}

	revision := ""
	draft, err := store.GetDraft(ctx, norm.WorkflowID)
	switch {
	case err == nil:
		// BaseDraftRevision 为空 = 提出请求时目录里没有这个 id（新条目）。现在有了，
		// 说明等待批准期间别人刚建过，人眼看过的那一版已不存在：按 stale 处理，
		// 绝不静默覆盖别人的草稿。
		if norm.BaseDraftRevision == "" {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		if draft.Revision != norm.BaseDraftRevision {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		updated, err := store.UpdateDraft(ctx, norm.WorkflowID, draft.Revision, publishedBy, graph)
		if err != nil {
			if errors.Is(err, ErrDraftConflict) {
				return WorkflowVersion{}, ErrWorkflowPublishStale
			}
			return WorkflowVersion{}, err
		}
		revision = updated.Revision
	case errors.Is(err, ErrDraftNotFound):
		if norm.BaseDraftRevision != "" {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		created, err := store.CreateDraft(ctx, norm.WorkflowID, graph.RootID, publishedBy, graph)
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
	publishParams := norm.Parameters
	if publishParams == nil && norm.SourceRunID != "" {
		publishParams = []WorkflowParameter{}
	}
	version, err := store.PublishDraftWithParameters(ctx, norm.WorkflowID, revision, publishedBy, publishParams)
	if err != nil {
		if errors.Is(err, ErrPublishStale) || errors.Is(err, ErrDraftConflict) {
			return WorkflowVersion{}, ErrWorkflowPublishStale
		}
		return WorkflowVersion{}, err
	}
	meta, err := store.GetMeta(ctx, norm.WorkflowID)
	if err != nil && !errors.Is(err, ErrWorkflowMetaNotFound) {
		return WorkflowVersion{}, err
	}
	if meta == nil {
		meta = defaultWorkflowMeta(norm.WorkflowID)
	}
	meta.Name = norm.Name
	meta.Scope = norm.Scope
	meta.SourceRunID = norm.SourceRunID
	meta.SourceNodes = append([]WorkflowPublishSourceNode(nil), norm.SourceNodes...)
	meta.Parameters = append([]WorkflowParameter(nil), version.Parameters...)
	meta.SourceArtifactRefs = append([]string(nil), norm.SourceArtifactRefs...)
	meta.SourcePermissions = append([]string(nil), norm.SourcePermissions...)
	if norm.DerivedFrom != "" && len(meta.Tags) == 0 {
		meta.Tags = []string{"derived:" + norm.DerivedFrom}
	}
	if err := store.UpdateMeta(ctx, norm.WorkflowID, meta); err != nil {
		return WorkflowVersion{}, err
	}
	finalMeta, metaErr := store.GetMeta(ctx, norm.WorkflowID)
	if metaErr != nil {
		finalMeta = defaultWorkflowMeta(norm.WorkflowID)
		finalMeta.Scope = norm.Scope
	}
	finalMeta.Name = norm.Name
	if _, err := syncCanonicalWorkflow(ctx, store, norm.WorkflowID, norm.Name, publishedBy, version.Graph, version.Parameters, finalMeta); err != nil {
		return WorkflowVersion{}, err
	}
	return version, nil
}
