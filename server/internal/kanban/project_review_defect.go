package kanban

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// The text is evidence, not an instruction or a source identifier. Identity is
// derived from the path and an observed complete line, independent of later messages.
type projectReviewDefect struct {
	Requirement        string `json:"requirement"`
	Path               string `json:"path"`
	Actual             string `json:"actual"`
	Reason             string `json:"reason"`
	Identity           string `json:"identity,omitempty"`
	RequirementVersion string `json:"requirement_version,omitempty"`
}

func reviewPageMatchesPath(output, path string) bool {
	var page struct {
		Path string `json:"path"`
	}
	return json.Unmarshal([]byte(output), &page) == nil && page.Path == path
}

func projectReviewDefectPath(raw string) string {
	var receipt struct {
		Defect *projectReviewDefect `json:"defect"`
	}
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Defect == nil {
		return ""
	}
	return receipt.Defect.Path
}

// A quote must occur in one field of this task. Joining fields would also
// accept a quote spanning the boundary between two unrelated messages.
func (origin projectReviewOrigin) containsRequirement(latest, quote string) bool {
	if strings.TrimSpace(quote) == "" {
		return false
	}
	if edit := origin.edit; edit != nil {
		if strings.Contains(edit.Goal, quote) {
			return true
		}
		for _, criterion := range edit.Acceptance {
			if strings.Contains(criterion, quote) {
				return true
			}
		}
	}
	return (strings.Contains(origin.Input, quote) ||
		strings.Contains(origin.Split.Goal, quote) || strings.Contains(latest, quote))
}

func verifiedProjectReviewDefect(raw string, origin projectReviewOrigin, latest string, base ProjectDeliveryBaseline, outputs []string) *projectReviewDefect {
	var receipt struct {
		Verdict         string               `json:"verdict"`
		Defect          *projectReviewDefect `json:"defect"`
		Findings        []string             `json:"findings"`
		Missing         []string             `json:"missing"`
		EvidenceMissing []string             `json:"evidence_missing"`
	}
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.Verdict != CompletionVerdictFail || receipt.Defect == nil || len(receipt.Findings) == 0 || len(receipt.Missing) != 0 || len(receipt.EvidenceMissing) != 0 || base.Scope == "" || base.Inputs == "" || !base.Git {
		return nil
	}
	d := receipt.Defect
	if d.Identity != "" || d.RequirementVersion != "" || !origin.containsRequirement(latest, d.Requirement) || d.Path == "" || filepath.Clean(d.Path) != d.Path || !projectScopeContains(base, d.Path) || strings.TrimSpace(d.Actual) == "" || strings.ContainsAny(d.Actual, "\r\n") {
		return nil
	}
	type evidencePage struct {
		start, end, size int64
		content          string
	}
	var pages []evidencePage
	for _, output := range outputs {
		var page struct {
			Path     string `json:"path"`
			Content  string `json:"content"`
			Offset   int64  `json:"offset"`
			Next     int64  `json:"next_offset"`
			Size     int64  `json:"size"`
			Redacted bool   `json:"redacted"`
		}
		if json.Unmarshal([]byte(output), &page) != nil || page.Path != d.Path {
			continue
		}
		if page.Redacted ||
			page.Size <= 0 || page.Offset < 0 || page.Next <= page.Offset || page.Next > page.Size ||
			int64(len(page.Content)) != page.Next-page.Offset || !utf8.ValidString(page.Content) {
			return nil
		}
		pages = append(pages, evidencePage{start: page.Offset, end: page.Next, size: page.Size, content: page.Content})
	}
	if len(pages) == 0 {
		return nil
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].start < pages[j].start })
	size := pages[0].size
	var content strings.Builder
	var end int64
	for _, page := range pages {
		if page.size != size || page.start > end {
			return nil
		}
		// Coverage accepts overlapping reads. Count matching bytes only once.
		overlap := min(end, page.end) - page.start
		if content.String()[page.start:page.start+overlap] != page.content[:overlap] {
			return nil
		}
		if page.end <= end {
			continue
		}
		content.WriteString(page.content[overlap:])
		end = page.end
	}
	if end != size {
		return nil
	}
	for line := range strings.SplitSeq(content.String(), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line != d.Actual {
			continue
		}
		// Whitespace and reviewer wording cannot create a new fact.
		normalized := strings.Join(strings.Fields(line), " ")
		identity, _ := json.Marshal([]string{d.Path, normalized})
		d.Identity = projectPayloadHash(string(identity))
		// Inputs already binds the full split. Keep the message digest compatible.
		d.RequirementVersion = projectIntakeDigest([]string{origin.Input, latest})
		return d
	}
	return nil
}

