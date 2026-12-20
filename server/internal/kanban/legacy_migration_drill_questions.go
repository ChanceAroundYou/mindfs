package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type LegacyQuestionMigrationCounts struct {
	Total       int `json:"total"`
	Waiting     int `json:"waiting"`
	Migrated    int `json:"migrated"`
	Open        int `json:"open"`
	Invalidated int `json:"invalidated"`
	Skipped     int `json:"skipped"`
	Rejected    int `json:"rejected"`
}

type legacyQuestionActivityRow struct {
	ID            string
	TaskID        string
	RootID        string
	Role          string
	Author        string
	Status        string
	PayloadJSON   string
	SessionKey    string
	ToolUseID     string
	RunflowNodeID string
	Body          string
	CompletedAt   string
	CreatedAt     string
}

type legacyQuestionRunflowNodeRef struct{ runID, nodeID string }

type legacyQuestionSource struct {
	Source     PendingAskSource
	RunflowID  string
	NodeID     string
	SessionKey string
	ToolCallID string
}

// legacyMigratePendingQuestions 按计划 16.5 把旧 task_activities 中非审批的
// waiting_user 问题迁移到统一 pending_asks；只写副本库，跳过已回答/非等待项，
// 无效载荷或缺失归属显式审计，重复运行保持幂等。
func legacyMigratePendingQuestions(ctx context.Context, db *sql.DB, now time.Time) (LegacyMigrationPhaseReport, LegacyQuestionMigrationCounts, error) {
	phase := LegacyMigrationPhaseReport{
		Name: legacyMigrationPhaseQuestions,
		Note: "legacy task_activities question -> pending_asks (Kind=question)",
	}
	var counts LegacyQuestionMigrationCounts
	taskStatuses := map[string]string{}
	taskRows, err := db.QueryContext(ctx, `SELECT id, status FROM tasks`)
	if err != nil {
		return phase, counts, err
	}
	for taskRows.Next() {
		var id, status string
		if err := taskRows.Scan(&id, &status); err != nil {
			taskRows.Close()
			return phase, counts, err
		}
		taskStatuses[id] = strings.ToLower(strings.TrimSpace(status))
	}
	if err := taskRows.Err(); err != nil {
		taskRows.Close()
		return phase, counts, err
	}
	taskRows.Close()

	runflowNodes := map[string]legacyQuestionRunflowNodeRef{}
	nrRows, err := db.QueryContext(ctx, `SELECT id, run_id, node_id FROM workflow_node_runs`)
	if err != nil {
		return phase, counts, err
	}
	for nrRows.Next() {
		var id, runID, nodeID string
		if err := nrRows.Scan(&id, &runID, &nodeID); err != nil {
			nrRows.Close()
			return phase, counts, err
		}
		runflowNodes[id] = legacyQuestionRunflowNodeRef{runID: runID, nodeID: nodeID}
	}
	if err := nrRows.Err(); err != nil {
		nrRows.Close()
		return phase, counts, err
	}
	nrRows.Close()

	rows, err := db.QueryContext(ctx, `
SELECT id, task_id, root_id, role, author, status, payload_json, session_key,
	tool_use_id, node_run_id, body, completed_at, created_at
FROM task_activities
WHERE type = 'question'
ORDER BY task_id, id`)
	if err != nil {
		return phase, counts, err
	}
	var activities []legacyQuestionActivityRow
	for rows.Next() {
		var row legacyQuestionActivityRow
		if err := rows.Scan(&row.ID, &row.TaskID, &row.RootID, &row.Role, &row.Author,
			&row.Status, &row.PayloadJSON, &row.SessionKey, &row.ToolUseID, &row.RunflowNodeID,
			&row.Body, &row.CompletedAt, &row.CreatedAt); err != nil {
			rows.Close()
			return phase, counts, err
		}
		activities = append(activities, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return phase, counts, err
	}
	rows.Close()

	for _, row := range activities {
		counts.Total++
		legacyID := row.TaskID + "/" + row.ID
		waiting := strings.EqualFold(strings.TrimSpace(row.Status), "waiting_user")
		if strings.TrimSpace(row.Status) == "" && strings.TrimSpace(row.CompletedAt) == "" {
			waiting = true
		}
		if !waiting {
			if err := legacyAuditSkippedQuestion(ctx, db, now, row, "legacy_question_not_waiting"); err != nil {
				return phase, counts, err
			}
			counts.Skipped++
			phase.Skipped++
			continue
		}
		counts.Waiting++

		payload, questions, parseErr := legacyParseQuestionPayload(row.PayloadJSON, row.Body)
		if parseErr != nil {
			if err := legacyAuditRejectedQuestion(ctx, db, now, row, "invalid_question_payload", parseErr.Error()); err != nil {
				return phase, counts, err
			}
			counts.Rejected++
			phase.Rejected++
			continue
		}
		if strings.TrimSpace(row.CompletedAt) != "" || legacyPayloadHasAnswers(payload) {
			if err := legacyAuditSkippedQuestion(ctx, db, now, row, "already_answered"); err != nil {
				return phase, counts, err
			}
			counts.Skipped++
			phase.Skipped++
			continue
		}
		taskStatus, taskExists := taskStatuses[row.TaskID]
		if !taskExists || strings.TrimSpace(row.TaskID) == "" {
			if err := legacyAuditRejectedQuestion(ctx, db, now, row, "missing_task", ""); err != nil {
				return phase, counts, err
			}
			counts.Rejected++
			phase.Rejected++
			continue
		}

		source, diagnostics := legacyResolveQuestionSource(row, runflowNodes)
		askID := "legacy-question:" + row.TaskID + ":" + row.ID
		createdAt := now
		if parsed, ok := legacyParseTime(row.CreatedAt); ok {
			createdAt = parsed.UTC()
		}
		input := PendingAskCreate{
			ID:          askID,
			TaskID:      row.TaskID,
			RunflowID:   source.RunflowID,
			NodeID:      source.NodeID,
			Source:      source.Source,
			Kind:        PendingAskKindQuestion,
			SessionKey:  source.SessionKey,
			ToolCallID:  source.ToolCallID,
			Questions:   questions,
			RootID:      strings.TrimSpace(row.RootID),
			CallerRole:  strings.TrimSpace(row.Role),
			CallerAgent: strings.TrimSpace(row.Author),
			DecisionID:  askID,
			CreatedAt:   createdAt,
		}
		if err := validatePendingAskCreate(input); err != nil {
			if auditErr := legacyAuditRejectedQuestion(ctx, db, now, row, "invalid_question_create", err.Error()); auditErr != nil {
				return phase, counts, auditErr
			}
			counts.Rejected++
			phase.Rejected++
			continue
		}
		store := NewPendingAskStore(db)
		ask, createErr := store.CreatePendingAsk(ctx, input)
		if createErr != nil {
			if errors.Is(createErr, ErrPendingAskInvalid) || errors.Is(createErr, ErrPendingAskDecisionConflict) {
				if auditErr := legacyAuditRejectedQuestion(ctx, db, now, row, "invalid_question_create", createErr.Error()); auditErr != nil {
					return phase, counts, auditErr
				}
				counts.Rejected++
				phase.Rejected++
				continue
			}
			return phase, counts, fmt.Errorf("create pending question for legacy activity %s: %w", legacyID, createErr)
		}
		finalAsk := ask
		terminalTask := taskStatus == "success" || taskStatus == "cancelled" ||
			taskStatus == "completed" || taskStatus == "done" || taskStatus == "failed"
		if terminalTask && finalAsk.Status == PendingAskStatusPending {
			ended, endErr := store.EndPendingAsk(ctx, finalAsk.ID, PendingAskEnd{
				Outcome:   PendingAskEndInvalidated,
				Reason:    "legacy_task_terminal",
				ActorRole: PendingAskActorController,
			})
			if endErr != nil {
				return phase, counts, fmt.Errorf("end migrated legacy question %s: %w", legacyID, endErr)
			}
			finalAsk = ended
		}
		detail := map[string]any{
			"decision_id":    askID,
			"source":         string(source.Source),
			"runflow_id":     source.RunflowID,
			"node_id":        source.NodeID,
			"session_key":    source.SessionKey,
			"tool_call_id":   source.ToolCallID,
			"question_count": len(questions),
			"diagnostics":    diagnostics,
			"legacy_status":  row.Status,
		}
		if err := upsertLegacyMigrationAudit(ctx, db, now, legacyMigrationAudit{
			EntityKind: "legacy_question", LegacyID: legacyID,
			TargetTable: "pending_asks", TargetID: finalAsk.ID,
			LegacyState: row.Status, NewState: string(finalAsk.Status),
			Outcome: "migrated", Detail: detail,
		}); err != nil {
			return phase, counts, err
		}
		counts.Migrated++
		phase.Migrated++
		if finalAsk.Status == PendingAskStatusPending {
			counts.Open++
		} else if finalAsk.Status == PendingAskStatusInvalidated {
			counts.Invalidated++
		}
		if len(diagnostics) > 0 {
			phase.ManualReview++
			phase.Note += "; source fallback: " + legacyID
		}
	}
	return phase, counts, nil
}

func legacyResolveQuestionSource(row legacyQuestionActivityRow, runflowNodes map[string]legacyQuestionRunflowNodeRef) (legacyQuestionSource, []string) {
	var diagnostics []string
	session := strings.TrimSpace(row.SessionKey)
	toolCall := strings.TrimSpace(row.ToolUseID)
	runflowNodeID := strings.TrimSpace(row.RunflowNodeID)
	if runflowNodeID != "" {
		if ref, ok := runflowNodes[runflowNodeID]; ok && session != "" && toolCall != "" {
			return legacyQuestionSource{
				Source: PendingAskSourceNode, RunflowID: ref.runID, NodeID: ref.nodeID,
				SessionKey: session, ToolCallID: toolCall,
			}, diagnostics
		}
		if _, ok := runflowNodes[runflowNodeID]; !ok {
			diagnostics = append(diagnostics, "node_run_missing:"+runflowNodeID)
		} else if session == "" {
			diagnostics = append(diagnostics, "node_question_missing_session")
		} else {
			diagnostics = append(diagnostics, "node_question_missing_tool_call")
		}
	}
	if session != "" {
		return legacyQuestionSource{
			Source: PendingAskSourceSession, SessionKey: session, ToolCallID: toolCall,
		}, diagnostics
	}
	return legacyQuestionSource{Source: PendingAskSourceRouter}, diagnostics
}

func legacyAuditSkippedQuestion(ctx context.Context, db *sql.DB, now time.Time, row legacyQuestionActivityRow, reason string) error {
	return upsertLegacyMigrationAudit(ctx, db, now, legacyMigrationAudit{
		EntityKind: "legacy_question", LegacyID: row.TaskID + "/" + row.ID,
		TargetTable: "pending_asks", LegacyState: row.Status, NewState: "skipped",
		Outcome: "skipped", Detail: map[string]any{"reason": reason},
	})
}

func legacyAuditRejectedQuestion(ctx context.Context, db *sql.DB, now time.Time, row legacyQuestionActivityRow, reason, errorText string) error {
	return upsertLegacyMigrationAudit(ctx, db, now, legacyMigrationAudit{
		EntityKind: "legacy_question", LegacyID: row.TaskID + "/" + row.ID,
		TargetTable: "pending_asks", LegacyState: row.Status, NewState: "rejected",
		Outcome: "rejected", Detail: map[string]any{"reason": reason, "error": errorText},
	})
}

func legacyParseQuestionPayload(raw, body string) (map[string]any, []PendingAskQuestion, error) {
	payload := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			return nil, nil, fmt.Errorf("decode payload: %w", err)
		}
		object, ok := decoded.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("payload must be a JSON object")
		}
		payload = object
	}
	var questions []PendingAskQuestion
	if rawQuestions, exists := payload["questions"]; exists && rawQuestions != nil {
		items, ok := rawQuestions.([]any)
		if !ok {
			return payload, nil, fmt.Errorf("questions must be an array")
		}
		for i, item := range items {
			question, err := legacyParseQuestionItem(item, i)
			if err != nil {
				return payload, nil, err
			}
			questions = append(questions, question)
		}
	}
	if len(questions) == 0 {
		text := ""
		for _, key := range []string{"question", "text", "prompt"} {
			if value, ok := payload[key].(string); ok && strings.TrimSpace(value) != "" {
				text = value
				break
			}
		}
		if strings.TrimSpace(text) == "" {
			text = strings.TrimSpace(body)
		}
		if strings.TrimSpace(text) == "" {
			return payload, nil, fmt.Errorf("question text is required")
		}
		options, err := legacyParseQuestionOptions(payload["options"], "q_0")
		if err != nil {
			return payload, nil, err
		}
		allowFree := len(options) == 0
		if v, ok := payload["allowFreeText"].(bool); ok {
			allowFree = v
		} else if v, ok := payload["allow_free_text"].(bool); ok {
			allowFree = v
		}
		header, _ := payload["header"].(string)
		questions = append(questions, PendingAskQuestion{
			ID: "q_0", Question: text, Header: header, Options: options, AllowFreeText: allowFree,
		})
	}
	return payload, questions, nil
}

