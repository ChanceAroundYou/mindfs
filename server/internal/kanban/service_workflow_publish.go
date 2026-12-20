package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
)

// W3 T2：人批准 / 驳回一张「固化 workflow」卡；Runflow 改造任务 7 给同一张卡
// 加了「另存为 Workflow」的形状（载荷带 SourceGraphHash）与 revoke 决议。
//
// 普通固化卡：批准时用卡片里那份完整请求（连同提出请求时的草稿 revision）写控制面。
// Runflow 另存卡：批准绑定 Runflow 的 revision 与图摘要，原子复核后恰好创建一个
// 新 Workflow；重复批准幂等返回同一结果。Router 只能发起，决议只能由人在 CLI/UI 做。

var (
	ErrWorkflowPublishNotFound = errors.New("workflow publish request not found")
	ErrWorkflowPublishDecided  = errors.New("workflow publish request already decided")
)

// ResolveWorkflowPublish 处理一次人工决定。decision 只认 approve / reject / revoke。
func (s *Service) ResolveWorkflowPublish(ctx context.Context, rootID, taskID, activityID, decision, note string) (TaskActivity, error) {
	if s == nil {
		return TaskActivity{}, errors.New("kanban service not configured")
	}
	decision = strings.ToLower(strings.TrimSpace(decision))
	if decision != "approve" && decision != "reject" && decision != "revoke" {
		return TaskActivity{}, fmt.Errorf("decision must be %q, %q or %q", "approve", "reject", "revoke")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return TaskActivity{}, err
	}
	task, err := store.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return TaskActivity{}, err
	}
	acts := NewActivityStore(store.db)
	act, err := acts.Get(ctx, strings.TrimSpace(activityID))
	if err != nil {
		return TaskActivity{}, fmt.Errorf("%w: %v", ErrWorkflowPublishNotFound, err)
	}
	if act.TaskID != task.ID || act.Type != ActivityTypeWorkflowPublish {
		return TaskActivity{}, ErrWorkflowPublishNotFound
	}
	if act.Status != ActivityStatusWaitingUser {
		// 幂等：同一张已批准的 Runflow 另存请求重复批准返回同一结果，不再创建。
		if decision == "approve" {
			var replay workflowPublishCard
			if json.Unmarshal([]byte(act.PayloadJSON), &replay) == nil &&
				strings.TrimSpace(replay.Request.SourceGraphHash) != "" && replay.Request.SavedWorkflowID != "" {
				return s.reloadWorkflowPublishActivity(ctx, store, act.ID)
			}
		}
		return *act, ErrWorkflowPublishDecided
	}

	var card workflowPublishCard
	if err := json.Unmarshal([]byte(act.PayloadJSON), &card); err != nil {
		return *act, fmt.Errorf("workflow publish card payload: %w", err)
	}

	if decision == "reject" || decision == "revoke" {
		label := "已驳回"
		if decision == "revoke" {
			label = "已撤销"
		}
		body := label + "：这一版没有写入目录。"
		if n := strings.TrimSpace(note); n != "" {
			body += "\n\n附言：" + n
		}
		if err := acts.UpdateBody(ctx, act.ID, body); err != nil {
			return *act, err
		}
		if err := acts.UpdateStatus(ctx, act.ID, ActivityStatusCancelled, nil); err != nil {
			return *act, err
		}
		return s.reloadWorkflowPublishActivity(ctx, store, act.ID)
	}

	if strings.TrimSpace(card.Request.SourceGraphHash) != "" {
		return s.resolveRunflowSave(ctx, store, act, &card, acts)
	}

	req, err := card.Request.Normalize()
	if err != nil {
		return *act, err
	}
	// 批准方是人，publishedBy 记到人身上，便于审计「谁让它进的目录」。
	version, err := commitWorkflowPublish(ctx, s.activityServiceForRoot(store.root.ID), req, task.RootID, "user")
	if err != nil {
		if errors.Is(err, ErrWorkflowPublishStale) {
			stale := "批准时草稿已被改动，这一版没有写入。请让 Router 重新起草一次。"
			_ = acts.UpdateBody(ctx, act.ID, stale)
			_ = acts.UpdateStatus(ctx, act.ID, ActivityStatusFailed, nil)
			reloaded, _ := s.reloadWorkflowPublishActivity(ctx, store, act.ID)
			return reloaded, ErrWorkflowPublishStale
		}
		return *act, err
	}
	body := fmt.Sprintf("已批准：工作流「%s」（`%s`）以%s版本 `%s` 发布。", req.Name, req.WorkflowID, scopeLabel(req.Scope), version.Version)
	if n := strings.TrimSpace(note); n != "" {
		body += "\n\n附言：" + n
	}
	if err := acts.UpdateBody(ctx, act.ID, body); err != nil {
		return *act, err
	}
	if err := acts.UpdateStatus(ctx, act.ID, ActivityStatusCompleted, nil); err != nil {
		return *act, err
	}
	return s.reloadWorkflowPublishActivity(ctx, store, act.ID)
}

