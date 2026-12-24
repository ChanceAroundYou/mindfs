package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

var (
	// ErrWorkflowProjectRootRequired 表示项目作用域发布缺少任务项目根。
	ErrWorkflowProjectRootRequired = errors.New("workflow project publish requires project root")
	// ErrWorkflowPublishBindingStale 表示审批绑定的内容或目录基线已经变化。
	ErrWorkflowPublishBindingStale = errors.New("workflow publish approval binding is stale")
	// ErrWorkflowGlobalApprovalRequired 表示全局发布缺少经过绑定的批准。
	ErrWorkflowGlobalApprovalRequired = errors.New("workflow global publish requires approved binding")
)

// WorkflowPublishBinding 固定审批时看到的规范化内容与目录状态基线。
// 内容被篡改、审批后目录被改过、或同一批准被重复提交，都会因摘要不符而拒绝。
type WorkflowPublishBinding struct {
	WorkflowID       string `json:"workflow_id"`
	Scope            string `json:"scope"`
	ContentDigest    string `json:"content_digest"`
	BaselineDigest   string `json:"baseline_digest"`
	BaselineRevision string `json:"baseline_revision,omitempty"`
}

type workflowPublishContent struct {
	WorkflowID string              `json:"workflow_id"`
	Name       string              `json:"name"`
	Scope      string              `json:"scope"`
	RootID     string              `json:"root_id"`
	Graph      WorkflowDefinition  `json:"graph"`
	Parameters []WorkflowParameter `json:"parameters"`
}

type workflowPublishBaseline struct {
	Draft     *WorkflowDraft     `json:"draft,omitempty"`
	Canonical *Workflow          `json:"canonical,omitempty"`
	Meta      *WorkflowMeta      `json:"meta,omitempty"`
	Versions  []WorkflowVersion  `json:"versions,omitempty"`
	Deleted   *WorkflowTombstone `json:"deleted,omitempty"`
}

func prepareWorkflowPublishContent(req WorkflowPublishRequest, taskRootID string) (WorkflowPublishRequest, WorkflowDefinition, []WorkflowParameter, error) {
	norm, err := req.Normalize()
	if err != nil {
		return norm, WorkflowDefinition{}, nil, err
	}
	graph := cloneGraph(norm.Graph)
	graph.RootID = RootIDForScope(taskRootID, norm.Scope)
	fillDefaultNodeAgent(graph.Nodes)
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return norm, WorkflowDefinition{}, nil, err
	}
	params := filterWorkflowParametersReferencedByGraph(cloneWorkflowParameters(norm.Parameters), graph)
	if err := validateWorkflowParameterBindings(graph, params, "publish workflow "+norm.WorkflowID); err != nil {
		return norm, WorkflowDefinition{}, nil, err
	}
	return norm, graph, params, nil
}

