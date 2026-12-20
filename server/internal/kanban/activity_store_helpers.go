package kanban

import (
	"time"
)

// activity_store.go 的记录扫描与时间/状态小工具。与写路径分开，
// 避免读取辅助函数把 store 主体顶过 500 行硬线。

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func parseActivityTime(raw string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

// formatActivityTime 把可选时间写成表里的 TEXT 表示；零值写空串。
func formatActivityTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// activityStatusTerminal 报告状态是否已经收口。只有终态写 completed_at。
func activityStatusTerminal(status string) bool {
	switch status {
	case ActivityStatusCompleted, ActivityStatusFailed, ActivityStatusCancelled:
		return true
	default:
		return false
	}
}

// scanActivityRecord 同时接受 *sql.Row 与 *sql.Rows（复用包内 scanner 接口）。
func scanActivityRecord(row scanner) (*TaskActivity, error) {
	var (
		a                TaskActivity
		hidden           int
		created, updated string
		completed        string
	)
	if err := row.Scan(
		&a.ID, &a.TaskID, &a.RootID, &a.Type, &a.Author, &a.Role, &a.Body,
		&a.WorkflowChoice, &a.WorkflowVersionID, &a.Status, &a.Summary, &a.Severity,
		&a.Class, &a.RunID, &a.RunflowNodeID, &a.SessionKey,
		&a.PayloadJSON, &a.ToolUseID,
		&a.ReplyToID, &a.RouterDecisionID, &a.Purpose, &a.Ordinal, &hidden,
		&created, &updated, &completed,
	); err != nil {
		return nil, err
	}
	a.Hidden = hidden != 0
	a.CreatedAt = parseActivityTime(created)
	a.UpdatedAt = parseActivityTime(updated)
	a.CompletedAt = parseActivityTime(completed)
	return &a, nil
}
