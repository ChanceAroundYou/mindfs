package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func lcTemplateSyncLegacyLibraryFixture(now time.Time) workflowFile {
	graph := func(rootID, prompt string) WorkflowDefinition {
		return WorkflowDefinition{
			Nodes:  []WorkflowNode{{ID: "step", Name: "step", Kind: NodeKindAgent, Params: map[string]any{"prompt": prompt}}},
			RootID: rootID,
		}
	}
	ts := now.UTC()
	lib := workflowFile{
		SchemaVersion: 0,
		Workflows:     map[string]*Workflow{},
		Drafts:        map[string]*WorkflowDraft{},
		Versions:      map[string]*WorkflowVersion{},
		Meta:          map[string]*WorkflowMeta{},
	}
	put := func(id, rootID, prompt string, versions int) {
		for seq := 1; seq <= versions; seq++ {
			name := id + ":v" + strconv.Itoa(seq)
			lib.Versions[name] = &WorkflowVersion{
				Version: name, WorkflowID: id, Revision: "r1",
				Graph: graph(rootID, prompt), Author: "legacy", PublishedBy: "legacy", PublishedAt: ts,
			}
		}
		lib.Meta[id] = &WorkflowMeta{ID: id, Name: "名称-" + id, AutoSelectEnabled: true}
	}
	put("wf-global", "", "global prompt", 1)
	put("wf-proj", "root-a", "project prompt", 2)
	put("wf-ghost", "root-zz", "unmapped prompt", 1)
	put("wf-dup1", "root-a", "same prompt", 1)
	put("wf-dup2", "root-a", "same prompt", 1)
	put("wf-div1", "root-a", "usable prompt", 1)
	put("wf-div2", "root-a", "divergent prompt", 0)
	lib.Meta["wf-div1"].Name = "构建"
	lib.Meta["wf-div2"].Name = "构建"
	lib.Drafts["wf-div2"] = &WorkflowDraft{
		WorkflowID: "wf-div2", Revision: "r1", Graph: graph("root-a", "divergent prompt"),
		Author: "legacy", UpdatedAt: ts,
	}
	lib.Drafts["wf-amb"] = &WorkflowDraft{
		WorkflowID: "wf-amb", Revision: "r1", Graph: graph("root-a", "ambiguous prompt"),
		Author: "legacy", UpdatedAt: ts,
	}
	lib.Versions["wf-amb:v1"] = &WorkflowVersion{
		Version: "wf-amb:v1", WorkflowID: "wf-amb", Revision: "r2",
		Graph: graph("root-b", "ambiguous prompt"), Author: "legacy", PublishedBy: "legacy", PublishedAt: ts,
	}
	lib.Meta["wf-amb"] = &WorkflowMeta{ID: "wf-amb", Name: "歧义", AutoSelectEnabled: true}
	return lib
}

func lcTemplateSyncWriteLibrary(t *testing.T, dir string, lib workflowFile) string {
	t.Helper()
	path := filepath.Join(dir, "legacy-workflows.json")
	raw, err := json.MarshalIndent(lib, "", "  ")
	if err != nil {
		t.Fatalf("marshal library: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write library: %v", err)
	}
	return path
}

func lcTemplateSyncDirBytes(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out[rel] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatalf("walk work dir: %v", err)
	}
	return out
}

func lcTemplateSyncTotalBytes(files map[string]int64) int64 {
	var total int64
	for _, n := range files {
		total += n
	}
	return total
}

func lcTemplateSyncDiffBytes(before, after map[string]int64) string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		if before[name] != after[name] {
			parts = append(parts, name+": "+strconv.FormatInt(before[name], 10)+"->"+strconv.FormatInt(after[name], 10))
		}
	}
	return strings.Join(parts, "; ")
}

func lcTemplateSyncMigrationOptions(fx legacyDrillFixture, library, workDir string, now time.Time) LegacyMigrationDrillOptions {
	return LegacyMigrationDrillOptions{
		HistoricalTaskDBPath:          fx.TaskDBPath,
		HistoricalApprovalDBPath:      fx.ApprovalDBPath,
		HistoricalWorkflowLibraryPath: library,
		WorkDir:                       workDir,
		Now:                           now,
	}
}

