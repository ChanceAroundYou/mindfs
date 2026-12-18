package agentgw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ExecuteApproved 对一行 approved 执行延迟动作并落终态：
//
//	成功       → executed + execution_status
//	CAS 冲突   → failed + ErrPreconditionFailed
//	目标错误   → failed（保留 execution_error）
//
// 非 approved 状态 → ErrApprovalAlreadyDecided。同一行只执行一次（状态守卫）。
func (s *ApprovalStore) ExecuteApproved(ctx context.Context, userID, id string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	if s.router == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Status != ApprovalApproved {
		return a, ErrApprovalAlreadyDecided
	}
	if !s.beginExecute(a.ID) {
		return a, ErrApprovalAlreadyDecided
	}
	defer s.endExecute(a.ID)
	now := s.clock()

	// 先核 CAS 锚点；冲突直接 failed（终态，不触达目标）。
	if verr := s.VerifyPrecondition(ctx, a); verr != nil {
		_ = s.finish(ctx, a.ID, ApprovalFailed, 0, verr.Error(), now)
		s.publish(a.ID)
		got, _ := s.load(ctx, userID, id)
		return got, verr
	}

	status, body, execErr := s.executeAction(ctx, a)
	if execErr != nil {
		msg := execErr.Error()
		if len(body) > 0 {
			msg = msg + ": " + string(body)
		}
		_ = s.finish(ctx, a.ID, ApprovalFailed, status, msg, now)
		s.publish(a.ID)
		got, _ := s.load(ctx, userID, id)
		return got, execErr
	}
	_ = s.finish(ctx, a.ID, ApprovalExecuted, status, "", now)
	s.publish(a.ID)
	return s.load(ctx, userID, id)
}

// beginExecute 领取一次批准执行权。同一张卡在进程内只能被一个调用执行，
// 防止 Decide 返回后两个入口同时读到 approved 后各打一次外部目标。
func (s *ApprovalStore) beginExecute(id string) bool {
	s.executing.Lock()
	defer s.executing.Unlock()
	if s.execSet[id] {
		return false
	}
	s.execSet[id] = true
	return true
}

func (s *ApprovalStore) endExecute(id string) {
	s.executing.Lock()
	delete(s.execSet, id)
	s.executing.Unlock()
}

func (s *ApprovalStore) finish(ctx context.Context, id string, status ApprovalStatus, execStatus int, execErr string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, execution_status = ?, execution_error = ?, executed_at = ?, updated_at = ?
		 WHERE id = ? AND status = ?`,
		string(status), execStatus, execErr, fmtTime(now), fmtTime(now), id, string(ApprovalApproved))
	return err
}

// VerifyPrecondition 校验 precondition_json 与目标当前状态一致。
// 空 precondition → 无 CAS，直接通过。
// 目前识别的锚点键：
//
//	workflow_id + scope + base_draft_revision → 读控制面草稿 revision 比对
//	updated_at                                → 读目标行 updated_at 比对（会话/任务删除）
//
// 未识别的锚点键 → ErrPreconditionFailed（fail-closed）。
func (s *ApprovalStore) VerifyPrecondition(ctx context.Context, a Approval) error {
	pre := a.Precondition
	if len(pre) == 0 {
		return nil
	}
	if _, ok := pre["updated_at"]; ok {
		return s.verifyUpdatedAtPrecondition(ctx, a, pre)
	}
	if _, ok := pre["base_draft_revision"]; ok {
		return s.verifyWorkflowRevisionPrecondition(ctx, a, pre)
	}
	return fmt.Errorf("%w: unrecognized precondition keys", ErrPreconditionFailed)
}

func (s *ApprovalStore) verifyWorkflowRevisionPrecondition(ctx context.Context, a Approval, pre map[string]any) error {
	want, _ := pre["base_draft_revision"].(string)
	workflowID := strings.TrimSpace(strOf(pre["workflow_id"]))
	if workflowID == "" {
		workflowID = strings.TrimSpace(strOf(a.Payload["workflow_id"]))
	}
	if workflowID == "" || strings.TrimSpace(want) == "" {
		return fmt.Errorf("%w: workflow precondition missing workflow_id/base_draft_revision", ErrPreconditionFailed)
	}
	resp, err := s.router.DoControlPlane(ctx, a.UserID, http.MethodGet, "/api/workflows/"+url.PathEscape(workflowID)+"/snapshot", nil)
	if err != nil {
		return fmt.Errorf("read workflow snapshot: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("read workflow snapshot: status %d", resp.StatusCode)
	}
	var snap struct {
		Draft struct {
			Revision string `json:"revision"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(resp.Body, &snap); err != nil {
		return fmt.Errorf("decode workflow snapshot: %w", err)
	}
	if snap.Draft.Revision != want {
		return fmt.Errorf("%w: workflow draft revision %s != %s", ErrPreconditionFailed, snap.Draft.Revision, want)
	}
	return nil
}

func (s *ApprovalStore) verifyUpdatedAtPrecondition(ctx context.Context, a Approval, pre map[string]any) error {
	want := strings.TrimSpace(strOf(pre["updated_at"]))
	if want == "" {
		return fmt.Errorf("%w: empty updated_at anchor", ErrPreconditionFailed)
	}
	current, err := s.readTargetUpdatedAt(ctx, a)
	if err != nil {
		return fmt.Errorf("read target updated_at: %w", err)
	}
	if current != want {
		return fmt.Errorf("%w: target updated_at %s != %s", ErrPreconditionFailed, current, want)
	}
	return nil
}

