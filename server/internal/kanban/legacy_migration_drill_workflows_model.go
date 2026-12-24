package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

const (
	legacyWorkflowLibraryWorkName   = "workflows.migrated.json"
	legacyWorkflowLibraryBackupName = "workflows.backup.json"
	legacyWorkflowManifestName      = "workflows.migration-manifest.json"
)

const (
	legacyWorkflowOutcomeMigrated   = "migrated"
	legacyWorkflowOutcomeMerged     = "merged"
	legacyWorkflowOutcomeCopy       = "project_copy"
	legacyWorkflowOutcomeSourceOnly = "source_only"
	legacyWorkflowOutcomeRejected   = "rejected"
)

// LegacyWorkflowMigrationCounts 汇总旧 workflow 库迁移的条目去向。
// 副本是新生成的稳定身份，不计入 Migrated；Merged 由内容摘要相同决定。
type LegacyWorkflowMigrationCounts struct {
	Total         int `json:"total"`
	Migrated      int `json:"migrated"`
	Merged        int `json:"merged"`
	ProjectCopies int `json:"project_copies"`
	Unmapped      int `json:"unmapped"`
	Ambiguous     int `json:"ambiguous"`
	Rejected      int `json:"rejected"`
	VersionsKept  int `json:"versions_kept"`
}

// LegacyWorkflowManifestEntry 记录旧 id 到迁移后目标身份的确定性映射。
type LegacyWorkflowManifestEntry struct {
	SourceID      string `json:"source_id"`
	TargetID      string `json:"target_id"`
	Outcome       string `json:"outcome"`
	ContentDigest string `json:"content_digest"`
	Scope         string `json:"scope,omitempty"`
	RootID        string `json:"root_id,omitempty"`
}

type legacyWorkflowRecord struct {
	sourceID     string
	name         string
	scope        string
	rootID       string
	digest       string
	meta         *WorkflowMeta
	canonical    *Workflow
	draft        *WorkflowDraft
	versions     []WorkflowVersion
	roots        map[string]bool
	rejectReason string
	targetID     string
	outcome      string
}

func legacyDrillLocalRoots(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	out := map[string]bool{}
	if db == nil || !legacyTableExists(ctx, db, "tasks") {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT root_id FROM tasks WHERE TRIM(root_id) <> '' ORDER BY root_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rootID string
		if err := rows.Scan(&rootID); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(rootID)] = true
	}
	return out, rows.Err()
}

func legacyCollectWorkflowRecords(lib workflowFile) []*legacyWorkflowRecord {
	byID := map[string]*legacyWorkflowRecord{}
	get := func(id string) *legacyWorkflowRecord {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if rec := byID[id]; rec != nil {
			return rec
		}
		rec := &legacyWorkflowRecord{sourceID: id, roots: map[string]bool{}}
		byID[id] = rec
		return rec
	}
	for id, w := range lib.Workflows {
		if w == nil {
			continue
		}
		rec := get(id)
		if rec == nil {
			continue
		}
		cp := *w
		cp.ID = strings.TrimSpace(id)
		cp.Graph = cloneGraph(w.Graph)
		cp.Parameters = cloneWorkflowParameters(w.Parameters)
		rec.canonical = &cp
	}
	for id, d := range lib.Drafts {
		if d == nil {
			continue
		}
		rec := get(id)
		if rec == nil {
			continue
		}
		cp := *d
		cp.WorkflowID = strings.TrimSpace(id)
		cp.Graph = cloneGraph(d.Graph)
		cp.Parameters = cloneWorkflowParameters(d.Parameters)
		rec.draft = &cp
	}
	for _, v := range lib.Versions {
		if v == nil {
			continue
		}
		id := strings.TrimSpace(v.WorkflowID)
		if id == "" {
			if idx := strings.LastIndex(v.Version, ":v"); idx > 0 {
				id = strings.TrimSpace(v.Version[:idx])
			}
		}
		rec := get(id)
		if rec == nil {
			continue
		}
		cp := *v
		cp.WorkflowID = id
		cp.Graph = cloneGraph(v.Graph)
		cp.Parameters = cloneWorkflowParameters(v.Parameters)
		rec.versions = append(rec.versions, cp)
	}
	for id, m := range lib.Meta {
		if m == nil {
			continue
		}
		rec := byID[strings.TrimSpace(id)]
		if rec == nil {
			continue
		}
		cp := *m
		cp.ID = strings.TrimSpace(id)
		cp.UseCases = append([]string{}, m.UseCases...)
		cp.Tags = append([]string{}, m.Tags...)
		cp.Parameters = cloneWorkflowParameters(m.Parameters)
		rec.meta = &cp
	}
	out := make([]*legacyWorkflowRecord, 0, len(byID))
	for _, rec := range byID {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].sourceID < out[j].sourceID })
	for _, rec := range out {
		legacyNormalizeWorkflowRecord(rec)
	}
	return out
}

