package mindfs

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ProjectToolRecord deliberately excludes arguments, results and errors.
type ProjectToolRecord struct {
	ID                    uint64
	Message, Name, Status string
}

const projectToolHistorySchema = `CREATE TABLE IF NOT EXISTS project_tool_history (
 id INTEGER PRIMARY KEY AUTOINCREMENT, node_id TEXT NOT NULL, root_id TEXT NOT NULL, ref_root_id TEXT NOT NULL, ref_project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL, revision INTEGER NOT NULL, project_id TEXT NOT NULL,
 owner_id TEXT NOT NULL, session_key TEXT NOT NULL, account TEXT NOT NULL,
 message_id TEXT NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL
); CREATE INDEX IF NOT EXISTS idx_project_tool_history_page ON project_tool_history
 (root_id, project_id, owner_id, session_key, account, message_id, id);`

func (s *Service) StartProjectTool(ctx context.Context, c ProjectContext, account, message, name string) (uint64, error) {
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return 0, err
	}
	// Opening the root may run migrations or wait for a concurrent opener.
	// Start the write budget only when the store is ready. Keep earlier caller deadlines.
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	r := c.Ref
	insert := `INSERT INTO project_tool_history
 (node_id,root_id,ref_root_id,ref_project_id,root_instance,revision,project_id,owner_id,session_key,account,message_id,name,status)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?, 'running')`
	args := []any{r.NodeID, c.RootID, r.RootID, r.ProjectID, r.RootInstance, r.Revision, c.ProjectID, c.OwnerID, c.SessionKey, account, message, name}
	result, err := store.db.ExecContext(ctx, insert, args...)
	if err != nil && strings.Contains(err.Error(), "no such table: project_tool_history") {
		if _, err = store.db.ExecContext(ctx, projectToolHistorySchema); err != nil {
			return 0, err
		}
		result, err = store.db.ExecContext(ctx, insert, args...)
	}
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	return uint64(id), err
}

func (s *Service) FinishProjectTool(ctx context.Context, c ProjectContext, account, message string, id uint64, status string) error {
	if status != "complete" && status != "failed" {
		return fmt.Errorf("invalid tool status")
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return err
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_tool_history SET status=? WHERE id=? AND node_id=? AND root_id=? AND ref_root_id=? AND ref_project_id=? AND root_instance=? AND revision=? AND project_id=? AND owner_id=? AND session_key=? AND account=? AND message_id=? AND status='running'`, status, id, c.Ref.NodeID, c.RootID, c.Ref.RootID, c.Ref.ProjectID, c.Ref.RootInstance, c.Ref.Revision, c.ProjectID, c.OwnerID, c.SessionKey, account, message)
	return err
}

func (s *Service) ProjectToolHistory(ctx context.Context, c ProjectContext, account string, messages []string, active []uint64) ([]ProjectToolRecord, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return nil, err
	}
	r := c.Ref
	args := []any{r.NodeID, c.RootID, r.RootID, r.ProjectID, r.RootInstance, r.Revision, c.ProjectID, c.OwnerID, c.SessionKey, account}
	for _, id := range messages {
		args = append(args, id)
	}
	base := `SELECT id,message_id,name,status FROM project_tool_history WHERE node_id=? AND root_id=? AND ref_root_id=? AND ref_project_id=? AND root_instance=? AND revision=? AND project_id=? AND owner_id=? AND session_key=? AND account=? AND message_id IN (` + strings.TrimRight(strings.Repeat("?,", len(messages)), ",") + `)`
	seen := map[uint64]bool{}
	var records []ProjectToolRecord
	read := func(query string, params []any) error {
		rows, e := store.db.QueryContext(ctx, query, params...)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var v ProjectToolRecord
			if e = rows.Scan(&v.ID, &v.Message, &v.Name, &v.Status); e != nil {
				return e
			}
			if !seen[v.ID] {
				seen[v.ID] = true
				records = append(records, v)
			}
		}
		return rows.Err()
	}
	if err = read(base+` ORDER BY id DESC LIMIT 10000`, args); err != nil {
		return nil, err
	}
	// Always include live calls even if more than 10,000 newer calls exist.
	for len(active) > 0 {
		n := len(active)
		if n > 500 {
			n = 500
		}
		params := append([]any(nil), args...)
		for _, id := range active[:n] {
			params = append(params, id)
		}
		if err = read(base+` AND id IN (`+strings.TrimRight(strings.Repeat("?,", n), ",")+`)`, params); err != nil {
			return nil, err
		}
		active = active[n:]
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	return records, nil
}
