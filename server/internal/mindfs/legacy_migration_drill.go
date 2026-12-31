package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 本文件是 S2/S12 旧库副本迁移演练的独立 runner。它只操作显式传入的副本路径，
// 不读取配置目录、不接入生产启动流程，也不修改共享的审批/消息投递路径。

const (
	legacyMigrationPhaseCopy                = "copy"
	legacyMigrationPhaseSchema              = "schema"
	legacyMigrationPhaseMap                 = "legacy_map"
	legacyMigrationPhaseTask                = "task_status"
	legacyMigrationPhaseNodes               = "nodes"
	legacyMigrationPhaseMessages            = "messages"
	legacyMigrationPhaseQuestions           = "questions"
	legacyMigrationPhaseApprovals           = "approvals"
	legacyMigrationPhaseWorkflowDefinitions = "workflow_definitions"
	legacyMigrationPhaseVerify              = "verify"
)

const legacyMigrationMapDDL = `
CREATE TABLE IF NOT EXISTS legacy_migration_map (
	entity_kind  TEXT NOT NULL,
	legacy_id    TEXT NOT NULL,
	target_table TEXT NOT NULL,
	target_id    TEXT NOT NULL DEFAULT '',
	legacy_state TEXT NOT NULL DEFAULT '',
	new_state    TEXT NOT NULL DEFAULT '',
	outcome      TEXT NOT NULL,
	detail_json  TEXT NOT NULL DEFAULT '{}',
	migrated_at  TEXT NOT NULL,
	PRIMARY KEY (entity_kind, legacy_id)
);
CREATE INDEX IF NOT EXISTS idx_legacy_migration_map_target
	ON legacy_migration_map(target_table, target_id);
`

type LegacyMigrationDrillOptions struct {
	HistoricalTaskDBPath          string
	HistoricalApprovalDBPath      string
	HistoricalWorkflowLibraryPath string
	WorkDir                       string
	Now                           time.Time
	// AfterPhase 供故障回放测试在阶段边界模拟中断；迁移自身不依赖它。
	AfterPhase func(phase string) error
}

type LegacyMigrationPhaseReport struct {
	Name         string `json:"name"`
	Migrated     int    `json:"migrated"`
	Skipped      int    `json:"skipped"`
	Rejected     int    `json:"rejected"`
	ManualReview int    `json:"manual_review,omitempty"`
	Note         string `json:"note,omitempty"`
}

type LegacyApprovalMigrationCounts struct {
	Total        int `json:"total"`
	Pending      int `json:"pending"`
	OpenPending  int `json:"open_pending"`
	Invalidated  int `json:"invalidated"`
	Expired      int `json:"expired"`
	Unsupported  int `json:"unsupported"`
	EndedSkipped int `json:"ended_skipped"`
	Unlanded     int `json:"unlanded"`
}

type LegacyMigrationDrillReport struct {
	TaskSourcePath             string                        `json:"task_source_path"`
	TaskWorkPath               string                        `json:"task_work_path"`
	TaskBackupPath             string                        `json:"task_backup_path"`
	TaskSourceSHA256Before     string                        `json:"task_source_sha256_before"`
	TaskSourceSHA256After      string                        `json:"task_source_sha256_after"`
	ApprovalSourcePath         string                        `json:"approval_source_path,omitempty"`
	ApprovalWorkPath           string                        `json:"approval_work_path,omitempty"`
	ApprovalBackupPath         string                        `json:"approval_backup_path,omitempty"`
	ApprovalSourceSHA256Before string                        `json:"approval_source_sha256_before,omitempty"`
	ApprovalSourceSHA256After  string                        `json:"approval_source_sha256_after,omitempty"`
	WorkflowLibrarySourcePath  string                        `json:"workflow_library_source_path,omitempty"`
	WorkflowLibraryWorkPath    string                        `json:"workflow_library_work_path,omitempty"`
	WorkflowLibraryBackupPath  string                        `json:"workflow_library_backup_path,omitempty"`
	WorkflowSourceSHA256Before string                        `json:"workflow_source_sha256_before,omitempty"`
	WorkflowSourceSHA256After  string                        `json:"workflow_source_sha256_after,omitempty"`
	SourceUnchanged            bool                          `json:"source_unchanged"`
	SchemaSteps                []string                      `json:"schema_steps"`
	Phases                     []LegacyMigrationPhaseReport  `json:"phases"`
	BeforeCounts               map[string]int64              `json:"before_counts"`
	AfterCounts                map[string]int64              `json:"after_counts"`
	TaskStatusCounts           map[string]int64              `json:"task_status_counts"`
	MultiAttemptNodeGroups     int                           `json:"multi_attempt_node_groups"`
	ProjectedNodeCount         int                           `json:"projected_node_count"`
	AmbiguousNodeBindings      int                           `json:"ambiguous_node_bindings"`
	NodeDiagnostics            []string                      `json:"node_diagnostics,omitempty"`
	QuestionCounts             LegacyQuestionMigrationCounts `json:"question_counts"`
	ApprovalCounts             LegacyApprovalMigrationCounts `json:"approval_counts"`
	WorkflowCounts             LegacyWorkflowMigrationCounts `json:"workflow_counts"`
	WorkflowManifestPath       string                        `json:"workflow_manifest_path,omitempty"`
	WorkflowManifest           []LegacyWorkflowManifestEntry `json:"workflow_manifest,omitempty"`
	Gaps                       []string                      `json:"gaps,omitempty"`
}

