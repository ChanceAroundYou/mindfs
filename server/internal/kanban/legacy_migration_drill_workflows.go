package kanban

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func legacyClassifyWorkflowRecords(records []*legacyWorkflowRecord, localRoots map[string]bool, counts *LegacyWorkflowMigrationCounts) {
	var leaders []*legacyWorkflowRecord
	byDigest := map[string][]*legacyWorkflowRecord{}
	for _, rec := range records {
		counts.Total++
		if rec.rejectReason != "" {
			rec.outcome = legacyWorkflowOutcomeRejected
			counts.Rejected++
			if rec.rejectReason == "ambiguous_roots" {
				counts.Ambiguous++
			}
			continue
		}
		byDigest[rec.digest] = append(byDigest[rec.digest], rec)
	}
	digests := make([]string, 0, len(byDigest))
	for digest := range byDigest {
		digests = append(digests, digest)
	}
	sort.Strings(digests)
	for _, digest := range digests {
		group := byDigest[digest]
		sort.Slice(group, func(i, j int) bool { return group[i].sourceID < group[j].sourceID })
		leader := group[0]
		leader.targetID = leader.sourceID
		if leader.rootID != "" && !localRoots[leader.rootID] {
			leader.outcome = legacyWorkflowOutcomeSourceOnly
			counts.Unmapped++
		} else {
			leader.outcome = legacyWorkflowOutcomeMigrated
		}
		counts.Migrated++
		leaders = append(leaders, leader)
		for _, merged := range group[1:] {
			merged.outcome = legacyWorkflowOutcomeMerged
			merged.targetID = leader.sourceID
			counts.Merged++
		}
	}
	byName := map[string][]*legacyWorkflowRecord{}
	for _, leader := range leaders {
		key := leader.scope + "\x00" + leader.rootID + "\x00" + leader.name
		byName[key] = append(byName[key], leader)
	}
	for _, group := range byName {
		if len(group) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			if len(group[i].versions) != len(group[j].versions) {
				return len(group[i].versions) > len(group[j].versions)
			}
			return group[i].sourceID < group[j].sourceID
		})
		for _, copyRec := range group[1:] {
			if copyRec.outcome == legacyWorkflowOutcomeSourceOnly {
				counts.Unmapped--
			}
			counts.Migrated--
			copyRec.outcome = legacyWorkflowOutcomeCopy
			copyRec.targetID = copyRec.sourceID + "-c" + copyRec.digest[:8]
			counts.ProjectCopies++
		}
	}
	for _, digest := range digests {
		group := byDigest[digest]
		if len(group) == 0 {
			continue
		}
		leader := group[0]
		for _, merged := range group[1:] {
			merged.targetID = leader.targetID
		}
	}
}

func legacyWriteWorkflowRecord(ctx context.Context, store *WorkflowStore, rec *legacyWorkflowRecord, targetID string, counts *LegacyWorkflowMigrationCounts) error {
	graph, params := legacyRecordUsableContent(rec)
	meta := defaultWorkflowMeta(targetID)
	if rec.meta != nil {
		meta = copyWorkflowMeta(rec.meta)
		meta.ID = targetID
		meta.Name = strings.TrimSpace(rec.meta.Name)
	}
	meta.Name = rec.name
	meta.Scope = rec.scope
	meta.Parameters = cloneWorkflowParameters(params)
	meta = normalizeWorkflowMeta(meta, targetID, rec.name, params)
	if err := store.ApplyMetaForSync(*meta); err != nil {
		return err
	}
	for _, srcVersion := range rec.versions {
		v := srcVersion
		v.WorkflowID = targetID
		seq, err := parseWorkflowVersionSeq(rec.sourceID, srcVersion.Version)
		if err == nil {
			v.Version = fmt.Sprintf("%s:v%d", targetID, seq)
		} else if idx := strings.LastIndex(srcVersion.Version, ":v"); idx >= 0 {
			v.Version = targetID + srcVersion.Version[idx:]
		} else {
			v.Version = fmt.Sprintf("%s:v%d", targetID, len(v.Version))
		}
		v.Graph = cloneGraph(srcVersion.Graph)
		v.Parameters = cloneWorkflowParameters(srcVersion.Parameters)
		if err := store.ApplyVersionForSync(v); err != nil {
			return err
		}
		counts.VersionsKept++
	}
	if rec.draft != nil {
		d := *rec.draft
		d.WorkflowID = targetID
		d.Graph = cloneGraph(rec.draft.Graph)
		d.Parameters = cloneWorkflowParameters(rec.draft.Parameters)
		if err := store.ApplyDraftForSync(d); err != nil {
			return err
		}
	}
	_, err := syncCanonicalWorkflow(ctx, store, targetID, meta.Name, legacyRecordAuthor(rec), graph, params, meta)
	return err
}

