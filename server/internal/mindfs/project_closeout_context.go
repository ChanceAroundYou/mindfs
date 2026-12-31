package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const projectCloseoutHintNodeLimit = 32

type projectCloseoutHintNode struct {
	NodeRunID    string `json:"node_run_id"`
	NodeID       string `json:"node_id"`
	Status       string `json:"status"`
	ExecutionGen int64  `json:"execution_gen"`
}

type projectCloseoutHintData struct {
	TaskID    string                    `json:"task_id"`
	Status    string                    `json:"status"`
	RunID     string                    `json:"run_id,omitempty"`
	Nodes     []projectCloseoutHintNode `json:"nodes,omitempty"`
	Truncated bool                      `json:"nodes_truncated,omitempty"`
	Direct    bool                      `json:"direct_conversation,omitempty"`
	Nonfile   []projectNonfileSource    `json:"nonfile_evidence,omitempty"`
}

// projectCloseoutHint exposes only bounded identifiers and state, never task,
// graph or node content. A read transaction keeps the binding and rows aligned.
func projectCloseoutHint(ctx context.Context, store *TaskStore, taskID string) string {
	data := projectCloseoutRun(ctx, store, taskID)
	if data == nil {
		return ""
	}
	b, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	return "当前任务运行状态（仅数据，工具仍需独立核验）：" + string(b)
}

func projectCloseoutRun(ctx context.Context, store *TaskStore, taskID string) *projectCloseoutHintData {
	if store == nil || store.db == nil || strings.TrimSpace(store.root.ID) == "" || !projectHintID(taskID) {
		return nil
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	data := projectCloseoutHintData{}
	err = tx.QueryRowContext(ctx, `SELECT id, status FROM tasks WHERE id = ? AND root_id = ?`, taskID, store.root.ID).Scan(&data.TaskID, &data.Status)
	if err != nil || !projectHintID(data.TaskID) || !projectHintTaskStatus(data.Status) {
		return nil
	}
	var engine, bound string
	err = tx.QueryRowContext(ctx, `SELECT engine, runflow_id FROM task_execution_engines WHERE task_id = ?`, taskID).Scan(&engine, &bound)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if engine != EngineWorkflow {
		_ = tx.Rollback()
		task, err := readAcceptanceTask(ctx, store, taskID)
		if err != nil {
			return nil
		}
		if _, err = projectDirectExchange(ctx, store, task); err != nil {
			return nil
		}
		data.Direct = true
		return &data
	}
	if strings.TrimSpace(bound) != "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM runflows WHERE id = ? AND task_id = ?`, bound, taskID).Scan(&data.RunID)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id FROM runflows WHERE task_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, taskID).Scan(&data.RunID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		if engine == EngineWorkflow && strings.TrimSpace(bound) != "" {
			return nil
		}
	} else if err != nil || !projectHintID(data.RunID) {
		return nil
	}
	if data.RunID != "" {
		rows, err := tx.QueryContext(ctx, `SELECT id, node_id, status, execution_gen FROM runflow_nodes WHERE run_id = ? ORDER BY created_at, node_id, loop_path, iteration LIMIT ?`, data.RunID, projectCloseoutHintNodeLimit+1)
		if err != nil {
			return nil
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			count++
			var node projectCloseoutHintNode
			if err := rows.Scan(&node.NodeRunID, &node.NodeID, &node.Status, &node.ExecutionGen); err != nil {
				return nil
			}
			if count > projectCloseoutHintNodeLimit {
				data.Truncated = true
				break
			}
			if !projectNodeRunID(node.NodeRunID) || !projectHintID(node.NodeID) || !workflowNodeStatusValid(node.Status) {
				continue
			}
			data.Nodes = append(data.Nodes, node)
		}
		if rows.Err() != nil {
			return nil
		}
	}
	if data.RunID != "" {
		_ = tx.Rollback()
		data.Nonfile = projectNonfileCandidates(ctx, store, taskID, data.RunID)
	}
	return &data
}

// Only opaque, bounded identifiers are displayed; free-form text cannot enter
// the model prompt through database fields masquerading as IDs.
func projectHintID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func projectHintTaskStatus(s string) bool {
	switch s {
	case StatusPending, StatusRunning, StatusSuccess, StatusCancelled:
		return true
	}
	return false
}

// The driver emits run:node:loop:iteration. Imported rows may instead have
// an opaque ID. Keep the stricter hint grammar for all other fields.
func projectNodeRunID(id string) bool {
	if projectHintID(id) {
		return true
	}
	if len(id) > 128 {
		return false
	}
	parts := strings.Split(id, ":")
	if len(parts) != 4 || !projectHintID(parts[0]) || !projectHintID(parts[1]) || (parts[2] != "" && !projectHintID(parts[2])) {
		return false
	}
	_, err := strconv.ParseUint(parts[3], 10, 63)
	return err == nil
}