type legacyMigrationAudit struct {
	EntityKind  string
	LegacyID    string
	TargetTable string
	TargetID    string
	LegacyState string
	NewState    string
	Outcome     string
	Detail      map[string]any
}

type legacyMigrationExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func RunLegacyMigrationDrill(ctx context.Context, opts LegacyMigrationDrillOptions) (LegacyMigrationDrillReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var report LegacyMigrationDrillReport
	now := opts.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(opts.HistoricalTaskDBPath) == "" {
		return report, errors.New("legacy migration drill: historical task DB path required")
	}
	if strings.TrimSpace(opts.WorkDir) == "" {
		return report, errors.New("legacy migration drill: work dir required")
	}
	workDir, err := filepath.Abs(opts.WorkDir)
	if err != nil {
		return report, err
	}
	if err := legacyDrillRejectQueryPath("work dir", workDir); err != nil {
		return report, err
	}
	taskSource, err := filepath.Abs(opts.HistoricalTaskDBPath)
	if err != nil {
		return report, err
	}
	if err := legacyDrillRejectQueryPath("historical task DB", taskSource); err != nil {
		return report, err
	}
	if err := legacyDrillRequireSourceOutsideWorkDir(taskSource, workDir); err != nil {
		return report, err
	}
	if err := legacyDrillRequireRegularFile(taskSource); err != nil {
		return report, err
	}
	report.TaskSourcePath = taskSource
	report.TaskWorkPath = filepath.Join(workDir, "mindfs-tasks.migrated.db")
	report.TaskBackupPath = filepath.Join(workDir, "mindfs-tasks.backup.db")

	var approvalSource string
	if strings.TrimSpace(opts.HistoricalApprovalDBPath) != "" {
		approvalSource, err = filepath.Abs(opts.HistoricalApprovalDBPath)
		if err != nil {
			return report, err
		}
		if err := legacyDrillRejectQueryPath("historical approval DB", approvalSource); err != nil {
			return report, err
		}
		if err := legacyDrillRequireSourceOutsideWorkDir(approvalSource, workDir); err != nil {
			return report, err
		}
		if err := legacyDrillRequireRegularFile(approvalSource); err != nil {
			return report, err
		}
		report.ApprovalSourcePath = approvalSource
		report.ApprovalWorkPath = filepath.Join(workDir, "action-approvals.migrated.db")
		report.ApprovalBackupPath = filepath.Join(workDir, "action-approvals.backup.db")
	}

	var workflowSource string
	if strings.TrimSpace(opts.HistoricalWorkflowLibraryPath) != "" {
		workflowSource, err = filepath.Abs(opts.HistoricalWorkflowLibraryPath)
		if err != nil {
			return report, err
		}
		if err := legacyDrillRejectQueryPath("historical workflow library", workflowSource); err != nil {
			return report, err
		}
		if err := legacyDrillRequireSourceOutsideWorkDir(workflowSource, workDir); err != nil {
			return report, err
		}
		if err := legacyDrillRequireRegularFile(workflowSource); err != nil {
			return report, err
		}
		report.WorkflowLibrarySourcePath = workflowSource
		report.WorkflowLibraryWorkPath = filepath.Join(workDir, legacyWorkflowLibraryWorkName)
		report.WorkflowLibraryBackupPath = filepath.Join(workDir, legacyWorkflowLibraryBackupName)
		report.WorkflowManifestPath = filepath.Join(workDir, legacyWorkflowManifestName)
	}

	report.TaskSourceSHA256Before, err = legacyFileSHA256(taskSource)
	if err != nil {
		return report, err
	}
	if approvalSource != "" {
		report.ApprovalSourceSHA256Before, err = legacyFileSHA256(approvalSource)
		if err != nil {
			return report, err
		}
	}
	if workflowSource != "" {
		report.WorkflowSourceSHA256Before, err = legacyFileSHA256(workflowSource)
		if err != nil {
			return report, err
		}
	}

	recordPhase := func(p LegacyMigrationPhaseReport) error {
		report.Phases = append(report.Phases, p)
		if opts.AfterPhase == nil {
			return nil
		}
		if err := opts.AfterPhase(p.Name); err != nil {
			return fmt.Errorf("legacy migration interrupted after phase %s: %w", p.Name, err)
		}
		return nil
	}

	if err := legacyRejectLinkedDrillCopies(taskSource, report.TaskBackupPath, report.TaskWorkPath); err != nil {
		return report, err
	}
	if approvalSource != "" {
		if err := legacyRejectLinkedDrillCopies(approvalSource, report.ApprovalBackupPath, report.ApprovalWorkPath); err != nil {
			return report, err
		}
	}
	if workflowSource != "" {
		if err := legacyRejectLinkedDrillCopies(workflowSource, report.WorkflowLibraryBackupPath, report.WorkflowLibraryWorkPath); err != nil {
			return report, err
		}
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return report, err
	}
	marker := legacyDrillSourceMarker{
		TaskSourcePath:       taskSource,
		TaskSourceSHA256:     report.TaskSourceSHA256Before,
		ApprovalSourcePath:   approvalSource,
		ApprovalSourceSHA256: report.ApprovalSourceSHA256Before,
		WorkflowSourcePath:   workflowSource,
		WorkflowSourceSHA256: report.WorkflowSourceSHA256Before,
	}
	if err := legacyPrepareDrillWorkDir(workDir, marker); err != nil {
		return report, err
	}
	if err := legacyEnsureDrillCopy(ctx, taskSource, report.TaskBackupPath, report.TaskWorkPath); err != nil {
		return report, err
	}
	if approvalSource != "" {
		if err := legacyEnsureDrillCopy(ctx, approvalSource, report.ApprovalBackupPath, report.ApprovalWorkPath); err != nil {
			return report, err
		}
	}
	if err := recordPhase(LegacyMigrationPhaseReport{Name: legacyMigrationPhaseCopy, Note: "source copied via VACUUM INTO snapshot with pre-migration backup"}); err != nil {
		return report, err
	}

	db, err := sql.Open("sqlite", taskDBDSN(report.TaskWorkPath))
	if err != nil {
		return report, err
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	report.BeforeCounts, err = legacyMigrationTableCounts(ctx, db)
	if err != nil {
		return report, err
	}

	clearedHarness, err := legacyClearHarnessBeforeDrop(ctx, db)
	if err != nil {
		return report, err
	}
	if err := MigrateTaskSchemaKeepingLegacyTables(db); err != nil {
		return report, err
	}
	if _, err := ConvertStagesToConversation(ctx, db, StageConversionOptions{
		Now:         now,
		SkipLogFile: true,
		Logf:        func(string, ...any) {},
	}); err != nil {
		return report, err
	}
	schemaNote := "schema + stage conversion complete"
	if clearedHarness > 0 {
		schemaNote = fmt.Sprintf("cleared %d non-empty legacy harness values before column drop; pre-migration backup retains originals", clearedHarness)
	}
	if err := recordPhase(LegacyMigrationPhaseReport{Name: legacyMigrationPhaseSchema, Note: schemaNote}); err != nil {
		return report, err
	}

	if _, err := db.ExecContext(ctx, legacyMigrationMapDDL); err != nil {
		return report, err
	}
	if err := recordPhase(LegacyMigrationPhaseReport{Name: legacyMigrationPhaseMap}); err != nil {
		return report, err
	}

	nodeResult, err := legacyProjectUniqueNodes(ctx, db, now)
	if err != nil {
		return report, err
	}
	report.ProjectedNodeCount = nodeResult.ProjectedNodes
	report.MultiAttemptNodeGroups = nodeResult.MultiAttemptGroups
	report.AmbiguousNodeBindings = nodeResult.AmbiguousBindings
	report.NodeDiagnostics = nodeResult.Diagnostics
	if err := recordPhase(nodeResult.Phase); err != nil {
		return report, err
	}

	statusPhase, err := legacyMigrateTaskStatuses(ctx, db, now)
	if err != nil {
		return report, err
	}
	if err := recordPhase(statusPhase); err != nil {
		return report, err
	}

	messagePhase, err := legacyMigrateQueuedMessages(ctx, db, now)
	if err != nil {
		return report, err
	}
	if err := recordPhase(messagePhase); err != nil {
		return report, err
	}

	questionPhase, questionCounts, err := legacyMigratePendingQuestions(ctx, db, now)
	if err != nil {
		return report, err
	}
	report.QuestionCounts = questionCounts
	if err := recordPhase(questionPhase); err != nil {
		return report, err
	}

	approvalPhase, approvalCounts, err := legacyMigratePendingApprovals(ctx, db, report.ApprovalWorkPath, now)
	if err != nil {
		return report, err
	}
	report.ApprovalCounts = approvalCounts
	if err := recordPhase(approvalPhase); err != nil {
		return report, err
	}

	if workflowSource != "" {
		workflowCounts, manifest, migrateErr := legacyMigrateWorkflowLibrary(
			ctx, db, workflowSource, report.WorkflowLibraryWorkPath, report.WorkflowLibraryBackupPath,
			report.WorkflowManifestPath, now)
		if migrateErr != nil {
			return report, migrateErr
		}
		report.WorkflowCounts = workflowCounts
		report.WorkflowManifest = manifest
		if err := recordPhase(LegacyMigrationPhaseReport{
			Name:         legacyMigrationPhaseWorkflowDefinitions,
			Migrated:     workflowCounts.Migrated,
			Skipped:      workflowCounts.Merged,
			Rejected:     workflowCounts.Rejected + workflowCounts.Ambiguous,
			ManualReview: workflowCounts.Unmapped,
			Note: fmt.Sprintf("workflows=%d merged=%d copies=%d versions=%d unmapped=%d ambiguous=%d rejected=%d",
				workflowCounts.Total, workflowCounts.Merged, workflowCounts.ProjectCopies,
				workflowCounts.VersionsKept, workflowCounts.Unmapped, workflowCounts.Ambiguous, workflowCounts.Rejected),
		}); err != nil {
			return report, err
		}
	}

	report.AfterCounts, err = legacyMigrationTableCounts(ctx, db)
	if err != nil {
		return report, err
	}
	report.TaskStatusCounts, err = legacyTaskStatusCounts(ctx, db)
	if err != nil {
		return report, err
	}
	report.SchemaSteps, err = legacyAppliedSchemaSteps(ctx, db)
	if err != nil {
		return report, err
	}
	report.Gaps = legacyMigrationGaps(ctx, db, report)
	if err := recordPhase(LegacyMigrationPhaseReport{
		Name: legacyMigrationPhaseVerify,
		Note: fmt.Sprintf("projected nodes=%d, multi-attempt groups=%d, questions=%d",
			report.ProjectedNodeCount, report.MultiAttemptNodeGroups, report.QuestionCounts.Migrated),
	}); err != nil {
		return report, err
	}

	report.TaskSourceSHA256After, err = legacyFileSHA256(taskSource)
	if err != nil {
		return report, err
	}
	report.SourceUnchanged = report.TaskSourceSHA256Before == report.TaskSourceSHA256After
	if approvalSource != "" {
		report.ApprovalSourceSHA256After, err = legacyFileSHA256(approvalSource)
		if err != nil {
			return report, err
		}
		report.SourceUnchanged = report.SourceUnchanged &&
			report.ApprovalSourceSHA256Before == report.ApprovalSourceSHA256After
	}
	if workflowSource != "" {
		report.WorkflowSourceSHA256After, err = legacyFileSHA256(workflowSource)
		if err != nil {
			return report, err
		}
		report.SourceUnchanged = report.SourceUnchanged &&
			report.WorkflowSourceSHA256Before == report.WorkflowSourceSHA256After
	}
	return report, nil
}
