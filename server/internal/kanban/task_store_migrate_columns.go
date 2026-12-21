package kanban

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
)

// dropColumnIfPresent 删掉一个已退役的列（G-WTN 的 harness 退役）。
//
// 删列不可逆，所以只要列里还有非空值，动手前先在库旁边留一份 VACUUM INTO 快照
// （持久盘、跟库同目录）。列全空时不写快照：没有信息可丢，也不该让每台节点白占
// 一份几十 MB 的副本 —— 本机上这两列实测都是空的。
// 新库根本没有这一列，直接跳过。
func (s *TaskStore) dropColumnIfPresent(table, column, backupSuffix string) error {
	var present int
	if err := s.db.QueryRow(
		fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info(%q) WHERE name = %q`, table, column),
	).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	var nonEmpty int
	if err := s.db.QueryRow(
		fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE %q <> ''`, table, column),
	).Scan(&nonEmpty); err != nil {
		return err
	}
	backup := ""
	if nonEmpty > 0 {
		path, err := taskDBPath(s.root)
		if err != nil {
			return err
		}
		backup = path + backupSuffix
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err := s.db.Exec(`VACUUM INTO ?`, backup); err != nil {
			return fmt.Errorf("backup before dropping %s.%s: %w", table, column, err)
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %q DROP COLUMN %q`, table, column)); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "no such column") {
		return err
	}
	if backup == "" {
		log.Printf("[kanban] %s.%s column dropped (all values empty, no backup written)", table, column)
	} else {
		log.Printf("[kanban] %s.%s column dropped (%d rows carried values); backup at %s", table, column, nonEmpty, backup)
	}
	return nil
}

// dropRunflowNodeHarness 删掉运行节点表的 harness：它和 agent 永远指同一个值。
func (s *TaskStore) dropRunflowNodeHarness() error {
	return s.dropColumnIfPresent(s.runflowNodesTable(), "harness", ".pre-harness-drop")
}

// dropRouterEventHarness 删掉 router_events.harness（G-WTN 的第二半）。
// 节点行退役 harness 后不再回填事件行，新行一律空，这一列只剩历史包袱。
func (s *TaskStore) dropRouterEventHarness() error {
	return s.dropColumnIfPresent("router_events", "harness", ".pre-event-harness-drop")
}
