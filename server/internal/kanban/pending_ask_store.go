package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	pendingAskTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"
	pendingAskColumns    = `id, task_id, runflow_id, node_id, source, kind, session_key, tool_call_id,
questions_json, action_target_json, action_kind, action_payload_json, action_precondition_json,
action_summary, action_reason, user_id, origin_node, root_id, caller_role, caller_agent, caller_origin,
authorized_scope_json, decision_id, expires_at, status, answer_json, answer_claim_token,
answer_claimed_by, answer_claimed_at, answer_delivered_at, execution_claim_token,
execution_claimed_by, execution_claimed_at, execution_result_json, execution_error, executed_at,
execution_unknown_at, execution_unknown_reason, execution_result_delivered_at, decided_by,
decided_user_id, decision_note, decided_at, end_reason, ended_by, ended_at, created_at, updated_at`
)

type PendingAskStore struct {
	db  *sql.DB
	now func() time.Time
	// createMu 串行化 CreatePendingAsk 的 decision 查重与写入；跨进程冲突由唯一索引兜底。
	createMu sync.Mutex
}

func NewPendingAskStore(db *sql.DB) *PendingAskStore {
	return &PendingAskStore{db: db, now: func() time.Time { return time.Now().UTC() }}
}

func (s *PendingAskStore) ready() error {
	if s == nil || s.db == nil {
		return ErrPendingAskStoreNotReady
	}
	return nil
}

func (s *PendingAskStore) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func formatPendingAskTime(t time.Time) string {
	return t.UTC().Format(pendingAskTimeLayout)
}

func parsePendingAskTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{pendingAskTimeLayout, time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid pending ask timestamp %q", raw)
}

func parsePendingAskOptionalTime(raw string) (*time.Time, error) {
	t, err := parsePendingAskTime(raw)
	if err != nil {
		return nil, err
	}
	if t.IsZero() {
		return nil, nil
	}
	return &t, nil
}

func marshalPendingAskObject(v map[string]any) (string, error) {
	if len(v) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func marshalPendingAskQuestions(v []PendingAskQuestion) (string, error) {
	if len(v) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func marshalPendingAskStringSlice(v []string) (string, error) {
	if len(v) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func decodePendingAskObject(raw string, dst *map[string]any) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return nil
	}
	return json.Unmarshal([]byte(raw), dst)
}

func decodePendingAskQuestions(raw string) ([]PendingAskQuestion, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil, nil
	}
	var out []PendingAskQuestion
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodePendingAskStringSlice(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func decodePendingAskAnswer(raw string) (PendingAskAnswer, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return PendingAskAnswer{}, nil
	}
	var out PendingAskAnswer
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return PendingAskAnswer{}, err
	}
	return out, nil
}

type pendingAskRowScanner interface {
	Scan(dest ...any) error
}

