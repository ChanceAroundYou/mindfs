package mindfs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func upsertLegacyMigrationAudit(ctx context.Context, ex legacyMigrationExecer, now time.Time, a legacyMigrationAudit) error {
	detail := a.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	rawDetail, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = ex.ExecContext(ctx, `
INSERT INTO legacy_migration_map
	(entity_kind, legacy_id, target_table, target_id, legacy_state, new_state, outcome, detail_json, migrated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(entity_kind, legacy_id) DO UPDATE SET
	target_table = excluded.target_table,
	target_id = excluded.target_id,
	legacy_state = excluded.legacy_state,
	new_state = excluded.new_state,
	outcome = excluded.outcome,
	detail_json = excluded.detail_json,
	migrated_at = excluded.migrated_at
WHERE target_table IS NOT excluded.target_table
	OR target_id IS NOT excluded.target_id
	OR legacy_state IS NOT excluded.legacy_state
	OR new_state IS NOT excluded.new_state
	OR outcome IS NOT excluded.outcome
	OR detail_json IS NOT excluded.detail_json`,
		a.EntityKind, a.LegacyID, a.TargetTable, a.TargetID, a.LegacyState,
		a.NewState, a.Outcome, string(rawDetail), now.UTC().Format(time.RFC3339Nano))
	return err
}

func legacyMigrationGaps(ctx context.Context, db *sql.DB, report LegacyMigrationDrillReport) []string {
	var gaps []string
	if !legacyTableExists(ctx, db, "runflows") {
		gaps = append(gaps, "G02 投影范围：副本已按 (runflow_id, graph_node_id) 生成唯一 runflow_nodes，旧 attempt 保留在历史字段与原表；runflows 主表及旧表清理未在授权内执行。")
	}
	if report.MultiAttemptNodeGroups > 0 {
		gaps = append(gaps, fmt.Sprintf("G02 历史保留：%d 组多 attempt 旧 workflow_node_runs 已合并投影，原行未删除。", report.MultiAttemptNodeGroups))
	}
	if report.AmbiguousNodeBindings > 0 {
		gaps = append(gaps, fmt.Sprintf("G02 会话绑定歧义：%d 个节点最新 attempt 的 session 不一致，已停在 pending 并记审计，不自动恢复。", report.AmbiguousNodeBindings))
	}
	if len(report.NodeDiagnostics) > 0 {
		gaps = append(gaps, fmt.Sprintf("G02 节点投影诊断：%d 条节点需要人工核对（queued/waiting_user/unknown/无绑定运行等）。", len(report.NodeDiagnostics)))
	}
	if report.TaskStatusCounts[StatusRunning] > 0 {
		gaps = append(gaps, "G01 离线核对范围：旧 running 任务只按副本中的活动绑定节点映射，未验证真实会话活性。")
	}
	for _, p := range report.Phases {
		if p.Name == legacyMigrationPhaseMessages && p.ManualReview > 0 {
			gaps = append(gaps, fmt.Sprintf("G04 待人工核对：%d 条旧消息投递状态不确定，未自动入队。", p.ManualReview))
		}
		if p.Name == legacyMigrationPhaseMessages && p.Rejected > p.ManualReview {
			gaps = append(gaps, fmt.Sprintf("G04 已拒绝：%d 条旧消息目标或幂等键无法确认，仅记审计未入队。", p.Rejected-p.ManualReview))
		}
		if p.Name == legacyMigrationPhaseTask && p.ManualReview > 0 {
			gaps = append(gaps, fmt.Sprintf("G01 旧任务状态待人工核对：%d 个任务（success 节点不一致或未知状态）仅保留/落 pending 并记审计，不自动重启。", p.ManualReview))
		}
		if p.Name == legacyMigrationPhaseQuestions && p.Rejected > 0 {
			gaps = append(gaps, fmt.Sprintf("旧未决提问已拒绝：%d 条因载荷无效或缺失归属未落入 pending_asks，仅记审计。", p.Rejected))
		}
		if p.Name == legacyMigrationPhaseQuestions && p.ManualReview > 0 {
			gaps = append(gaps, fmt.Sprintf("旧未决提问来源回退：%d 条节点问题缺 node_run/session/tool_call，已降级到 session/router 来源并记诊断。", p.ManualReview))
		}
	}
	if report.ApprovalCounts.Unlanded > 0 {
		gaps = append(gaps, fmt.Sprintf("G05 待人工核对：%d 条未决旧审批缺少迁移所需字段，未落入 pending_asks。", report.ApprovalCounts.Unlanded))
	}
	if report.ApprovalCounts.Unsupported > 0 {
		gaps = append(gaps, fmt.Sprintf("G06 明确不可执行：%d 条未决旧审批的 action_kind 无现代执行器，落在 invalidated pending_asks。", report.ApprovalCounts.Unsupported))
	}
	if report.WorkflowCounts.Unmapped > 0 {
		gaps = append(gaps, fmt.Sprintf("工作流迁移缺根映射：%d 条项目定义引用本地未登记根，已按 source_only 保留供人工核对。", report.WorkflowCounts.Unmapped))
	}
	if report.WorkflowCounts.Ambiguous > 0 {
		gaps = append(gaps, fmt.Sprintf("工作流迁移歧义：%d 条定义在多个根/草稿版本间无法唯一归属，未迁移。", report.WorkflowCounts.Ambiguous))
	}
	if report.WorkflowCounts.ProjectCopies > 0 {
		gaps = append(gaps, fmt.Sprintf("工作流迁移同名冲突：%d 条内容不同的同项目定义已生成稳定副本身份。", report.WorkflowCounts.ProjectCopies))
	}
	gaps = append(gaps,
		"旧 workflow_runs/workflow_node_runs/continue_requests/outbox_items/task_activities 等表保留未删，破坏性切换不在授权内。",
		"演练 runner 为独立文件，未接入 TaskStore/Service 启动路径，也未改动共享审批/消息投递路径。",
	)
	return gaps
}