func workflowPublishContentDigest(norm WorkflowPublishRequest, graph WorkflowDefinition, params []WorkflowParameter) (string, error) {
	raw, err := json.Marshal(workflowPublishContent{
		WorkflowID: norm.WorkflowID,
		Name:       norm.Name,
		Scope:      norm.Scope,
		RootID:     graph.RootID,
		Graph:      graph,
		Parameters: params,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func workflowPublishBaselineDigest(ctx context.Context, store *WorkflowStore, workflowID string) (string, string, error) {
	var baseline workflowPublishBaseline
	if d, err := store.GetDraft(ctx, workflowID); err == nil {
		cp := d
		baseline.Draft = &cp
	} else if !errors.Is(err, ErrDraftNotFound) {
		return "", "", err
	}
	if w, err := store.GetWorkflow(ctx, workflowID); err == nil {
		cp := w
		baseline.Canonical = &cp
	} else if !errors.Is(err, ErrWorkflowNotFound) {
		return "", "", err
	}
	if m, err := store.GetMeta(ctx, workflowID); err == nil {
		cp := *m
		baseline.Meta = &cp
	} else if !errors.Is(err, ErrWorkflowMetaNotFound) {
		return "", "", err
	}
	versions, err := store.ListVersions(ctx)
	if err != nil {
		return "", "", err
	}
	for _, v := range versions {
		if v.WorkflowID == workflowID {
			baseline.Versions = append(baseline.Versions, v)
		}
	}
	sort.Slice(baseline.Versions, func(i, j int) bool { return baseline.Versions[i].Version < baseline.Versions[j].Version })
	deleted, err := store.ListDeleted(ctx)
	if err != nil {
		return "", "", err
	}
	for i := range deleted {
		if deleted[i].ID == workflowID {
			cp := deleted[i]
			baseline.Deleted = &cp
			break
		}
	}
	raw, err := json.Marshal(baseline)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(raw)
	revision := ""
	switch {
	case baseline.Draft != nil:
		revision = baseline.Draft.Revision
	case baseline.Canonical != nil:
		revision = baseline.Canonical.Revision
	}
	return hex.EncodeToString(sum[:]), revision, nil
}

// BindWorkflowPublishRequest 为待审批请求生成稳定绑定：规范化图/参数/作用域/根/名称
// 的摘要，加上审批时目录状态基线。
func BindWorkflowPublishRequest(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest, taskRootID string) (WorkflowPublishRequest, error) {
	if store == nil {
		return req, errors.New("workflow control-plane store unavailable")
	}
	norm, graph, params, err := prepareWorkflowPublishContent(req, taskRootID)
	if err != nil {
		return req, err
	}
	if norm.Scope == WorkflowScopeProject && strings.TrimSpace(taskRootID) == "" {
		return req, ErrWorkflowProjectRootRequired
	}
	contentDigest, err := workflowPublishContentDigest(norm, graph, params)
	if err != nil {
		return req, err
	}
	baselineDigest, baselineRevision, err := workflowPublishBaselineDigest(ctx, store, norm.WorkflowID)
	if err != nil {
		return req, err
	}
	norm.Binding = &WorkflowPublishBinding{
		WorkflowID:       norm.WorkflowID,
		Scope:            norm.Scope,
		ContentDigest:    contentDigest,
		BaselineDigest:   baselineDigest,
		BaselineRevision: baselineRevision,
	}
	return norm, nil
}

func verifyWorkflowPublishBinding(ctx context.Context, store *WorkflowStore, norm WorkflowPublishRequest, graph WorkflowDefinition, params []WorkflowParameter) error {
	binding := norm.Binding
	if binding == nil {
		return nil
	}
	contentDigest, err := workflowPublishContentDigest(norm, graph, params)
	if err != nil {
		return err
	}
	baselineDigest, _, err := workflowPublishBaselineDigest(ctx, store, norm.WorkflowID)
	if err != nil {
		return err
	}
	if binding.WorkflowID != norm.WorkflowID || binding.Scope != norm.Scope ||
		binding.ContentDigest != contentDigest || binding.BaselineDigest != baselineDigest {
		return fmt.Errorf("%w: content or baseline changed since approval for %s", ErrWorkflowPublishBindingStale, norm.WorkflowID)
	}
	return nil
}

// SaveProjectWorkflowPublish 是项目级直接保存入口：无需全局审批，但必须落在显式项目根。
func SaveProjectWorkflowPublish(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest, taskRootID, publishedBy string) (WorkflowVersion, error) {
	norm, err := req.Normalize()
	if err != nil {
		return WorkflowVersion{}, err
	}
	if norm.Scope != WorkflowScopeProject {
		return WorkflowVersion{}, ErrWorkflowGlobalApprovalRequired
	}
	if strings.TrimSpace(taskRootID) == "" {
		return WorkflowVersion{}, ErrWorkflowProjectRootRequired
	}
	return commitWorkflowPublish(ctx, store, norm, taskRootID, publishedBy)
}

// CommitApprovedGlobalWorkflowPublish 只能提交带审批绑定的全局请求。
func CommitApprovedGlobalWorkflowPublish(ctx context.Context, store *WorkflowStore, req WorkflowPublishRequest, publishedBy string) (WorkflowVersion, error) {
	norm, err := req.Normalize()
	if err != nil {
		return WorkflowVersion{}, err
	}
	if norm.Scope != WorkflowScopeGlobal || norm.Binding == nil {
		return WorkflowVersion{}, ErrWorkflowGlobalApprovalRequired
	}
	return commitWorkflowPublish(ctx, store, norm, "", publishedBy)
}