func scanPendingAsk(sc pendingAskRowScanner) (PendingAsk, error) {
	var (
		a                                                     PendingAsk
		source, kind, status, claimedBy, decidedBy, endedBy   string
		questions, target, payload, precondition, scope       string
		answer, execResult                                    string
		expiresAt, answerClaimedAt, answerDeliveredAt         string
		execClaimedAt, executedAt, unknownAt, resultDelivered string
		decidedAt, endedAt, createdRaw, updatedRaw            string
	)
	err := sc.Scan(
		&a.ID, &a.TaskID, &a.RunflowID, &a.NodeID, &source, &kind, &a.SessionKey, &a.ToolCallID,
		&questions, &target, &a.ActionKind, &payload, &precondition,
		&a.ActionSummary, &a.ActionReason, &a.UserID, &a.OriginNode, &a.RootID, &a.CallerRole,
		&a.CallerAgent, &a.CallerOrigin, &scope, &a.DecisionID, &expiresAt, &status, &answer,
		&a.AnswerClaimToken, &claimedBy, &answerClaimedAt, &answerDeliveredAt, &a.ExecutionClaimToken,
		&a.ExecutionClaimedBy, &execClaimedAt, &execResult, &a.ExecutionError, &executedAt,
		&unknownAt, &a.ExecutionUnknownReason, &resultDelivered, &decidedBy,
		&a.DecidedUserID, &a.DecisionNote, &decidedAt, &a.EndReason, &endedBy, &endedAt,
		&createdRaw, &updatedRaw,
	)
	if err != nil {
		return PendingAsk{}, err
	}
	a.Source = PendingAskSource(source)
	a.Kind = PendingAskKind(kind)
	a.Status = PendingAskStatus(status)
	a.AnswerClaimedBy = PendingAskActorRole(claimedBy)
	a.DecidedBy = PendingAskActorRole(decidedBy)
	a.EndedBy = PendingAskActorRole(endedBy)
	if a.Questions, err = decodePendingAskQuestions(questions); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask questions: %w", err)
	}
	if err := decodePendingAskObject(target, &a.ActionTarget); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask action target: %w", err)
	}
	if err := decodePendingAskObject(payload, &a.ActionPayload); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask action payload: %w", err)
	}
	if err := decodePendingAskObject(precondition, &a.ActionPrecondition); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask action precondition: %w", err)
	}
	if a.AuthorizedScope, err = decodePendingAskStringSlice(scope); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask authorized scope: %w", err)
	}
	if a.Answer, err = decodePendingAskAnswer(answer); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask answer: %w", err)
	}
	if err := decodePendingAskObject(execResult, &a.ExecutionResult); err != nil {
		return PendingAsk{}, fmt.Errorf("decode pending ask execution result: %w", err)
	}
	for _, item := range []struct {
		raw string
		dst **time.Time
	}{
		{expiresAt, &a.ExpiresAt}, {answerClaimedAt, &a.AnswerClaimedAt},
		{answerDeliveredAt, &a.AnswerDeliveredAt}, {execClaimedAt, &a.ExecutionClaimedAt},
		{executedAt, &a.ExecutedAt}, {unknownAt, &a.ExecutionUnknownAt},
		{resultDelivered, &a.ExecutionResultDeliveredAt}, {decidedAt, &a.DecidedAt},
		{endedAt, &a.EndedAt},
	} {
		if *item.dst, err = parsePendingAskOptionalTime(item.raw); err != nil {
			return PendingAsk{}, err
		}
	}
	if a.CreatedAt, err = parsePendingAskTime(createdRaw); err != nil {
		return PendingAsk{}, err
	}
	if a.UpdatedAt, err = parsePendingAskTime(updatedRaw); err != nil {
		return PendingAsk{}, err
	}
	return a, nil
}

