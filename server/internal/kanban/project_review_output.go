package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"unicode/utf8"

	agenttypes "mindfs/server/internal/agent/types"
)

// The session key is derived from the action, not from review text. Never log
// the raw action, model output, file paths, tool arguments or error strings.
func checkReviewOutput(session string, stats *agenttypes.ReviewOutput, result RouterAgentResult, err error) ([]string, error) {
	stage, shape, size := "turn_error", "unavailable", 0
	defer func() {
		log.Printf("[project-review-output] session=%s %s stage=%s shape=%s bytes=%d", session, stats, stage, shape, size)
	}()
	if err != nil {
		return nil, err
	}
	if result.SessionKey != session {
		stage = "session_mismatch"
		return nil, errors.New("review session mismatch")
	}
	size = len(result.FinalText)
	stage, shape = "parsed", "object"
	findings, err := parseProjectReviewOutput(result.FinalText)
	if err != nil {
		if errors.Is(err, errProjectReviewRejected) {
			stage = "rejected"
		} else {
			stage = "parse_error"
			shape = reviewOutputShape(result.FinalText)
		}
	}
	return findings, err
}

// Diagnostics only. Never return a fragment to the receipt parser.
func reviewOutputShape(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "empty"
	}
	if !utf8.ValidString(raw) {
		return "invalid"
	}
	d := json.NewDecoder(strings.NewReader(raw))
	var v json.RawMessage
	count := 0
	for {
		err := d.Decode(&v)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "invalid"
		}
		if v[0] != '{' {
			return "non_object"
		}
		count++
	}
	if count > 1 {
		return "multiple_objects"
	}
	return "object"
}

var errProjectReviewRejected = errors.New("review did not pass")

// Project receipts require one unambiguous object. Decoding directly into a
// struct would allow a later verdict or missing field to overwrite the first.
func parseProjectReviewOutput(raw string) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') || !utf8.ValidString(raw) || !json.Valid([]byte(raw)) {
		return nil, errors.New("project review: expected one JSON object")
	}
	var verdict string
	hasDefect := false
	lists := make(map[string][]string, 2)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || lists[name] != nil || name == "verdict" && verdict != "" {
			return nil, errors.New("project review: invalid or duplicate field")
		}
		switch name {
		case "verdict":
			if err := dec.Decode(&verdict); err != nil || verdict == "" {
				return nil, errors.New("project review: invalid verdict")
			}
		case "defect":
			var defect json.RawMessage
			if err := dec.Decode(&defect); err != nil || (string(defect) != "null" && !validProjectReviewDefectShape(defect)) {
				return nil, errors.New("project review: invalid defect")
			}
			hasDefect = string(defect) != "null"
			lists[name] = []string{}
		case "findings", "missing", "evidence_missing":
			var items []string
			if err := dec.Decode(&items); err != nil || items == nil {
				return nil, fmt.Errorf("project review: %s must be a string array", name)
			}
			for i, item := range items {
				if strings.TrimSpace(item) == "" {
					return nil, fmt.Errorf("project review: %s[%d] must be a nonempty string", name, i)
				}
			}
			lists[name] = items
		default:
			return nil, errors.New("project review: unexpected field")
		}
	}
	findings, missing := lists["findings"], lists["missing"]
	if findings == nil || missing == nil {
		return nil, errors.New("project review: findings and missing are required")
	}
	if hasDefect && verdict != CompletionVerdictFail {
		return nil, errors.New("project review: defect requires fail verdict")
	}
	if verdict == CompletionVerdictFail || verdict == CompletionVerdictUncertain {
		if len(findings) == 0 && len(missing) == 0 && len(lists["evidence_missing"]) > 0 {
			missing = projectPureEvidenceMissing(raw)
		}
		return append(findings, missing...), errProjectReviewRejected
	}
	if verdict != CompletionVerdictPass {
		return nil, errors.New("project review: invalid verdict")
	}
	if len(missing) != 0 || len(lists["evidence_missing"]) != 0 {
		return append(findings, missing...), errors.New("project review: pass with missing evidence")
	}
	if len(findings) == 0 {
		return nil, errors.New("project review: pass requires findings")
	}
	return findings, nil
}

func projectReviewSchema(ctx context.Context, store *TaskStore) error {
	_, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_delivery_reviews (
 action_id TEXT PRIMARY KEY, task_id TEXT NOT NULL, run_id TEXT NOT NULL,
 status TEXT NOT NULL, selection_json TEXT NOT NULL, baseline_json TEXT NOT NULL,
 run_revision INTEGER NOT NULL, graph_hash TEXT NOT NULL, findings_json TEXT NOT NULL DEFAULT '[]',
 error TEXT NOT NULL DEFAULT '', notified INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_review_evidence_missing (
 action_id TEXT PRIMARY KEY, task_id TEXT NOT NULL, run_id TEXT NOT NULL,
 missing_json TEXT NOT NULL, created_at TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_review_defects (
 action_id TEXT PRIMARY KEY, task_id TEXT NOT NULL, run_id TEXT NOT NULL,
 defect_json TEXT NOT NULL, created_at TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_review_verdicts (
 action_id TEXT PRIMARY KEY, verdict_json TEXT NOT NULL)`)
	return err
}
