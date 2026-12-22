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
//	终态写回失败 → ErrApprovalExecutionUnknown（保留 executing，禁止重放）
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
	if a.Status == ApprovalExecuting {
		if s.isExecutingLocally(a.ID) {
			return a, ErrApprovalAlreadyDecided
		}
		return s.failInterruptedExecution(ctx, userID, id, a)
	}
	if a.Status != ApprovalApproved {
		return a, ErrApprovalAlreadyDecided
	}
	if !s.beginExecute(a.ID) {
		return a, ErrApprovalAlreadyDecided
	}
	defer s.endExecute(a.ID)
	now := s.clock()
	if err := s.claimExecution(ctx, a.ID, now); err != nil {
		if errors.Is(err, errApprovalNotClaimed) {
			return a, ErrApprovalAlreadyDecided
		}
		return a, err
	}
	s.publish(a.ID)
	a.Status = ApprovalExecuting

	// 先核 CAS 锚点；冲突直接 failed（终态，不触达目标）。
	if verr := s.VerifyPrecondition(ctx, a); verr != nil {
		finishErr := s.finish(ctx, a.ID, ApprovalFailed, 0, verr.Error(), now)
		s.publish(a.ID)
		got, loadErr := s.load(ctx, userID, id)
		if finishErr != nil || loadErr != nil {
			if loadErr != nil {
				return a, errors.Join(ErrApprovalExecutionUnknown, finishErr, loadErr)
			}
			return got, ErrApprovalExecutionUnknown
		}
		return got, verr
	}

	status, body, execErr := s.executeAction(ctx, a)
	if execErr != nil {
		msg := execErr.Error()
		if len(body) > 0 {
			msg = msg + ": " + string(body)
		}
		finishErr := s.finish(ctx, a.ID, ApprovalFailed, status, msg, now)
		s.publish(a.ID)
		got, loadErr := s.load(ctx, userID, id)
		if finishErr != nil || loadErr != nil {
			return a, errors.Join(ErrApprovalExecutionUnknown, execErr, finishErr, loadErr)
		}
		return got, execErr
	}
	finishErr := s.finish(ctx, a.ID, ApprovalExecuted, status, "", now)
	s.publish(a.ID)
	got, loadErr := s.load(ctx, userID, id)
	if finishErr != nil || loadErr != nil {
		return got, errors.Join(ErrApprovalExecutionUnknown, finishErr, loadErr)
	}
	return got, nil
}

var errApprovalNotClaimed = errors.New("approval not claimed")

const approvalExecutionInterruptedMessage = "执行被进程中断，外部结果未知；需人工核对，不会自动重试"

func approvalExecutionUnknownMessage(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return approvalExecutionInterruptedMessage
	}
	return approvalExecutionInterruptedMessage + " (" + reason + ")"
}

// ApprovalExecutionInterrupted 判断该审批是否因执行中断落为结果未知的 failed；
// 这类记录只能人工核查，不得自动重放。
func ApprovalExecutionInterrupted(a Approval) bool {
	return a.Status == ApprovalFailed && strings.Contains(a.ExecutionError, "外部结果未知")
}

// MarkExecutionUnknown 把仍可进入执行的 pending/approved/executing 审批
// 收口为 failed+结果未知。用于 pending ask 已标记 execution_unknown、或恢复时
// 确认执行权已被领取的场景；已 executed/其他终态保持不变，重复调用幂等。
func (s *ApprovalStore) MarkExecutionUnknown(ctx context.Context, userID, id, reason string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Status != ApprovalPending && a.Status != ApprovalApproved && a.Status != ApprovalExecuting {
		return a, nil
	}
	now := s.clock()
	msg := approvalExecutionUnknownMessage(reason)
	_, err = s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, execution_error = ?, executed_at = ?, updated_at = ?
		 WHERE id = ? AND user_id = ? AND status IN (?, ?, ?)`,
		string(ApprovalFailed), msg, fmtTime(now), fmtTime(now),
		a.ID, userID, string(ApprovalPending), string(ApprovalApproved), string(ApprovalExecuting))
	if err != nil {
		return Approval{}, err
	}
	s.publish(a.ID)
	return s.load(ctx, userID, id)
}

// RecoverInterruptedExecutions closes rows left in executing by a previous
// process. Reaching executing means the durable claim happened before an
// external side effect; whether that side effect completed is unknown, so the
// row becomes failed and is never replayed automatically.
func (s *ApprovalStore) RecoverInterruptedExecutions(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, ErrApprovalStoreNotReady
	}
	now := s.clock()
	msg := approvalExecutionInterruptedMessage
	res, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, execution_error = ?, executed_at = ?, updated_at = ? WHERE status = ?`,
		string(ApprovalFailed), msg, fmtTime(now), fmtTime(now), string(ApprovalExecuting))
	if err != nil {
		return 0, err
	}
	changed, _ := res.RowsAffected()
	return changed, nil
}