func legacyClearHarnessBeforeDrop(ctx context.Context, db *sql.DB) (int, error) {
	cleared := 0
	for _, target := range []struct{ table, column string }{
		{"workflow_node_runs", "harness"},
		{"router_events", "harness"},
	} {
		exists := legacyTableExists(ctx, db, target.table)
		if !exists {
			continue
		}
		has, err := legacyTableHasColumn(ctx, db, target.table, target.column)
		if err != nil || !has {
			if err != nil {
				return cleared, err
			}
			continue
		}
		var count int
		queryCount := fmt.Sprintf(`SELECT COUNT(*) FROM %q WHERE %q <> ''`, target.table, target.column)
		if err := db.QueryRowContext(ctx, queryCount).Scan(&count); err != nil {
			return cleared, err
		}
		if count == 0 {
			continue
		}
		// 完整备份已在副本旁边生成；先清空副本里的旧值，避免共享迁移逻辑把备份写到配置目录。
		queryClear := fmt.Sprintf(`UPDATE %q SET %q = '' WHERE %q <> ''`, target.table, target.column, target.column)
		if _, err := db.ExecContext(ctx, queryClear); err != nil {
			return cleared, err
		}
		cleared += count
	}
	return cleared, nil
}

const legacyDrillSourceMarkerFile = "legacy-migration-drill.source.json"

type legacyDrillSourceMarker struct {
	TaskSourcePath       string `json:"task_source_path"`
	TaskSourceSHA256     string `json:"task_source_sha256"`
	ApprovalSourcePath   string `json:"approval_source_path,omitempty"`
	ApprovalSourceSHA256 string `json:"approval_source_sha256,omitempty"`
	WorkflowSourcePath   string `json:"workflow_source_path,omitempty"`
	WorkflowSourceSHA256 string `json:"workflow_source_sha256,omitempty"`
}

func legacyDrillPathVariants(path string) []string {
	return []string{path, path + "-wal", path + "-shm", path + "-journal"}
}

func legacyDrillRejectQueryPath(label, path string) error {
	if strings.Contains(path, "?") {
		return fmt.Errorf("legacy migration drill: %s path %q must not contain '?'", label, path)
	}
	return nil
}

func legacyReadOnlySQLiteDSN(path string) (string, error) {
	if err := legacyDrillRejectQueryPath("SQLite", path); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: "mode=ro"}
	return u.String(), nil
}

func legacyOpenSQLiteReadOnly(path string) (*sql.DB, error) {
	dsn, err := legacyReadOnlySQLiteDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

type legacyDrillCopyInode struct {
	path string
	info os.FileInfo
}

func legacyRejectLinkedDrillCopies(source, backup, work string) error {
	sourceInfo, err := os.Stat(source)
	if err != nil {
		return err
	}
	check := func(target string, backupRefs []legacyDrillCopyInode) (os.FileInfo, error) {
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("legacy migration drill: existing copy %s is a symlink", target)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("legacy migration drill: existing copy %s is not a regular file", target)
		}
		if os.SameFile(info, sourceInfo) {
			return nil, fmt.Errorf("legacy migration drill: existing copy %s is hard-linked to source %s", target, source)
		}
		for _, ref := range backupRefs {
			if os.SameFile(info, ref.info) {
				return nil, fmt.Errorf("legacy migration drill: existing copy %s is hard-linked to backup %s", target, ref.path)
			}
		}
		return info, nil
	}
	var backupInfos []legacyDrillCopyInode
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		target := backup + suffix
		info, err := check(target, backupInfos)
		if err != nil {
			return err
		}
		if info != nil {
			backupInfos = append(backupInfos, legacyDrillCopyInode{path: target, info: info})
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := check(work+suffix, backupInfos); err != nil {
			return err
		}
	}
	return nil
}