func lcTemplateSyncAvailableIDs(t *testing.T, store *WorkflowStore, rootID string, idx WorkflowProjectIndex) []string {
	t.Helper()
	metas, err := store.ListAvailableForProject(context.Background(), rootID, idx)
	if err != nil {
		t.Fatalf("ListAvailableForProject(%q): %v", rootID, err)
	}
	out := make([]string, 0, len(metas))
	for _, meta := range metas {
		out = append(out, meta.ID)
	}
	return out
}

func lcTemplateSyncContains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestLCTemplateSyncMigrationDrill(t *testing.T) {
	fixtureNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	firstNow := time.Date(2026, 12, 20, 12, 0, 0, 100_000_000, time.UTC)
	secondNow := time.Date(2026, 12, 20, 12, 0, 0, 123_456_789, time.UTC)
	fx := buildLegacyMigrationFixture(t, fixtureNow)
	fixtureRoot := filepath.Dir(fx.TaskDBPath)
	library := lcTemplateSyncWriteLibrary(t, fixtureRoot, lcTemplateSyncLegacyLibraryFixture(fixtureNow))
	sourceSHA, err := legacyFileSHA256(library)
	if err != nil {
		t.Fatalf("source sha: %v", err)
	}
	workDir := filepath.Join(fixtureRoot, "workflow-migration-work")
	opts := lcTemplateSyncMigrationOptions(fx, library, workDir, firstNow)
	report, err := RunLegacyMigrationDrill(context.Background(), opts)
	if err != nil {
		t.Fatalf("drill: %v", err)
	}
	if !report.SourceUnchanged || report.WorkflowSourceSHA256Before != sourceSHA || report.WorkflowSourceSHA256After != sourceSHA {
		t.Fatalf("source library changed: before=%q after=%q unchanged=%v",
			report.WorkflowSourceSHA256Before, report.WorkflowSourceSHA256After, report.SourceUnchanged)
	}
	counts := report.WorkflowCounts
	if counts.Total != 8 || counts.Migrated != 5 || counts.Merged != 1 || counts.ProjectCopies != 1 ||
		counts.Unmapped != 1 || counts.Ambiguous != 1 || counts.Rejected != 1 || counts.VersionsKept != 6 {
		t.Fatalf("counts = %+v, want total=8 migrated=5 merged=1 copies=1 unmapped=1 ambiguous=1 rejected=1 versions=6", counts)
	}
	if report.WorkflowLibraryWorkPath != filepath.Join(workDir, legacyWorkflowLibraryWorkName) ||
		report.WorkflowLibraryBackupPath != filepath.Join(workDir, legacyWorkflowLibraryBackupName) {
		t.Fatalf("unexpected workflow paths: %+v", report)
	}
	if report.WorkflowManifestPath == "" || len(report.WorkflowManifest) != 8 {
		t.Fatalf("manifest = %q entries=%d, want 8 source->target entries", report.WorkflowManifestPath, len(report.WorkflowManifest))
	}
	manifestBySource := map[string]LegacyWorkflowManifestEntry{}
	for _, entry := range report.WorkflowManifest {
		if _, dup := manifestBySource[entry.SourceID]; dup {
			t.Fatalf("duplicate manifest entry for %s", entry.SourceID)
		}
		manifestBySource[entry.SourceID] = entry
	}
	if got := manifestBySource["wf-proj"]; got.Outcome != legacyWorkflowOutcomeMigrated || got.TargetID != "wf-proj" || got.ContentDigest == "" {
		t.Fatalf("wf-proj manifest = %+v", got)
	}
	if got := manifestBySource["wf-dup2"]; got.Outcome != legacyWorkflowOutcomeMerged || got.TargetID != "wf-dup1" {
		t.Fatalf("wf-dup2 should merge by content into wf-dup1: %+v", got)
	}
	if got := manifestBySource["wf-div2"]; got.Outcome != legacyWorkflowOutcomeCopy || !strings.HasPrefix(got.TargetID, "wf-div2-") {
		t.Fatalf("wf-div2 divergent copy manifest = %+v", got)
	}
	if got := manifestBySource["wf-ghost"]; got.Outcome != legacyWorkflowOutcomeSourceOnly || got.TargetID != "wf-ghost" {
		t.Fatalf("wf-ghost manifest = %+v, want source_only", got)
	}
	if got := manifestBySource["wf-amb"]; got.Outcome != legacyWorkflowOutcomeRejected || got.TargetID != "" {
		t.Fatalf("wf-amb manifest = %+v, want rejected", got)
	}

	// 历史运行快照原样保留，行数与代表图内容都不变。
	sourceDB := openLegacyMigrationTestDB(t, fx.TaskDBPath)
	defer sourceDB.Close()
	wantRuns := legacyMigrationTestCount(t, sourceDB, "SELECT COUNT(*) FROM workflow_runs")
	workDB := openLegacyMigrationTestDB(t, report.TaskWorkPath)
	defer workDB.Close()
	if gotRuns := legacyMigrationTestCount(t, workDB, "SELECT COUNT(*) FROM workflow_runs"); gotRuns != wantRuns || gotRuns == 0 {
		t.Fatalf("workflow_runs = %d, want %d legacy run snapshots", gotRuns, wantRuns)
	}
	if wantGraph := legacyMigrationTestString(t, sourceDB, `SELECT graph_json FROM workflow_runs WHERE id='run-legacy-1'`); wantGraph != legacyMigrationTestString(t, workDB, `SELECT graph_json FROM workflow_runs WHERE id='run-legacy-1'`) {
		t.Fatal("legacy workflow_runs graph snapshot changed")
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM legacy_migration_map WHERE entity_kind='workflow_definition'`); got != 8 {
		t.Fatalf("workflow_definition audit rows = %d, want 8", got)
	}

	ctx := context.Background()
	migrated := NewWorkflowStoreFile(filepath.Dir(report.WorkflowLibraryWorkPath), legacyWorkflowLibraryWorkName)
	version, err := migrated.GetWorkflow(ctx, "wf-proj")
	if err != nil {
		t.Fatalf("migrated wf-proj: %v", err)
	}
	if version.Graph.RootID != "root-a" {
		t.Fatalf("wf-proj root = %q, want root-a", version.Graph.RootID)
	}
	history := lcTemplateSyncVersions(t, migrated, "wf-proj")
	if len(history) != 2 {
		t.Fatalf("wf-proj history = %d, want 2", len(history))
	}
	meta, err := migrated.GetMeta(ctx, "wf-proj")
	if err != nil || meta.Scope != WorkflowScopeProject {
		t.Fatalf("wf-proj scope = %+v err=%v, want project", meta, err)
	}

	index := WorkflowProjectIndex{LocalRoots: map[string]string{"root-a": "/srv/root-a"}}
	gotA := lcTemplateSyncAvailableIDs(t, migrated, "root-a", index)
	for _, want := range []string{"wf-global", "wf-proj", "wf-dup1", "wf-div1"} {
		if !lcTemplateSyncContains(gotA, want) {
			t.Fatalf("project root-a is missing %s: %v", want, gotA)
		}
	}
	if lcTemplateSyncContains(gotA, "wf-dup2") || lcTemplateSyncContains(gotA, "wf-amb") || lcTemplateSyncContains(gotA, "wf-ghost") {
		t.Fatalf("project root-a sees merged/rejected/unmapped entries: %v", gotA)
	}
	copyID := manifestBySource["wf-div2"].TargetID
	if !lcTemplateSyncContains(gotA, copyID) {
		t.Fatalf("project copy %s not visible in root-a: %v", copyID, gotA)
	}
	if gotZZ := lcTemplateSyncAvailableIDs(t, migrated, "root-zz", index); len(gotZZ) != 1 || gotZZ[0] != "wf-global" {
		t.Fatalf("project root-zz sees %v, want only global", gotZZ)
	}
	if _, err := migrated.GetWorkflow(ctx, "wf-dup2"); err == nil {
		t.Fatal("wf-dup2 should be merged into wf-dup1, not written separately")
	}
	if _, err := migrated.GetWorkflow(ctx, "wf-amb"); err == nil {
		t.Fatal("ambiguous wf-amb must not propagate")
	}
	kept, err := migrated.GetWorkflow(ctx, "wf-div1")
	if err != nil {
		t.Fatalf("wf-div1: %v", err)
	}
	if kept.Graph.Nodes[0].Params["prompt"] != "usable prompt" {
		t.Fatalf("wf-div1 content overwritten: %v", kept.Graph.Nodes[0].Params["prompt"])
	}
	copyDraft, err := migrated.GetDraft(ctx, copyID)
	if err != nil {
		t.Fatalf("project copy %s draft: %v", copyID, err)
	}
	if copyDraft.Graph.Nodes[0].Params["prompt"] != "divergent prompt" || copyDraft.Graph.RootID != "root-a" {
		t.Fatalf("project copy draft mismatch: %+v", copyDraft.Graph)
	}
	legacyMigrationTestGapContains(t, report, "缺根映射")
	legacyMigrationTestGapContains(t, report, "歧义")
	legacyMigrationTestGapContains(t, report, "副本")

	// 重复迁移：同输入、不同时间戳精度，不得新增副本或涨字节。
	filesBefore := lcTemplateSyncDirBytes(t, workDir)
	libraryBefore, err := os.ReadFile(report.WorkflowLibraryWorkPath)
	if err != nil {
		t.Fatalf("read migrated library: %v", err)
	}
	manifestBefore, err := os.ReadFile(report.WorkflowManifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	rerun, err := RunLegacyMigrationDrill(context.Background(), lcTemplateSyncMigrationOptions(fx, library, workDir, secondNow))
	if err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if rerun.WorkflowCounts != counts {
		t.Fatalf("rerun counts = %+v, want %+v", rerun.WorkflowCounts, counts)
	}
	filesAfter := lcTemplateSyncDirBytes(t, workDir)
	if lcTemplateSyncTotalBytes(filesAfter) != lcTemplateSyncTotalBytes(filesBefore) {
		t.Fatalf("rerun changed work directory bytes: %s", lcTemplateSyncDiffBytes(filesBefore, filesAfter))
	}
	libraryAfter, err := os.ReadFile(report.WorkflowLibraryWorkPath)
	if err != nil {
		t.Fatalf("read rerun library: %v", err)
	}
	if string(libraryAfter) != string(libraryBefore) {
		t.Fatalf("rerun rewrote workflow library bytes (%d -> %d)", len(libraryBefore), len(libraryAfter))
	}
	manifestAfter, err := os.ReadFile(report.WorkflowManifestPath)
	if err != nil {
		t.Fatalf("read rerun manifest: %v", err)
	}
	if string(manifestAfter) != string(manifestBefore) {
		t.Fatalf("rerun rewrote manifest bytes (%d -> %d)", len(manifestBefore), len(manifestAfter))
	}
	if len(lcTemplateSyncVersions(t, migrated, "wf-proj")) != 2 {
		t.Fatal("rerun duplicated historical versions")
	}
	if _, err := legacyFileSHA256(library); err != nil {
		t.Fatalf("source library unreadable: %v", err)
	}
	if got, _ := legacyFileSHA256(library); got != sourceSHA {
		t.Fatal("source library modified by rerun")
	}

	// 断点续迁：在 workflow 阶段之前中断，续跑结果一致且源不变。
	resumeDir := filepath.Join(fixtureRoot, "workflow-migration-resume")
	interrupt := errors.New("simulated workflow migration stop")
	resumeOpts := lcTemplateSyncMigrationOptions(fx, library, resumeDir, firstNow)
	resumeOpts.AfterPhase = func(phase string) error {
		if phase == legacyMigrationPhaseApprovals {
			return interrupt
		}
		return nil
	}
	if _, err := RunLegacyMigrationDrill(context.Background(), resumeOpts); err == nil {
		t.Fatal("interrupted drill should surface interruption")
	}
	continued, err := RunLegacyMigrationDrill(context.Background(), lcTemplateSyncMigrationOptions(fx, library, resumeDir, secondNow))
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if continued.WorkflowCounts != counts || !continued.SourceUnchanged {
		t.Fatalf("resumed counts = %+v unchanged=%v, want %+v and unchanged", continued.WorkflowCounts, continued.SourceUnchanged, counts)
	}
}
