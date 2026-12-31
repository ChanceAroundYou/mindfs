package mindfs

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// 验收项的落库层（Plan 2026-11-21 W1 T3）。显式登记按 (task, run)
// 整体替换 —— Router 每一轮登记的是「这一轮做完的样子」，不是一份追加日志。

// ReplaceAcceptanceItems 用 items 整体替换某一轮 Run 的验收项。seq 从 1 开始，
// 保证收尾报告里的编号稳定且可读。
func (s *TaskStore) ReplaceAcceptanceItems(ctx context.Context, taskID, runID string, items []AcceptanceItemInput) ([]AcceptanceItem, error) {
	return s.saveAcceptanceItems(ctx, taskID, runID, items, false)
}

// Claim-time inference may only fill an empty list. The read and insert
// share one transaction, so competing writes cannot be overwritten.
func (s *TaskStore) insertAcceptanceItemsIfEmpty(ctx context.Context, taskID, runID string, items []AcceptanceItemInput) (bool, error) {
	rows, err := s.saveAcceptanceItems(ctx, taskID, runID, items, true)
	return err == nil && len(rows) > 0, err
}

func (s *TaskStore) saveAcceptanceItems(ctx context.Context, taskID, runID string, items []AcceptanceItemInput, onlyEmpty bool) ([]AcceptanceItem, error) {
	normalize := normalizeAcceptanceItems
	if onlyEmpty || len(items) > acceptanceMaxItems {
		normalize = normalizeProjectCompletionItems
	}
	normalized, err := normalize(items)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if onlyEmpty {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM task_acceptance_items WHERE task_id=? AND run_id=?)", taskID, runID).Scan(&exists); err != nil || exists {
			return nil, err
		}
	} else if _, err := tx.ExecContext(ctx,
		`DELETE FROM task_acceptance_items WHERE task_id=? AND run_id=?`, taskID, runID); err != nil {
		return nil, err
	}
	out, err := insertAcceptanceRows(ctx, tx, taskID, runID, normalized, 0, now)
	if err != nil {
		return nil, err
	}
	if err := recordProjectEffect(ctx, tx, taskID, runID, "record_acceptance"); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// ListAcceptanceItems 按 (task, run) 取验收项；runID 为空表示直连任务。
func (s *TaskStore) ListAcceptanceItems(ctx context.Context, taskID, runID string) ([]AcceptanceItem, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, task_id, run_id, node_id, seq, text, evidence_class, status, evidence_ref, rework_round, created_at, updated_at
FROM task_acceptance_items WHERE task_id=? AND run_id=? ORDER BY seq`, taskID, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AcceptanceItem
	for rows.Next() {
		var item AcceptanceItem
		var class, createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.TaskID, &item.RunID, &item.NodeID, &item.Seq, &item.Text,
			&class, &item.Status, &item.EvidenceRef, &item.ReworkRound, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		item.EvidenceClass = AcceptanceEvidenceClass(class)
		item.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
		item.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
		out = append(out, item)
	}
	return out, rows.Err()
}

// BumpAcceptanceRework 把这一轮还开着的验收项的返工轮数 +1。只在证据门驳回
// （blockCompletion）时调用，纯审计：真正的补做上限由完成契约的 repairs 把关。
func (s *TaskStore) BumpAcceptanceRework(ctx context.Context, taskID, runID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE task_acceptance_items SET rework_round = rework_round + 1, updated_at = ?
WHERE task_id=? AND run_id=? AND status=?`,
		time.Now().UTC().Format(time.RFC3339Nano), taskID, runID, AcceptanceStatusOpen)
	return err
}

// MarkAcceptanceMet 在收尾成立时把这一轮全部验收项标成 met（进度证据）。
func (s *TaskStore) MarkAcceptanceMet(ctx context.Context, taskID, runID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE task_acceptance_items SET status = ?, updated_at = ?
WHERE task_id=? AND run_id=? AND status != ?`,
		AcceptanceStatusMet, time.Now().UTC().Format(time.RFC3339Nano),
		taskID, runID, AcceptanceStatusMet)
	return err
}

func insertAcceptanceRows(ctx context.Context, tx *sql.Tx, taskID, runID string, normalized []AcceptanceItemInput, offset int, now time.Time) ([]AcceptanceItem, error) {
	out := make([]AcceptanceItem, 0, len(normalized))
	for index, item := range normalized {
		row := AcceptanceItem{
			ID:            acceptanceItemID(taskID, runID, offset+index+1),
			TaskID:        taskID,
			RunID:         runID,
			NodeID:        item.NodeID,
			Seq:           offset + index + 1,
			Text:          item.Text,
			EvidenceClass: item.EvidenceClass,
			Status:        AcceptanceStatusOpen,
			EvidenceRef:   item.EvidenceRef,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO task_acceptance_items (id, task_id, run_id, node_id, seq, text, evidence_class, status, evidence_ref, rework_round, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
			row.ID, row.TaskID, row.RunID, row.NodeID, row.Seq, row.Text,
			string(row.EvidenceClass), row.Status, row.EvidenceRef,
			row.CreatedAt.Format(time.RFC3339Nano), row.UpdatedAt.Format(time.RFC3339Nano)); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *TaskStore) extendProjectAcceptance(ctx context.Context, taskID, runID string, prior []AcceptanceItem, items []AcceptanceItemInput) error {
	normalized, err := normalizeProjectCompletionItems(items)
	if err != nil {
		return err
	}
	if len(normalized) <= len(prior) {
		return fmt.Errorf("project closeout: invalid extension")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkReviewFence(ctx, tx, taskID); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_acceptance_items WHERE task_id=? AND run_id=?", taskID, runID).Scan(&count); err != nil {
		return err
	}
	if count != len(prior) {
		return fmt.Errorf("acceptance list changed during completion")
	}
	for i, v := range prior {
		var ok bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_acceptance_items WHERE id=? AND task_id=? AND run_id=? AND seq=? AND node_id=? AND text=? AND evidence_class=? AND evidence_ref=? AND status=? AND rework_round=?)`, v.ID, taskID, runID, i+1, v.NodeID, v.Text, v.EvidenceClass, v.EvidenceRef, v.Status, v.ReworkRound).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("acceptance item changed during completion")
		}
	}
	_, err = insertAcceptanceRows(ctx, tx, taskID, runID, normalized[len(prior):], len(prior), time.Now().UTC())
	if err != nil {
		return err
	}
	return tx.Commit()
}