func legacyPrepareDrillWorkDir(workDir string, want legacyDrillSourceMarker) error {
	markerPath := filepath.Join(workDir, legacyDrillSourceMarkerFile)
	info, err := os.Lstat(markerPath)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("legacy migration drill: work dir marker %s is not a regular file", markerPath)
		}
		raw, readErr := os.ReadFile(markerPath)
		if readErr != nil {
			return readErr
		}
		var got legacyDrillSourceMarker
		if jsonErr := json.Unmarshal(raw, &got); jsonErr != nil {
			return fmt.Errorf("legacy migration drill: invalid source marker %s: %w", markerPath, jsonErr)
		}
		if got != want {
			return fmt.Errorf("legacy migration drill: work dir %s belongs to different source (marker=%+v want=%+v)", workDir, got, want)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, artifact := range []string{
		"mindfs-tasks.backup.db", "mindfs-tasks.migrated.db",
		"action-approvals.backup.db", "action-approvals.migrated.db",
		legacyWorkflowLibraryBackupName, legacyWorkflowLibraryWorkName, legacyWorkflowManifestName,
	} {
		for _, candidate := range legacyDrillPathVariants(filepath.Join(workDir, artifact)) {
			if _, statErr := os.Lstat(candidate); statErr == nil {
				return fmt.Errorf("legacy migration drill: work dir %s has existing artifact %s without a source marker", workDir, candidate)
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return statErr
			}
		}
	}
	raw, err := json.Marshal(want)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(markerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("legacy migration drill: write source marker %s: %w", markerPath, err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func legacyEnsureDrillCopy(ctx context.Context, source, backup, work string) error {
	if err := legacyRejectLinkedDrillCopies(source, backup, work); err != nil {
		return err
	}
	_, workErr := os.Lstat(work)
	workMissing := errors.Is(workErr, os.ErrNotExist)
	if workErr != nil && !workMissing {
		return workErr
	}
	_, backupErr := os.Lstat(backup)
	backupMissing := errors.Is(backupErr, os.ErrNotExist)
	if backupErr != nil && !backupMissing {
		return backupErr
	}
	if workMissing {
		if backupMissing {
			if err := legacyCopySQLiteSnapshot(ctx, source, backup); err != nil {
				return err
			}
		}
		return legacyCopySQLiteSnapshot(ctx, backup, work)
	}
	if backupMissing {
		return legacyCopySQLiteSnapshot(ctx, source, backup)
	}
	return nil
}

func legacyCopySQLiteSnapshot(ctx context.Context, source, dest string) error {
	if err := legacyDrillRejectQueryPath("SQLite", source); err != nil {
		return err
	}
	if err := legacyDrillRejectQueryPath("SQLite", dest); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		target := dest + suffix
		info, err := os.Lstat(target)
		if err == nil {
			return fmt.Errorf("legacy migration drill: refusing to overwrite existing destination %s (%s)", target, info.Mode())
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	db, err := legacyOpenSQLiteReadOnly(source)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("copy sqlite snapshot %s -> %s: %w", source, dest, err)
	}
	return nil
}

func legacyMigrationTableCounts(ctx context.Context, db *sql.DB) (map[string]int64, error) {
	out := map[string]int64{}
	for _, table := range []string{
		"tasks", "task_activities", "continue_requests", "outbox_items",
		"workflow_runs", "workflow_node_runs", "runflow_nodes", "message_queue", "pending_asks",
		"router_sessions", "legacy_migration_map",
	} {
		if !legacyTableExists(ctx, db, table) {
			out[table] = 0
			continue
		}
		var n int64
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %q`, table)).Scan(&n); err != nil {
			return nil, err
		}
		out[table] = n
	}
	return out, nil
}

func legacyTaskStatusCounts(ctx context.Context, db *sql.DB) (map[string]int64, error) {
	out := map[string]int64{}
	rows, err := db.QueryContext(ctx, `SELECT status, COUNT(*) FROM tasks GROUP BY status ORDER BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

func legacyAppliedSchemaSteps(ctx context.Context, db *sql.DB) ([]string, error) {
	if !legacyTableExists(ctx, db, "schema_migrations") {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM schema_migrations ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func legacyTableExists(ctx context.Context, db *sql.DB, table string) bool {
	var name string
	err := db.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1`, table).Scan(&name)
	return err == nil
}

func legacyTableHasColumn(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%q)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid, notNull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func legacyDrillRequireSourceOutsideWorkDir(source, workDir string) error {
	rel, err := filepath.Rel(workDir, source)
	if err != nil {
		return err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
		return fmt.Errorf("legacy migration drill: source %s must be outside work dir %s", source, workDir)
	}
	return nil
}

func legacyDrillRequireRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("legacy migration drill: source %s is not a regular file", path)
	}
	return nil
}

func legacyFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