func (s *PendingAskStore) GetPendingAsk(ctx context.Context, id string) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return PendingAsk{}, fmt.Errorf("%w: id is required", ErrPendingAskInvalid)
	}
	ask, err := scanPendingAsk(s.db.QueryRowContext(ctx,
		`SELECT `+pendingAskColumns+` FROM pending_asks WHERE id = ? LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return PendingAsk{}, ErrPendingAskNotFound
	}
	if err != nil {
		return PendingAsk{}, fmt.Errorf("get pending ask: %w", err)
	}
	return ask, nil
}

func (s *PendingAskStore) GetPendingAskByDecisionID(ctx context.Context, decisionID string) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return PendingAsk{}, fmt.Errorf("%w: decision id is required", ErrPendingAskInvalid)
	}
	ask, err := scanPendingAsk(s.db.QueryRowContext(ctx,
		`SELECT `+pendingAskColumns+` FROM pending_asks WHERE decision_id = ? LIMIT 1`, decisionID))
	if errors.Is(err, sql.ErrNoRows) {
		return PendingAsk{}, ErrPendingAskNotFound
	}
	if err != nil {
		return PendingAsk{}, fmt.Errorf("get pending ask by decision id: %w", err)
	}
	return ask, nil
}

func (s *PendingAskStore) CreatePendingAsk(ctx context.Context, in PendingAskCreate) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	in.ID = strings.TrimSpace(in.ID)
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.RunflowID = strings.TrimSpace(in.RunflowID)
	in.NodeID = strings.TrimSpace(in.NodeID)
	in.Source = PendingAskSource(strings.TrimSpace(string(in.Source)))
	in.Kind = PendingAskKind(strings.TrimSpace(string(in.Kind)))
	in.SessionKey = strings.TrimSpace(in.SessionKey)
	in.ToolCallID = strings.TrimSpace(in.ToolCallID)
	in.ActionKind = strings.TrimSpace(in.ActionKind)
	in.ActionSummary = strings.TrimSpace(in.ActionSummary)
	in.ActionReason = strings.TrimSpace(in.ActionReason)
	in.UserID = strings.TrimSpace(in.UserID)
	in.OriginNode = strings.TrimSpace(in.OriginNode)
	in.RootID = strings.TrimSpace(in.RootID)
	in.CallerRole = strings.TrimSpace(in.CallerRole)
	in.CallerAgent = strings.TrimSpace(in.CallerAgent)
	in.CallerOrigin = strings.TrimSpace(in.CallerOrigin)
	in.DecisionID = strings.TrimSpace(in.DecisionID)
	in.Questions = normalizePendingAskQuestions(in.Questions)
	if err := validatePendingAskCreate(in); err != nil {
		return PendingAsk{}, err
	}
	questionsJSON, err := marshalPendingAskQuestions(in.Questions)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal questions: %v", ErrPendingAskInvalid, err)
	}
	targetJSON, err := marshalPendingAskObject(in.ActionTarget)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action target: %v", ErrPendingAskInvalid, err)
	}
	payloadJSON, err := marshalPendingAskObject(in.ActionPayload)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action payload: %v", ErrPendingAskInvalid, err)
	}
	preconditionJSON, err := marshalPendingAskObject(in.ActionPrecondition)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action precondition: %v", ErrPendingAskInvalid, err)
	}
	scopeJSON, err := marshalPendingAskStringSlice(in.AuthorizedScope)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal authorized scope: %v", ErrPendingAskInvalid, err)
	}
	if in.ID == "" {
		in.ID = newID("ask")
	}
	if in.DecisionID != "" {
		existing, err := s.GetPendingAskByDecisionID(ctx, in.DecisionID)
		if err == nil {
			return pendingAskDecisionReplay(existing, in)
		}
		if !errors.Is(err, ErrPendingAskNotFound) {
			return PendingAsk{}, err
		}
	}
	now := s.clock()
	createdAt := now
	if !in.CreatedAt.IsZero() {
		createdAt = in.CreatedAt.UTC()
	}
	expiresAt := ""
	if in.ExpiresAt != nil && !in.ExpiresAt.IsZero() {
		expiresAt = formatPendingAskTime(*in.ExpiresAt)
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO pending_asks (`+pendingAskColumns+`) VALUES (`+
		strings.TrimSuffix(strings.Repeat("?, ", 48), ", ")+`)`,
		in.ID, in.TaskID, in.RunflowID, in.NodeID, string(in.Source), string(in.Kind),
		in.SessionKey, in.ToolCallID, questionsJSON, targetJSON, in.ActionKind, payloadJSON,
		preconditionJSON, in.ActionSummary, in.ActionReason, in.UserID, in.OriginNode, in.RootID,
		in.CallerRole, in.CallerAgent, in.CallerOrigin, scopeJSON, in.DecisionID, expiresAt,
		string(PendingAskStatusPending), "", "", "", "", "",
		"", "", "", "{}", "",
		"", "", "", "",
		"", "", "", "",
		"", "", "",
		formatPendingAskTime(createdAt), formatPendingAskTime(now))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			if in.DecisionID != "" {
				existing, getErr := s.GetPendingAskByDecisionID(ctx, in.DecisionID)
				if getErr == nil {
					return pendingAskDecisionReplay(existing, in)
				}
				if !errors.Is(getErr, ErrPendingAskNotFound) {
					return PendingAsk{}, getErr
				}
			}
			return PendingAsk{}, ErrPendingAskExists
		}
		return PendingAsk{}, fmt.Errorf("insert pending ask: %w", err)
	}
	return s.GetPendingAsk(ctx, in.ID)
}