func legacyEnsureWorkflowLibraryFiles(source, backup, work string) error {
	if err := legacyRejectLinkedDrillCopies(source, backup, work); err != nil {
		return err
	}
	if _, err := os.Lstat(backup); errors.Is(err, os.ErrNotExist) {
		if err := legacyCopyFileExclusive(source, backup); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := os.Lstat(work); errors.Is(err, os.ErrNotExist) {
		empty := workflowFile{
			SchemaVersion: canonicalWorkflowSchemaVersion,
			Workflows:     map[string]*Workflow{},
			Drafts:        map[string]*WorkflowDraft{},
			Versions:      map[string]*WorkflowVersion{},
			Proposals:     map[string]*WorkflowPublishProposal{},
			Meta:          map[string]*WorkflowMeta{},
			NextSeq:       map[string]int{},
			Deleted:       map[string]*WorkflowTombstone{},
		}
		raw, err := json.MarshalIndent(empty, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(work, raw, 0o644); err != nil {
			return err
		}
		return nil
	} else if err != nil {
		return err
	}
	return nil
}

func legacyCopyFileExclusive(source, dest string) error {
	if err := legacyDrillRejectQueryPath("workflow library", dest); err != nil {
		return err
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func legacyMigrateWorkflowLibrary(ctx context.Context, db *sql.DB, source, workPath, backupPath, manifestPath string, now time.Time) (LegacyWorkflowMigrationCounts, []LegacyWorkflowManifestEntry, error) {
	var counts LegacyWorkflowMigrationCounts
	raw, err := os.ReadFile(source)
	if err != nil {
		return counts, nil, err
	}
	var lib workflowFile
	if err := json.Unmarshal(raw, &lib); err != nil {
		return counts, nil, fmt.Errorf("legacy workflow library %s: %w", source, err)
	}
	if err := legacyEnsureWorkflowLibraryFiles(source, backupPath, workPath); err != nil {
		return counts, nil, err
	}
	localRoots, err := legacyDrillLocalRoots(ctx, db)
	if err != nil {
		return counts, nil, err
	}
	records := legacyCollectWorkflowRecords(lib)
	legacyClassifyWorkflowRecords(records, localRoots, &counts)
	store := NewWorkflowStoreFile(filepath.Dir(workPath), filepath.Base(workPath))
	store.now = func() time.Time { return now }
	for _, rec := range records {
		switch rec.outcome {
		case legacyWorkflowOutcomeMigrated, legacyWorkflowOutcomeSourceOnly, legacyWorkflowOutcomeCopy:
			if err := legacyWriteWorkflowRecord(ctx, store, rec, rec.targetID, &counts); err != nil {
				return counts, nil, fmt.Errorf("migrate workflow %s: %w", rec.sourceID, err)
			}
		}
	}
	manifest := make([]LegacyWorkflowManifestEntry, 0, len(records))
	for _, rec := range records {
		manifest = append(manifest, LegacyWorkflowManifestEntry{
			SourceID: rec.sourceID, TargetID: rec.targetID, Outcome: rec.outcome,
			ContentDigest: rec.digest, Scope: rec.scope, RootID: rec.rootID,
		})
	}
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return counts, nil, err
	}
	if existing, readErr := os.ReadFile(manifestPath); readErr != nil || !bytes.Equal(existing, manifestRaw) {
		if err := os.WriteFile(manifestPath, manifestRaw, 0o644); err != nil {
			return counts, nil, err
		}
	}
	for _, rec := range records {
		detail := map[string]any{
			"content_digest":   rec.digest,
			"scope":            rec.scope,
			"root_id":          rec.rootID,
			"versions_present": len(rec.versions),
		}
		if rec.rejectReason != "" {
			detail["reason"] = rec.rejectReason
		}
		if err := upsertLegacyMigrationAudit(ctx, db, now, legacyMigrationAudit{
			EntityKind: "workflow_definition", LegacyID: rec.sourceID,
			TargetTable: "workflow_library", TargetID: rec.targetID,
			LegacyState: rec.scope, NewState: rec.outcome,
			Outcome: rec.outcome, Detail: detail,
		}); err != nil {
			return counts, nil, err
		}
	}
	return counts, manifest, nil
}
