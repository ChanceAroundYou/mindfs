package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const legacyRunflowNodesDDL = `
CREATE TABLE IF NOT EXISTS runflow_nodes (
	id                  TEXT PRIMARY KEY,
	task_id             TEXT NOT NULL,
	runflow_id          TEXT NOT NULL,
	graph_node_id       TEXT NOT NULL,
	name                TEXT NOT NULL DEFAULT '',
	kind                TEXT NOT NULL DEFAULT '',
	agent               TEXT NOT NULL DEFAULT '',
	model               TEXT NOT NULL DEFAULT '',
	status              TEXT NOT NULL,
	pending_reason      TEXT NOT NULL DEFAULT '',
	last_error          TEXT NOT NULL DEFAULT '',
	current_session_key TEXT NOT NULL DEFAULT '',
	session_history_json TEXT NOT NULL DEFAULT '[]',
	attempt_history_json TEXT NOT NULL DEFAULT '[]',
	binding_state       TEXT NOT NULL DEFAULT 'none',
	binding_version     INTEGER NOT NULL DEFAULT 0,
	ever_bound          INTEGER NOT NULL DEFAULT 0,
	worktree_id         TEXT NOT NULL DEFAULT '',
	worktree_path       TEXT NOT NULL DEFAULT '',
	worktree_branch     TEXT NOT NULL DEFAULT '',
	output_json         TEXT NOT NULL DEFAULT '{}',
	attempt_count       INTEGER NOT NULL DEFAULT 0,
	started_at          TEXT NOT NULL DEFAULT '',
	finished_at         TEXT NOT NULL DEFAULT '',
	created_at          TEXT NOT NULL,
	updated_at          TEXT NOT NULL,
	revision            INTEGER NOT NULL DEFAULT 1,
	diagnostic          TEXT NOT NULL DEFAULT '',
	UNIQUE(runflow_id, graph_node_id)
);`

type legacyNodeProjectionResult struct {
	Phase              LegacyMigrationPhaseReport
	ProjectedNodes     int
	MultiAttemptGroups int
	AmbiguousBindings  int
	Diagnostics        []string
}

type legacyNodeAttemptRow struct {
	ID             string
	RunID          string
	NodeID         string
	LoopPath       string
	Iteration      int
	Attempt        int
	Agent          string
	Model          string
	SessionKey     string
	BindingVersion int
	Status         string
	InputJSON      string
	OutputJSON     string
	StartedAt      string
	FinishedAt     string
	PrevAttemptID  string
	CreatedAt      string
	UpdatedAt      string
	WorktreeID     string
	WorktreePath   string
	WorktreeBranch string
	NotBefore      string
	UnknownReason  string
}