func legacyNormalizeWorkflowRecord(rec *legacyWorkflowRecord) {
	addRoot := func(root string) {
		if root = strings.TrimSpace(root); root != "" {
			rec.roots[root] = true
		}
	}
	if rec.canonical != nil {
		addRoot(rec.canonical.Graph.RootID)
	}
	if rec.draft != nil {
		addRoot(rec.draft.Graph.RootID)
	}
	for _, v := range rec.versions {
		addRoot(v.Graph.RootID)
	}
	if len(rec.roots) > 1 {
		rec.rejectReason = "ambiguous_roots"
	} else {
		for root := range rec.roots {
			rec.rootID = root
		}
	}
	rec.scope = WorkflowScopeGlobal
	if rec.rootID != "" {
		rec.scope = WorkflowScopeProject
	}
	if rec.meta != nil && strings.TrimSpace(rec.meta.Scope) != "" {
		scope := strings.TrimSpace(rec.meta.Scope)
		if err := ValidateWorkflowScope(scope); err != nil {
			if rec.rejectReason == "" {
				rec.rejectReason = "invalid_scope"
			}
		} else {
			rec.scope = scope
		}
	}
	if rec.meta != nil {
		rec.name = strings.TrimSpace(rec.meta.Name)
	}
	if rec.name == "" && rec.canonical != nil {
		rec.name = strings.TrimSpace(rec.canonical.Name)
	}
	if rec.name == "" {
		rec.name = rec.sourceID
	}
	if rec.rejectReason == "" && rec.canonical == nil && rec.draft == nil && len(rec.versions) == 0 {
		rec.rejectReason = "no_body"
	}
	legacySortRecordVersions(rec)
	if rec.rejectReason == "" {
		graph, params := legacyRecordUsableContent(rec)
		rec.digest = legacyWorkflowContentDigest(rec.scope, graph, params)
	}
}

func legacySortRecordVersions(rec *legacyWorkflowRecord) {
	sort.Slice(rec.versions, func(i, j int) bool {
		si, ei := parseWorkflowVersionSeq(rec.sourceID, rec.versions[i].Version)
		sj, ej := parseWorkflowVersionSeq(rec.sourceID, rec.versions[j].Version)
		if ei == nil && ej == nil {
			return si < sj
		}
		return rec.versions[i].Version < rec.versions[j].Version
	})
}

func legacyRecordUsableContent(rec *legacyWorkflowRecord) (WorkflowDefinition, []WorkflowParameter) {
	if rec.canonical != nil {
		return cloneGraph(rec.canonical.Graph), cloneWorkflowParameters(rec.canonical.Parameters)
	}
	if rec.draft != nil {
		return cloneGraph(rec.draft.Graph), cloneWorkflowParameters(rec.draft.Parameters)
	}
	if len(rec.versions) > 0 {
		latest := rec.versions[len(rec.versions)-1]
		return cloneGraph(latest.Graph), cloneWorkflowParameters(latest.Parameters)
	}
	return WorkflowDefinition{}, nil
}

func legacyRecordAuthor(rec *legacyWorkflowRecord) string {
	if rec.canonical != nil && strings.TrimSpace(rec.canonical.Author) != "" {
		return rec.canonical.Author
	}
	if rec.draft != nil && strings.TrimSpace(rec.draft.Author) != "" {
		return rec.draft.Author
	}
	if len(rec.versions) > 0 {
		latest := rec.versions[len(rec.versions)-1]
		if strings.TrimSpace(latest.Author) != "" {
			return latest.Author
		}
	}
	return "legacy"
}

func legacyWorkflowContentDigest(scope string, graph WorkflowDefinition, params []WorkflowParameter) string {
	if params == nil {
		params = []WorkflowParameter{}
	}
	raw, _ := json.Marshal(struct {
		Scope  string              `json:"scope"`
		Graph  WorkflowDefinition  `json:"graph"`
		Params []WorkflowParameter `json:"parameters"`
	}{Scope: scope, Graph: graph, Params: params})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