// claimExecution 用 CAS 把 approved 改成持久化的 executing。
// 领取之后进程崩溃/重启，重启路径看到 executing 会明确落成 failed，
// 绝不把未知结果当作批准后未执行而自动重放。
func (s *ApprovalStore) claimExecution(ctx context.Context, id string, now time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(ApprovalExecuting), fmtTime(now), id, string(ApprovalApproved))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errApprovalNotClaimed
	}
	return nil
}

// failInterruptedExecution 收口崩溃遗留的 executing 行：外部副作用是否成功
// 无法从本地证实，落 failed 并写明未知，避免再次执行同一动作。
func (s *ApprovalStore) failInterruptedExecution(ctx context.Context, userID, id string, a Approval) (Approval, error) {
	now := s.clock()
	msg := approvalExecutionInterruptedMessage
	_, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, execution_error = ?, executed_at = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(ApprovalFailed), msg, fmtTime(now), fmtTime(now), id, string(ApprovalExecuting))
	if err != nil {
		return a, err
	}
	s.publish(id)
	got, err := s.load(ctx, userID, id)
	if err != nil {
		return a, err
	}
	return got, ErrApprovalExecutionUnknown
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

func (s *ApprovalStore) isExecutingLocally(id string) bool {
	s.executing.Lock()
	defer s.executing.Unlock()
	return s.execSet[id]
}

func (s *ApprovalStore) endExecute(id string) {
	s.executing.Lock()
	delete(s.execSet, id)
	s.executing.Unlock()
}

func (s *ApprovalStore) finish(ctx context.Context, id string, status ApprovalStatus, execStatus int, execErr string, now time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, execution_status = ?, execution_error = ?, executed_at = ?, updated_at = ?
		 WHERE id = ? AND status = ?`,
		string(status), execStatus, execErr, fmtTime(now), fmtTime(now), id, string(ApprovalExecuting))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("approval %s finish not applied", id)
	}
	return nil
}

// VerifyPrecondition 校验 precondition_json 与目标当前状态一致。
// 空 precondition → 无 CAS，直接通过。
// 目前识别的锚点键：
//
//	workflow_id + scope + base_draft_revision → 读控制面草稿 revision 比对
//	updated_at                                → 读目标行 updated_at 比对（会话/任务删除）
//
// 未识别的锚点键 → ErrPreconditionFailed（fail-closed）。
func (s *ApprovalExecutor) VerifyPrecondition(ctx context.Context, a Approval) error {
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

func (s *ApprovalExecutor) verifyWorkflowRevisionPrecondition(ctx context.Context, a Approval, pre map[string]any) error {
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

func (s *ApprovalExecutor) verifyUpdatedAtPrecondition(ctx context.Context, a Approval, pre map[string]any) error {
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
func (s *ApprovalExecutor) readTargetUpdatedAt(ctx context.Context, a Approval) (string, error) {
	return "", fmt.Errorf("%w: updated_at anchor not readable for %s", ErrPreconditionFailed, a.ActionKind)
}

// executeAction 按 ActionKind 分派；目标节点经 Router.DoNode，工作流发布经
// Router.DoControlPlane。返回目标 HTTP 状态与 body。
func (s *ApprovalExecutor) executeAction(ctx context.Context, a Approval) (int, []byte, error) {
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

func (s *ApprovalExecutor) doNode(ctx context.Context, a Approval, method, path string, body []byte) (int, []byte, error) {
	target := strings.TrimSpace(a.TargetNode)
	if target == "" {
		target = strings.TrimSpace(a.OriginNode)
	}
	path = withRoot(path, a.TargetRootID)
	resp, err := s.router.DoNode(ctx, a.UserID, target, method, path, body)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrDispatchUnknown, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, resp.Body, nil
	}
	return resp.StatusCode, resp.Body, fmt.Errorf("target status %d", resp.StatusCode)
}

func (s *ApprovalExecutor) doWorkflowPublish(ctx context.Context, a Approval) (int, []byte, error) {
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
		return 0, nil, fmt.Errorf("%w: %w", ErrDispatchUnknown, err)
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