// readTargetUpdatedAt 读目标动作对象的当前 updated_at。当前没有单行的 GET 目标
// 端点暴露 updated_at 时，这段按 fail-closed 处理：无法读取 → 返回错误，执行器据此失败。
func (s *ApprovalStore) readTargetUpdatedAt(ctx context.Context, a Approval) (string, error) {
	return "", fmt.Errorf("%w: updated_at anchor not readable for %s", ErrPreconditionFailed, a.ActionKind)
}

// executeAction 按 ActionKind 分派；目标节点经 Router.DoNode，工作流发布经
// Router.DoControlPlane。返回目标 HTTP 状态与 body。
func (s *ApprovalStore) executeAction(ctx context.Context, a Approval) (int, []byte, error) {
	switch a.ActionKind {
	case "session.delete":
		key := strings.TrimSpace(strOf(a.Payload["session_key"]))
		if key == "" {
			return 0, nil, errors.New("session.delete: missing session_key")
		}
		return s.doNode(ctx, a, http.MethodDelete, "/api/sessions/"+url.PathEscape(key), nil)
	case "session.maintenance.purge_empty", "session.maintenance.rescue", "session.maintenance.restore":
		key := strings.TrimSpace(strOf(a.Payload["session_key"]))
		if key == "" {
			return 0, nil, errors.New(a.ActionKind + ": missing session_key")
		}
		suffix := map[string]string{
			"session.maintenance.purge_empty": "purge",
			"session.maintenance.rescue":      "rescue",
			"session.maintenance.restore":     "restore",
		}[a.ActionKind]
		body, _ := json.Marshal(map[string]any{"root_id": a.TargetRootID, "confirm": true})
		return s.doNode(ctx, a, http.MethodPost, "/api/sessions/"+url.PathEscape(key)+"/maintenance/"+suffix, body)
	case "task.worktree.teardown":
		id := strings.TrimSpace(strOf(a.Payload["task_id"]))
		if id == "" {
			id = strings.TrimSpace(a.OriginTaskID)
		}
		if id == "" {
			return 0, nil, errors.New("task.worktree.teardown: missing task_id")
		}
		body, _ := json.Marshal(map[string]any{"root_id": a.TargetRootID})
		return s.doNode(ctx, a, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/finish-worktree", body)
	case "task.delete":
		id := strings.TrimSpace(strOf(a.Payload["task_id"]))
		if id == "" {
			return 0, nil, errors.New("task.delete: missing task_id")
		}
		return s.doNode(ctx, a, http.MethodDelete, "/api/tasks/"+url.PathEscape(id), nil)
	case "schedule.delete":
		id := strings.TrimSpace(strOf(a.Payload["schedule_id"]))
		if id == "" {
			return 0, nil, errors.New("schedule.delete: missing schedule_id")
		}
		return s.doNode(ctx, a, http.MethodDelete, "/api/scheduled-agent-tasks/"+url.PathEscape(id), nil)
	case "session.archive":
		key := strings.TrimSpace(strOf(a.Payload["session_key"]))
		if key == "" {
			return 0, nil, errors.New("session.archive: missing session_key")
		}
		body, _ := json.Marshal(map[string]any{"archived": boolOf(a.Payload["archived"])})
		return s.doNode(ctx, a, http.MethodPost, "/api/sessions/"+url.PathEscape(key)+"/archive", body)
	case "task.cancel":
		id := strings.TrimSpace(strOf(a.Payload["task_id"]))
		if id == "" {
			id = strings.TrimSpace(a.OriginTaskID)
		}
		if id == "" {
			return 0, nil, errors.New("task.cancel: missing task_id")
		}
		rootID := strings.TrimSpace(a.TargetRootID)
		if rootID == "" {
			rootID = strings.TrimSpace(a.OriginRootID)
		}
		body, _ := json.Marshal(map[string]any{
			"root_id": rootID,
			"reason":  strings.TrimSpace(a.Reason),
		})
		return s.doNode(ctx, a, http.MethodPost, "/api/tasks/"+url.PathEscape(id)+"/cancel", body)
	case "workflow.publish_project", "workflow.publish_global":
		return s.doWorkflowPublish(ctx, a)
	default:
		return 0, nil, fmt.Errorf("%w: %q", ErrUnsupportedActionKind, a.ActionKind)
	}
}

func (s *ApprovalStore) doNode(ctx context.Context, a Approval, method, path string, body []byte) (int, []byte, error) {
	target := strings.TrimSpace(a.TargetNode)
	if target == "" {
		target = strings.TrimSpace(a.OriginNode)
	}
	path = withRoot(path, a.TargetRootID)
	resp, err := s.router.DoNode(ctx, a.UserID, target, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, resp.Body, nil
	}
	return resp.StatusCode, resp.Body, fmt.Errorf("target status %d", resp.StatusCode)
}

func (s *ApprovalStore) doWorkflowPublish(ctx context.Context, a Approval) (int, []byte, error) {
	workflowID := strings.TrimSpace(strOf(a.Payload["workflow_id"]))
	if workflowID == "" {
		return 0, nil, errors.New("workflow publish: missing workflow_id")
	}
	body, _ := json.Marshal(map[string]any{
		"confirmed_revision": strOf(a.Precondition["base_draft_revision"]),
		"published_by":       "approval",
	})
	resp, err := s.router.DoControlPlane(ctx, a.UserID, http.MethodPost, "/api/workflows/"+url.PathEscape(workflowID)+"/publish", body)
	if err != nil {
		return 0, nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, resp.Body, nil
	}
	return resp.StatusCode, resp.Body, fmt.Errorf("target status %d", resp.StatusCode)
}

func withRoot(path, rootID string) string {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "root=" + url.QueryEscape(rootID)
}

func strOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", x)
	}
}

func boolOf(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(x)
		return b
	default:
		return false
	}
}
