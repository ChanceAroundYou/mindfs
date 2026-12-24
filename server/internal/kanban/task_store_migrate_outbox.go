package kanban

import (
	"context"
	"fmt"
	"log"
	"strings"
)

// retireOutboxTables 是 G-WTQ 的收尾：把存量库 continue_requests 里还没送达、
// 且投递结果可确定的留言搬进 message_queue，然后 DROP 掉这两张旧表。
//
// 分类沿用 messages 阶段的规则（consumed 不迁、结果不可确定的不自动重发、
// 绑定过的走 node 通道并带上已解析的目标）。生产迁移不写 legacy_migration_map，
// 只按 phase 计数留痕。新库没有这两张表，直接跳过。
func (s *TaskStore) retireOutboxTables() error {
	if s.keepLegacyOutbox {
		return nil
	}
	ctx := context.Background()
	// 排空只认 continue_requests（分类的唯一来源）。只有孤儿 outbox_items 时
	// 没有可迁的正文，直接删表。
	if legacyTableExists(ctx, s.db, "continue_requests") || legacyTableExists(ctx, s.db, "outbox_items") {
		var phase LegacyMigrationPhaseReport
		var err error
		if legacyTableExists(ctx, s.db, "continue_requests") {
			phase, err = legacyMigrateQueuedMessagesTo(ctx, s.db, s.now().UTC(), nil)
			if err != nil {
				return fmt.Errorf("drain legacy messages: %w", err)
			}
			if phase.Rejected > 0 || phase.ManualReview > 0 {
				// 拒迁与人工复核的行不自动重发；旧表随后删掉，证据留在日志里。
				log.Printf("[kanban/migrate] legacy messages drained: migrated=%d skipped=%d rejected=%d manual_review=%d",
					phase.Migrated, phase.Skipped, phase.Rejected, phase.ManualReview)
			}
		}
		for _, table := range []string{"outbox_items", "continue_requests"} {
			if !legacyTableExists(ctx, s.db, table) {
				continue
			}
			if _, err := s.db.Exec(`DROP TABLE ` + table); err != nil {
				return fmt.Errorf("drop legacy %s: %w", table, err)
			}
		}
	}
	// Project Router 3a 独立 outbox 迁移：建收件索引/回执与发送端 outbox 表。
	// 只增新表、幂等可重跑，与旧 outbox 退役在同一迁移步骤完成。
	if err := MigrateProjectMessagingSchema(s.db); err != nil {
		return err
	}
	return recordSchemaMigration(s.db, schemaStepRetireOutbox)
}

// migrateMessageQueueState 给存量库补上 message_queue 的三列。
//
//   - state：「为什么这行还没消费」的留存判据（queued / pending_phase /
//     needs_user / blocked / unknown），不是多级投递状态——终态一律删行。
//   - node_run_id：这条留言绑到哪一次 attempt。node_id 存图节点 id（投递按它
//     匹配），同一图节点可以有多次 attempt，只靠 session/binding_version 反查
//     会在「点名投给更早会话」时分不清是哪一次。
//   - payload_json：任务对话消息随行的选择元数据（workflow_choice、agent、
//     client_message_id 等），参与幂等载荷比较；普通投递留言留空。
func (s *TaskStore) migrateMessageQueueState() error {
	for _, stmt := range []string{
		`ALTER TABLE message_queue ADD COLUMN state TEXT NOT NULL DEFAULT 'queued'`,
		`ALTER TABLE message_queue ADD COLUMN node_run_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE message_queue ADD COLUMN payload_json TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("message queue column: %w", err)
		}
	}
	return nil
}