func legacyParseQuestionItem(raw any, index int) (PendingAskQuestion, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return PendingAskQuestion{}, fmt.Errorf("question %d must be an object", index)
	}
	id := strings.TrimSpace(legacyStringField(object, "id"))
	if id == "" {
		id = fmt.Sprintf("q_%d", index)
	}
	text := legacyStringField(object, "question")
	if strings.TrimSpace(text) == "" {
		text = legacyStringField(object, "text")
	}
	if strings.TrimSpace(text) == "" {
		text = legacyStringField(object, "prompt")
	}
	options, err := legacyParseQuestionOptions(object["options"], id)
	if err != nil {
		return PendingAskQuestion{}, err
	}
	allowFree := len(options) == 0
	if value, ok := object["allowFreeText"].(bool); ok {
		allowFree = value
	} else if value, ok := object["allow_free_text"].(bool); ok {
		allowFree = value
	}
	multi := false
	if value, ok := object["multiSelect"].(bool); ok {
		multi = value
	} else if value, ok := object["multi_select"].(bool); ok {
		multi = value
	}
	return PendingAskQuestion{
		ID: id, Question: text, Header: legacyStringField(object, "header"),
		Options: options, MultiSelect: multi, AllowFreeText: allowFree,
	}, nil
}

func legacyParseQuestionOptions(raw any, questionID string) ([]PendingAskOption, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("options must be an array")
	}
	options := make([]PendingAskOption, 0, len(items))
	for j, item := range items {
		option := PendingAskOption{ID: fmt.Sprintf("%s_o_%d", questionID, j)}
		switch value := item.(type) {
		case string:
			option.Label = value
		case map[string]any:
			if id := strings.TrimSpace(legacyStringField(value, "id")); id != "" {
				option.ID = id
			}
			option.Label = legacyStringField(value, "label")
			if strings.TrimSpace(option.Label) == "" {
				option.Label = legacyStringField(value, "text")
			}
			option.Description = legacyStringField(value, "description")
		default:
			return nil, fmt.Errorf("option %d must be a string or object", j)
		}
		options = append(options, option)
	}
	return options, nil
}

func legacyStringField(object map[string]any, key string) string {
	if object == nil {
		return ""
	}
	value, _ := object[key].(string)
	return value
}

func legacyPayloadHasAnswers(payload map[string]any) bool {
	raw, exists := payload["answers"]
	if !exists || raw == nil {
		return false
	}
	switch value := raw.(type) {
	case map[string]any:
		return len(value) > 0
	case []any:
		return len(value) > 0
	case string:
		return strings.TrimSpace(value) != ""
	case bool:
		return value
	default:
		return true
	}
}