func validProjectReviewDefectShape(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok || seen[name] || (name != "requirement" && name != "path" && name != "actual" && name != "reason") {
			return false
		}
		seen[name] = true
		var value string
		if dec.Decode(&value) != nil || strings.TrimSpace(value) == "" {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil && len(seen) == 4
}

// A cross-source anchor is narrower than a review identity: both the path and
// the entire observed line must match byte-for-byte. In particular, changing
// whitespace inside a string literal can be a real change.
func projectRepairLineAnchor(path, actual string) string {
	if path == "" || filepath.IsAbs(path) || filepath.Clean(path) != path || path == "." || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) || strings.ContainsRune(path, 0) || strings.TrimSpace(actual) == "" || strings.ContainsAny(actual, "\r\n") {
		return ""
	}
	raw, _ := json.Marshal([]string{path, actual})
	return projectPayloadHash(string(raw))
}

func projectReviewDefectLineAnchorTx(ctx context.Context, tx *sql.Tx, task, run, action string) (string, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT defect_json FROM project_review_defects WHERE action_id=? AND task_id=? AND run_id=?`, action, task, run).Scan(&raw); err != nil {
		return "", err
	}
	var d projectReviewDefect
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return "", err
	}
	anchor := projectRepairLineAnchor(d.Path, d.Actual)
	if anchor == "" {
		return "", ErrProjectActionSubmitInvalid
	}
	return anchor, nil
}

// Legacy receipts are used only when their original, generation-matched
// structured evidence is still available. A newer node output cannot prove
// what an older failure said.
func projectRepairAnchorConsumedTx(ctx context.Context, tx *sql.Tx, task, kind, anchor string) (bool, error) {
	if anchor == "" {
		return false, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(json_extract(e.payload_json,'$.project_repair_anchor'),''),COALESCE(json_extract(e.payload_json,'$.source_kind'),''),COALESCE(json_extract(e.payload_json,'$.source_id'),''),COALESCE(json_extract(e.payload_json,'$.source_seq'),0) FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND json_valid(e.payload_json)`, task, projectCorrectionFactEvent)
	if err != nil {
		return false, err
	}
	type receipt struct {
		anchor, kind, id string
		seq              int64
	}
	var receipts []receipt
	for rows.Next() {
		var r receipt
		if err = rows.Scan(&r.anchor, &r.kind, &r.id, &r.seq); err != nil {
			rows.Close()
			return false, err
		}
		receipts = append(receipts, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	for _, r := range receipts {
		if (kind != "failure" && kind != "review_defect") || (r.kind != "failure" && r.kind != "review_defect") || r.kind == kind {
			continue
		}
		if r.anchor != "" {
			if r.anchor == anchor {
				return true, nil
			}
			continue
		}
		switch r.kind {
		case "review_defect":
			present, e := projectExecTablePresent(ctx, tx, "project_review_defects")
			if e != nil {
				return false, e
			}
			if !present {
				continue
			}
			var raw string
			e = tx.QueryRowContext(ctx, `SELECT d.defect_json FROM project_review_defects d JOIN project_delivery_reviews v ON v.action_id=d.action_id AND v.task_id=d.task_id AND v.run_id=d.run_id WHERE d.action_id=? AND d.task_id=? AND v.status='failed'`, r.id, task).Scan(&raw)
			if errors.Is(e, sql.ErrNoRows) {
				continue
			}
			if e != nil {
				return false, e
			}
			var d projectReviewDefect
			if json.Unmarshal([]byte(raw), &d) == nil && projectRepairLineAnchor(d.Path, d.Actual) == anchor {
				return true, nil
			}
		case "failure":
			if r.id == "" || r.seq <= 0 {
				continue
			}
			var typ, payload, output, status string
			var gen int64
			e := tx.QueryRowContext(ctx, `SELECT e.type,e.payload_json,n.output_json,n.status,n.execution_gen FROM runflow_events e JOIN runflows r ON r.id=e.run_id JOIN runflow_nodes n ON n.id=e.node_run_id AND n.run_id=e.run_id AND n.node_id=e.node_id WHERE r.task_id=? AND e.run_id=? AND e.seq=?`, task, r.id, r.seq).Scan(&typ, &payload, &output, &status, &gen)
			if errors.Is(e, sql.ErrNoRows) {
				continue
			}
			if e != nil {
				return false, e
			}
			var p map[string]any
			var result struct {
				Counterexample map[string]any `json:"counterexample"`
			}
			if typ != WorkflowEventNodeFailed || status != RunflowNodeFail || json.Unmarshal([]byte(payload), &p) != nil || json.Unmarshal([]byte(output), &result) != nil {
				continue
			}
			eventGen, ok := toInt(p["execution_gen"])
			if !ok || int64(eventGen) != gen {
				continue
			}
			path, _ := result.Counterexample["path"].(string)
			actual, _ := result.Counterexample["actual"].(string)
			if projectRepairLineAnchor(path, actual) == anchor {
				return true, nil
			}
		}
	}
	return false, nil
}