type legacyNodeAttemptHistory struct {
	AttemptID      string `json:"attempt_id"`
	LoopPath       string `json:"loop_path,omitempty"`
	Iteration      int    `json:"iteration"`
	Attempt        int    `json:"attempt"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	SessionKey     string `json:"session_key,omitempty"`
	BindingVersion int    `json:"binding_version"`
	LegacyStatus   string `json:"legacy_status"`
	MappedStatus   string `json:"mapped_status"`
	PendingReason  string `json:"pending_reason,omitempty"`
	OutputJSON     any    `json:"output_json"`
	InputJSON      any    `json:"input_json,omitempty"`
	PrevAttemptID  string `json:"prev_attempt_id,omitempty"`
	WorktreeID     string `json:"worktree_id,omitempty"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	NotBefore      string `json:"not_before,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	FinishedAt     string `json:"finished_at,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

type legacyProjectedNode struct {
	ID                 string
	TaskID             string
	RunflowID          string
	GraphNodeID        string
	Name               string
	Kind               string
	Agent              string
	Model              string
	Status             string
	PendingReason      string
	LastError          string
	CurrentSessionKey  string
	SessionHistoryJSON string
	AttemptHistoryJSON string
	BindingState       string
	BindingVersion     int
	EverBound          bool
	WorktreeID         string
	WorktreePath       string
	WorktreeBranch     string
	OutputJSON         string
	AttemptCount       int
	StartedAt          string
	FinishedAt         string
	CreatedAt          string
	UpdatedAt          string
	Diagnostic         string
	Outcome            string
	LegacyState        string
	AttemptIDs         []string
	SessionHistory     []string
	LoopPaths          []string
	Diagnostics        []string
}

func legacyProjectUniqueNodes(ctx context.Context, db *sql.DB, now time.Time) (legacyNodeProjectionResult, error) {
	result := legacyNodeProjectionResult{Phase: LegacyMigrationPhaseReport{Name: legacyMigrationPhaseNodes}}
	if _, err := db.ExecContext(ctx, legacyRunflowNodesDDL); err != nil {
		return result, err
	}
	rows, err := db.QueryContext(ctx, `
SELECT id, run_id, node_id, loop_path, iteration, attempt, agent, model,
	session_key, binding_version, status, input_json, output_json, started_at, finished_at,
	prev_attempt_id, created_at, updated_at, worktree_id, worktree_path, worktree_branch,
	not_before, unknown_reason
FROM workflow_node_runs
ORDER BY run_id, node_id, id`)
	if err != nil {
		return result, err
	}
	type nodeKey struct{ runID, nodeID string }
	grouped := map[nodeKey][]legacyNodeAttemptRow{}
	for rows.Next() {
		var row legacyNodeAttemptRow
		if err := rows.Scan(&row.ID, &row.RunID, &row.NodeID, &row.LoopPath, &row.Iteration, &row.Attempt,
			&row.Agent, &row.Model, &row.SessionKey, &row.BindingVersion, &row.Status,
			&row.InputJSON, &row.OutputJSON, &row.StartedAt, &row.FinishedAt, &row.PrevAttemptID,
			&row.CreatedAt, &row.UpdatedAt, &row.WorktreeID, &row.WorktreePath, &row.WorktreeBranch,
			&row.NotBefore, &row.UnknownReason); err != nil {
			rows.Close()
			return result, err
		}
		key := nodeKey{runID: row.RunID, nodeID: row.NodeID}
		grouped[key] = append(grouped[key], row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()

	runInfo := map[string]struct{ taskID, graphJSON string }{}
	runRows, err := db.QueryContext(ctx, `SELECT id, task_id, graph_json FROM workflow_runs`)
	if err != nil {
		return result, err
	}
	for runRows.Next() {
		var id, taskID, graphJSON string
		if err := runRows.Scan(&id, &taskID, &graphJSON); err != nil {
			runRows.Close()
			return result, err
		}
		runInfo[id] = struct{ taskID, graphJSON string }{taskID: taskID, graphJSON: graphJSON}
	}
	if err := runRows.Err(); err != nil {
		runRows.Close()
		return result, err
	}
	runRows.Close()

	keys := make([]nodeKey, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].runID == keys[j].runID {
			return keys[i].nodeID < keys[j].nodeID
		}
		return keys[i].runID < keys[j].runID
	})

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	for _, key := range keys {
		attempts := grouped[key]
		run, ok := runInfo[key.runID]
		if !ok || strings.TrimSpace(run.taskID) == "" {
			result.Phase.Rejected++
			detail := map[string]any{"reason": "missing_workflow_run", "attempt_count": len(attempts)}
			if err := upsertLegacyMigrationAudit(ctx, tx, now, legacyMigrationAudit{
				EntityKind: "runflow_node", LegacyID: key.runID + "/" + key.nodeID,
				TargetTable: "runflow_nodes", Outcome: "rejected", NewState: "manual_review",
				Detail: detail,
			}); err != nil {
				return result, err
			}
			result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("node %s/%s: missing workflow_runs row, not projected", key.runID, key.nodeID))
			continue
		}
		projected := legacyBuildProjectedNode(run.taskID, key.runID, key.nodeID, run.graphJSON, attempts)
		if projected.BindingState == "ambiguous" {
			result.AmbiguousBindings++
		}
		if len(attempts) > 1 {
			result.MultiAttemptGroups++
		}
		if projected.Outcome == "manual_review" {
			result.Phase.ManualReview++
		} else {
			result.Phase.Migrated++
		}
		if projected.Diagnostic != "" {
			result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("node %s/%s: %s", key.runID, key.nodeID, projected.Diagnostic))
		}
		if err := legacyUpsertRunflowNode(ctx, tx, projected); err != nil {
			return result, err
		}
		detail := map[string]any{
			"attempt_count":       projected.AttemptCount,
			"node_run_ids":        projected.AttemptIDs,
			"loop_paths":          projected.LoopPaths,
			"current_session_key": projected.CurrentSessionKey,
			"session_history":     projected.SessionHistory,
			"binding_state":       projected.BindingState,
			"binding_version":     projected.BindingVersion,
			"ever_bound":          projected.EverBound,
			"legacy_status":       projected.LegacyState,
			"mapped_status":       projected.Status,
			"pending_reason":      projected.PendingReason,
			"diagnostics":         projected.Diagnostics,
		}
		if err := upsertLegacyMigrationAudit(ctx, tx, now, legacyMigrationAudit{
			EntityKind: "runflow_node", LegacyID: key.runID + "/" + key.nodeID,
			TargetTable: "runflow_nodes", TargetID: projected.ID,
			LegacyState: projected.LegacyState, NewState: projected.Status,
			Outcome: projected.Outcome, Detail: detail,
		}); err != nil {
			return result, err
		}
		result.ProjectedNodes++
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func legacyBuildProjectedNode(taskID, runID, nodeID, graphJSON string, input []legacyNodeAttemptRow) legacyProjectedNode {
	attempts := append([]legacyNodeAttemptRow(nil), input...)
	sort.SliceStable(attempts, func(i, j int) bool {
		ti := legacyNodeAttemptSortTime(attempts[i])
		tj := legacyNodeAttemptSortTime(attempts[j])
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if attempts[i].Attempt != attempts[j].Attempt {
			return attempts[i].Attempt < attempts[j].Attempt
		}
		if attempts[i].Iteration != attempts[j].Iteration {
			return attempts[i].Iteration < attempts[j].Iteration
		}
		if attempts[i].LoopPath != attempts[j].LoopPath {
			return attempts[i].LoopPath < attempts[j].LoopPath
		}
		return attempts[i].ID < attempts[j].ID
	})
	projected := legacyProjectedNode{
		ID:           "legacy-node:" + runID + ":" + nodeID,
		TaskID:       taskID,
		RunflowID:    runID,
		GraphNodeID:  nodeID,
		Name:         nodeID,
		CreatedAt:    "now-placeholder",
		Outcome:      "migrated",
		BindingState: "none",
	}
	var graph struct {
		Nodes []WorkflowNode `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(graphJSON), &graph); err == nil {
		for _, node := range graph.Nodes {
			if node.ID == nodeID {
				if strings.TrimSpace(node.Name) != "" {
					projected.Name = node.Name
				}
				projected.Kind = node.Kind
				break
			}
		}
	}
	latest := attempts[len(attempts)-1]
	projected.Agent = latest.Agent
	projected.Model = latest.Model
	projected.WorktreeID = latest.WorktreeID
	projected.WorktreePath = latest.WorktreePath
	projected.WorktreeBranch = latest.WorktreeBranch
	projected.OutputJSON = legacyNodeOutputJSON(latest.OutputJSON)
	projected.LastError = legacyNodeLastError(latest)
	projected.AttemptCount = len(attempts)
	for _, row := range attempts {
		projected.AttemptIDs = append(projected.AttemptIDs, row.ID)
		if strings.TrimSpace(row.SessionKey) != "" {
			projected.EverBound = true
		}
		if row.BindingVersion > projected.BindingVersion {
			projected.BindingVersion = row.BindingVersion
		}
		if row.LoopPath != "" {
			projected.LoopPaths = appendUniqueString(projected.LoopPaths, row.LoopPath)
		}
	}
	projected.CreatedAt, projected.UpdatedAt, projected.StartedAt, projected.FinishedAt = legacyNodeProjectionTimes(attempts)

	// 当前会话只能来自最新 attempt 的绑定事实；最新 attempt 为空表示旧系统已显式解绑，
	// 不能回退到更早的非空 session。多个并列最新 attempt 带不同 session 时停止自动恢复。
	latestRank := attempts[len(attempts)-1]
	latestRankRows := make([]legacyNodeAttemptRow, 0, 1)
	for _, row := range attempts {
		if legacySameNodeAttemptRank(row, latestRank) {
			latestRankRows = append(latestRankRows, row)
		}
	}
	distinctSessions := map[string]bool{}
	for _, row := range latestRankRows {
		distinctSessions[strings.TrimSpace(row.SessionKey)] = true
	}
	if len(distinctSessions) > 1 {
		projected.BindingState = "ambiguous"
		projected.CurrentSessionKey = ""
		keys := make([]string, 0, len(distinctSessions))
		for key := range distinctSessions {
			if key == "" {
				keys = append(keys, "<empty>")
			} else {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		projected.Diagnostics = append(projected.Diagnostics,
			"latest attempts disagree on session binding: "+strings.Join(keys, ","))
	} else {
		session := strings.TrimSpace(latestRank.SessionKey)
		if session != "" {
			projected.BindingState = "bound"
			projected.CurrentSessionKey = session
		} else if projected.EverBound {
			projected.BindingState = "unbound"
		} else {
			projected.BindingState = "none"
		}
	}
	for _, row := range attempts {
		session := strings.TrimSpace(row.SessionKey)
		if session == "" || session == projected.CurrentSessionKey {
			continue
		}
		projected.SessionHistory = appendUniqueString(projected.SessionHistory, session)
	}

	mappedStatus, pendingReason, diag := legacyMapRunflowNodeStatus(latest.Status)
	if diag != "" {
		projected.Diagnostics = append(projected.Diagnostics, diag)
	}
	if mappedStatus == "pending" && pendingReason != "" {
		projected.PendingReason = pendingReason
	}
	if projected.BindingState == "ambiguous" {
		mappedStatus = "pending"
		projected.PendingReason = "ambiguous_session_binding"
		projected.Outcome = "manual_review"
	} else if mappedStatus == "running" && projected.BindingState != "bound" {
		mappedStatus = "pending"
		projected.PendingReason = "legacy_session_" + projected.BindingState
		projected.Diagnostics = append(projected.Diagnostics,
			"running attempt has no unambiguous bound session")
		projected.Outcome = "manual_review"
	}
	if strings.EqualFold(strings.TrimSpace(latest.Status), "unknown") {
		projected.Outcome = "manual_review"
	}
	projected.Status = mappedStatus
	projected.LegacyState = latest.Status
	projected.Diagnostic = strings.Join(projected.Diagnostics, "; ")

	history := make([]legacyNodeAttemptHistory, 0, len(attempts))
	for _, row := range attempts {
		mapped, reason, _ := legacyMapRunflowNodeStatus(row.Status)
		history = append(history, legacyNodeAttemptHistory{
			AttemptID: row.ID, LoopPath: row.LoopPath, Iteration: row.Iteration, Attempt: row.Attempt,
			Agent: row.Agent, Model: row.Model, SessionKey: row.SessionKey,
			BindingVersion: row.BindingVersion, LegacyStatus: row.Status,
			MappedStatus: mapped, PendingReason: reason,
			OutputJSON:    legacyNodeJSONValue(row.OutputJSON),
			InputJSON:     legacyNodeJSONValue(row.InputJSON),
			PrevAttemptID: row.PrevAttemptID, WorktreeID: row.WorktreeID,
			WorktreePath: row.WorktreePath, WorktreeBranch: row.WorktreeBranch,
			NotBefore: row.NotBefore, StartedAt: row.StartedAt, FinishedAt: row.FinishedAt,
			CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
	}
	if raw, err := json.Marshal(history); err == nil {
		projected.AttemptHistoryJSON = string(raw)
	} else {
		projected.AttemptHistoryJSON = "[]"
	}
	if raw, err := json.Marshal(projected.SessionHistory); err == nil {
		projected.SessionHistoryJSON = string(raw)
	} else {
		projected.SessionHistoryJSON = "[]"
	}
	return projected
}

func legacyUpsertRunflowNode(ctx context.Context, tx *sql.Tx, node legacyProjectedNode) error {
	everBound := 0
	if node.EverBound {
		everBound = 1
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO runflow_nodes (
	id, task_id, runflow_id, graph_node_id, name, kind, agent, model, status,
	pending_reason, last_error, current_session_key, session_history_json, attempt_history_json,
	binding_state, binding_version, ever_bound, worktree_id, worktree_path, worktree_branch,
	output_json, attempt_count, started_at, finished_at, created_at, updated_at, revision, diagnostic
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
ON CONFLICT(runflow_id, graph_node_id) DO UPDATE SET
	id = excluded.id,
	task_id = excluded.task_id,
	name = excluded.name,
	kind = excluded.kind,
	agent = excluded.agent,
	model = excluded.model,
	status = excluded.status,
	pending_reason = excluded.pending_reason,
	last_error = excluded.last_error,
	current_session_key = excluded.current_session_key,
	session_history_json = excluded.session_history_json,
	attempt_history_json = excluded.attempt_history_json,
	binding_state = excluded.binding_state,
	binding_version = excluded.binding_version,
	ever_bound = excluded.ever_bound,
	worktree_id = excluded.worktree_id,
	worktree_path = excluded.worktree_path,
	worktree_branch = excluded.worktree_branch,
	output_json = excluded.output_json,
	attempt_count = excluded.attempt_count,
	started_at = excluded.started_at,
	finished_at = excluded.finished_at,
	created_at = excluded.created_at,
	updated_at = excluded.updated_at,
	revision = excluded.revision,
	diagnostic = excluded.diagnostic`,
		node.ID, node.TaskID, node.RunflowID, node.GraphNodeID, node.Name, node.Kind, node.Agent, node.Model,
		node.Status, node.PendingReason, node.LastError, node.CurrentSessionKey, node.SessionHistoryJSON,
		node.AttemptHistoryJSON, node.BindingState, node.BindingVersion, everBound, node.WorktreeID,
		node.WorktreePath, node.WorktreeBranch, node.OutputJSON, node.AttemptCount, node.StartedAt,
		node.FinishedAt, node.CreatedAt, node.UpdatedAt, node.Diagnostic)
	return err
}
