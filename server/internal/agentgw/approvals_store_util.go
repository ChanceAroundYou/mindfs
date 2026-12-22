package agentgw

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// approvalColumns 是 action_approvals 的完整列序（scanApproval 按它读）。
const approvalColumns = `id, user_id, origin_node, origin_root_id, origin_session, origin_task_id,
	caller_role, caller_agent, reason, target_node, target_root_id, action_kind, summary,
	payload_json, precondition_json, decision_id, status, decision_note, decided_by, decided_at,
	execution_status, execution_error, executed_at, expires_at, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanApproval(r scanner) (Approval, error) {
	var (
		a                                  Approval
		payload, precondition              string
		decidedAt, executedAt              string
		expiresAt, createdAt, updatedAtStr string
		status                             string
	)
	if err := r.Scan(
		&a.ID, &a.UserID, &a.OriginNode, &a.OriginRootID, &a.OriginSession, &a.OriginTaskID,
		&a.CallerRole, &a.CallerAgent, &a.Reason, &a.TargetNode, &a.TargetRootID, &a.ActionKind, &a.Summary,
		&payload, &precondition, &a.DecisionID, &status, &a.DecisionNote, &a.DecidedBy, &decidedAt,
		&a.ExecutionStatus, &a.ExecutionError, &executedAt, &expiresAt, &createdAt, &updatedAtStr,
	); err != nil {
		return Approval{}, err
	}
	a.Status = ApprovalStatus(status)
	a.Payload = unmarshalMap(payload)
	a.Precondition = unmarshalMap(precondition)
	a.DecidedAt = parseTimePtr(decidedAt)
	a.ExecutedAt = parseTimePtr(executedAt)
	a.ExpiresAt = parseTime(expiresAt)
	a.CreatedAt = parseTime(createdAt)
	a.UpdatedAt = parseTime(updatedAtStr)
	return a, nil
}

func newApprovalID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "appr_" + hex.EncodeToString(b[:]), nil
}

func marshalMap(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(raw string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, raw)
	return t
}

func (s *ApprovalStore) clock() time.Time {
	if s == nil || s.now == nil {
		return time.Now().UTC()
	}
	return s.now()
}

func parseTimePtr(raw string) *time.Time {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return &t
}