// resolveRunflowSave 批准一张 Runflow 另存卡：原子复核 Runflow 那一版（revision +
// 图摘要），claim 卡片（waiting_user→running 条件翻转，并发决议只有一个能过），
// 然后恰好创建一个新 Workflow。拒绝/撤销已在调用方落卡，这里只处理 approve。
func (s *Service) resolveRunflowSave(ctx context.Context, store *TaskStore, act *TaskActivity, card *workflowPublishCard, acts *ActivityStore) (TaskActivity, error) {
	run, err := store.WorkflowRunByID(ctx, card.Request.SourceRunID)
	if err != nil {
		s.failRunflowSaveCard(ctx, acts, act, "来源 Runflow 已不存在，无法批准另存")
		return *act, ErrWorkflowPublishStale
	}
	if run.Revision != card.Request.SourceRunRevision || WorkflowGraphHash(run.Graph) != card.Request.SourceGraphHash {
		s.failRunflowSaveCard(ctx, acts, act, fmt.Sprintf("Runflow 已编辑（请求钉住 revision %d），批准失效；请重新发起", card.Request.SourceRunRevision))
		return *act, ErrWorkflowPublishStale
	}
	claimed, err := acts.UpdateStatusFrom(ctx, act.ID, ActivityStatusWaitingUser, ActivityStatusRunning, nil)
	if err != nil {
		return *act, err
	}
	if !claimed {
		// 别人已经动过这张卡：若那边已完成批准，幂等返回同一结果。
		fresh, ferr := acts.Get(ctx, act.ID)
		if ferr == nil && fresh.Status == ActivityStatusCompleted {
			var c2 workflowPublishCard
			if json.Unmarshal([]byte(fresh.PayloadJSON), &c2) == nil &&
				c2.Request.SourceRunID == card.Request.SourceRunID && c2.Request.SavedWorkflowID != "" {
				return *fresh, nil
			}
		}
		return *act, ErrWorkflowPublishDecided
	}
	workflows := s.activityServiceForRoot(store.root.ID)
	// 只保存用户看到的模板快照。审批期间的环境变化不得改变获批图或参数。
	graph := stripTaskBoundRuntimeParams(cloneGraph(card.Request.Graph))
	params := cloneWorkflowParameters(card.Request.Parameters)
	sourceNodes := append([]WorkflowPublishSourceNode(nil), card.Request.SourceNodes...)
	artifactRefs := append([]string(nil), card.Request.SourceArtifactRefs...)
	meta := &WorkflowMeta{
		Description:        "从已验证 Runflow 抽象的可复用流程",
		UseCases:           []string{},
		Tags:               []string{},
		AutoSelectEnabled:  true,
		SourceRunID:        run.ID,
		SourceNodes:        sourceNodes,
		SourceArtifactRefs: artifactRefs,
		SourcePermissions:  WorkflowGraphPermissions(graph),
	}
	if len(meta.SourcePermissions) == 0 {
		meta.SourcePermissions = append([]string(nil), card.Request.SourcePermissions...)
	}
	wf, err := workflows.SaveWorkflowTemplate(ctx, "", "", card.Request.Name, "user", graph, params, meta)
	if err != nil {
		body := fmt.Sprintf("Runflow 另存失败 · %s", err)
		_ = acts.UpdateBody(ctx, act.ID, body)
		_ = acts.UpdateStatus(ctx, act.ID, ActivityStatusFailed, nil)
		return *act, err
	}
	card.Request.SavedWorkflowID = wf.ID
	payload, err := json.Marshal(card)
	if err != nil {
		// Workflow 已创建；卡片载荷写不回去只影响幂等展示，不回滚定义。
		log.Printf("[kanban] runflow save %s created workflow %s but payload marshal failed: %v", act.ID, wf.ID, err)
	} else if err := acts.UpdatePayload(ctx, act.ID, string(payload)); err != nil {
		log.Printf("[kanban] runflow save %s created workflow %s but payload write failed: %v", act.ID, wf.ID, err)
	}
	body := fmt.Sprintf("已批准：Runflow `%s` 的运行图另存为新 Workflow「%s」（`%s`，%s）。", run.ID, card.Request.Name, wf.ID, wf.Revision)
	if err := acts.UpdateBody(ctx, act.ID, body); err != nil {
		return *act, err
	}
	if err := acts.UpdateStatus(ctx, act.ID, ActivityStatusCompleted, nil); err != nil {
		return *act, err
	}
	return s.reloadWorkflowPublishActivity(ctx, store, act.ID)
}

func (s *Service) failRunflowSaveCard(ctx context.Context, acts *ActivityStore, act *TaskActivity, body string) {
	_ = acts.UpdateBody(ctx, act.ID, body)
	_ = acts.UpdateStatus(ctx, act.ID, ActivityStatusFailed, nil)
	act.Status = ActivityStatusFailed
	act.Body = body
}

// activityServiceForRoot 取该 root 的 ActivityService —— 控制面 store 挂在它上面。
func (s *Service) activityServiceForRoot(rootID string) *WorkflowStore {
	svc, err := s.ActivityServiceForRoot(rootID)
	if err != nil || svc == nil {
		return nil
	}
	return svc.workflows
}

// reloadWorkflowPublishActivity 读回落库后的行并广播，让任务详情上的卡当场变样。
func (s *Service) reloadWorkflowPublishActivity(ctx context.Context, store *TaskStore, id string) (TaskActivity, error) {
	act, err := NewActivityStore(store.db).Get(ctx, id)
	if err != nil {
		return TaskActivity{}, err
	}
	s.broadcastWorkflowActivity(ctx, store, act, false, map[string]any{
		"status":       act.Status,
		"body":         act.Body,
		"payload_json": act.PayloadJSON,
	})
	return *act, nil
}