func (s *PendingAskStore) ListPendingAsks(ctx context.Context, filter PendingAskFilter) ([]PendingAsk, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	if filter.Source != "" && !validPendingAskSource(filter.Source) {
		return nil, fmt.Errorf("%w: invalid source %q", ErrPendingAskInvalid, filter.Source)
	}
	if filter.Kind != "" && filter.Kind != PendingAskKindQuestion && filter.Kind != PendingAskKindApproval {
		return nil, fmt.Errorf("%w: invalid kind %q", ErrPendingAskInvalid, filter.Kind)
	}
	if filter.Status != "" && !validPendingAskStatus(filter.Status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrPendingAskInvalid, filter.Status)
	}
	if filter.Limit < 0 {
		return nil, fmt.Errorf("%w: negative limit", ErrPendingAskInvalid)
	}
	var where []string
	var args []any
	addEq := func(column, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		where = append(where, column+" = ?")
		args = append(args, value)
	}
	if filter.Source != "" {
		where = append(where, "source = ?")
		args = append(args, string(filter.Source))
	}
	if filter.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, string(filter.Kind))
	}
	addEq("task_id", filter.TaskID)
	addEq("runflow_id", filter.RunflowID)
	addEq("node_id", filter.NodeID)
	addEq("session_key", filter.SessionKey)
	addEq("tool_call_id", filter.ToolCallID)
	addEq("user_id", filter.UserID)
	addEq("root_id", filter.RootID)
	addEq("decision_id", filter.DecisionID)
	if filter.Status != "" {
		where = append(where, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.OpenOnly {
		where = append(where, `status IN ('pending', 'answering', 'approved', 'executing', 'execution_unknown') AND (status IN ('executing', 'execution_unknown') OR expires_at = '' OR expires_at > ?)`)
		args = append(args, formatPendingAskTime(s.clock()))
	}
	query := `SELECT ` + pendingAskColumns + ` FROM pending_asks`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at ASC, id ASC"
	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending asks: %w", err)
	}
	defer rows.Close()
	asks := make([]PendingAsk, 0)
	for rows.Next() {
		ask, err := scanPendingAsk(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pending ask: %w", err)
		}
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending asks rows: %w", err)
	}
	return asks, nil
}

func (s *PendingAskStore) ListOpenPendingAsks(ctx context.Context, filter PendingAskFilter) ([]PendingAsk, error) {
	filter.OpenOnly = true
	return s.ListPendingAsks(ctx, filter)
}

func validPendingAskSource(source PendingAskSource) bool {
	switch source {
	case PendingAskSourceNode, PendingAskSourceRouter, PendingAskSourceWorkflowGate,
		PendingAskSourceActionGate, PendingAskSourceSession:
		return true
	default:
		return false
	}
}

func validPendingAskStatus(status PendingAskStatus) bool {
	switch status {
	case PendingAskStatusPending, PendingAskStatusAnswering, PendingAskStatusDelivered,
		PendingAskStatusApproved, PendingAskStatusExecuting, PendingAskStatusExecutionUnknown,
		PendingAskStatusExecuted, PendingAskStatusRejected, PendingAskStatusFailed,
		PendingAskStatusCancelled, PendingAskStatusExpired, PendingAskStatusInvalidated:
		return true
	default:
		return false
	}
}

func validPendingAskActorRole(role PendingAskActorRole) bool {
	switch role {
	case PendingAskActorUser, PendingAskActorController, PendingAskActorRouter:
		return true
	default:
		return false
	}
}
