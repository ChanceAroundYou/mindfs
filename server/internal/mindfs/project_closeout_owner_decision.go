package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type ownerCheck struct {
	Status string `json:"status"`
	Basis  string `json:"basis"`
}

type ownerDecision struct {
	Command      string                `json:"command,omitempty"`
	Outcome      string                `json:"outcome"`
	Snapshot     string                `json:"snapshot"`
	Basis        string                `json:"basis"`
	Disagreement string                `json:"disagreement"`
	Checks       map[string]ownerCheck `json:"checks"`
	Report       string                `json:"report,omitempty"`
	Result       string                `json:"result,omitempty"`
}

var ownerChecks = []string{"requirements", "diff", "verification", "risk", "independent_review", "approvals"}

func ownerDecisionSchema() map[string]any {
	checks := map[string]any{}
	for _, name := range ownerChecks {
		checks[name] = objectSchema(map[string]any{
			"status": map[string]any{"type": "string", "enum": []string{"verified", "open", "defect"}},
			"basis":  map[string]any{"type": "string"},
		}, []string{"status", "basis"})
	}
	props := map[string]any{
		"outcome": map[string]any{"type": "string", "enum": []string{"complete", "supplement", "repair", "block"}},
		"checks":  objectSchema(checks, nil),
	}
	for _, name := range []string{"snapshot", "basis", "disagreement", "report", "command", "result"} {
		props[name] = map[string]any{"type": "string"}
	}
	return objectSchema(props, []string{"outcome", "snapshot", "basis"})
}

func (d *ownerDecision) validate() error {
	if !slices.Contains([]string{"complete", "supplement", "repair", "block"}, d.Outcome) || len(d.Snapshot) != 64 || strings.TrimSpace(d.Basis) == "" || len(d.Basis) > 4000 || len(d.Disagreement) > 4000 {
		return ErrProjectActionSubmitInvalid
	}
	for k, check := range d.Checks {
		if !slices.Contains(ownerChecks, k) || !slices.Contains([]string{"verified", "open", "defect"}, check.Status) || strings.TrimSpace(check.Basis) == "" || len(check.Basis) > 4000 || d.Outcome == "complete" && check.Status != "verified" {
			return ErrProjectActionSubmitInvalid
		}
	}
	if d.Outcome == "repair" && d.Checks["requirements"].Status != "defect" {
		return ErrProjectActionSubmitInvalid
	}
	if d.Outcome != "complete" && (d.Command != "" || d.Report != "" || d.Result != "") {
		return ErrProjectActionSubmitInvalid
	}
	for _, v := range []string{d.Command, d.Report, d.Result} {
		if len(v) > 4000 {
			return ErrProjectActionSubmitInvalid
		}
	}
	return nil
}

func ownerToolFailure(r ProjectDeliveryReview) bool {
	if r.Status != "failed" || len(r.Findings) != 0 {
		return false
	}
	switch strings.TrimSpace(r.Error) {
	case "context deadline exceeded", "project review: expected one JSON object", "project review: findings must be a string array", "project review: missing must be a string array":
		return true
	}
	return false
}

// Look up the applied effect, never an unapproved proposal or a decision
// written before a failed claim. Later review rows cannot replace this choice.
type ownerReceipt struct {
	action, stamp, digest string
	decision              *ownerDecision
	items                 []AcceptanceItemInput
}

func lastOwnerReceipt(ctx context.Context, store *TaskStore, id, run string) (ownerReceipt, error) {
	var r ownerReceipt
	err := store.db.QueryRowContext(ctx, `SELECT json_extract(payload_json,'$.action_id'),json_extract(payload_json,'$.digest') FROM task_events
 WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=?
 AND json_extract(payload_json,'$.owner_outcome') IS NOT NULL ORDER BY rowid DESC LIMIT 1`, id, run).Scan(&r.action, &r.digest)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	snap, err := loadProjectActionSnapshot(ctx, store, ProjectActionIntentRequestID(r.action))
	var p projectCloseoutProposal
	if err != nil || projectPayloadHash(snap.Payload) != r.digest || json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Kind != "record_acceptance" || p.Args.TaskID != id || p.Args.RunID != run || p.Args.ActionSeq == nil || p.actionID() != r.action || p.Args.OwnerDecision == nil {
		return r, ErrProjectActionSubmitConflict
	}
	r.decision, r.stamp, r.items = p.Args.OwnerDecision, p.Stamp, p.Args.Items
	return r, nil
}

func ownerAcceptance(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, kind string, a projectCloseoutArgs, prior ownerReceipt, review ProjectDeliveryReview) (string, error) {
	d := a.OwnerDecision
	if kind == "complete_task" {
		if prior.decision == nil || d != nil {
			return "", ErrProjectActionSubmitInvalid
		}
		d = prior.decision
		if d.Outcome != "complete" {
			return "", fmt.Errorf("project owner: %s", d.Outcome)
		}
	} else if d == nil {
		return "", errors.New("project owner: inspect owner_evidence and submit an explicit replacement decision")
	}
	e, err := readOwnerEvidence(ctx, svc, store, task, run, prior)
	if err != nil {
		return "", err
	}
	stale := errors.New("project delivery: owner evidence changed; inspect and decide again")
	stamp := "owner:" + e.baseline.Commit + ":" + e.digest
	if kind == "record_acceptance" {
		if err := d.validate(); err != nil {
			return "", err
		}
		if d.Snapshot != e.snapshot {
			return "", stale
		}
		if d.Outcome != "complete" {
			return stamp, nil
		}
	} else if !strings.HasPrefix(prior.stamp, stamp+":") {
		return "", stale
	}
	if len(e.reviews) > 0 && projectIntakeDigest(e.reviews[len(e.reviews)-1]) != projectIntakeDigest(review) {
		return "", stale
	}
	currentPass := review.Status == "passed" && review.RunRevision == run.Revision && review.GraphHash == run.GraphHash && review.Baseline.Commit == e.baseline.Commit
	for _, question := range e.policy {
		switch question {
		case "redacted_evidence", "missing_request", "verification_incomplete", "separate_node_workspace", "review_running", "independent_review_required", "workflow_review_required", "sensitive_change", "deleted_file":
			if (question == "independent_review_required" || question == "workflow_review_required" || question == "sensitive_change") && currentPass {
				continue
			}
			return "", fmt.Errorf("project closeout: unresolved owner evidence: %s", question)
		}
	}
	// A valid independent pass must still satisfy its original scope and read receipts.
	if currentPass {
		if _, _, err = checkMachineAcceptance(ctx, svc, store, task, run, kind, a, review); err != nil {
			return "", err
		}
	} else {
		for _, r := range e.reviews {
			if r.Status == "passed" || r.RunRevision != run.Revision || r.GraphHash != run.GraphHash || r.Baseline.Commit != e.baseline.Commit {
				continue
			}
			evidence, err := readReviewEvidence(ctx, store, r)
			if err != nil {
				return "", err
			}
			// Legacy failures may carry a concrete finding without a verdict.
			legacyFinding := evidence.Verdict == "" && len(r.Findings) > 0 && r.Error != "project review: pass with missing evidence"
			if evidence.defect || evidence.Verdict == CompletionVerdictFail || legacyFinding || evidence.rejected(r) && !evidence.missing {
				return "", errors.New("project owner: current review has findings")
			}
		}
	}

	saved, err := store.ListAcceptanceItems(ctx, task.ID, run.ID)
	if err != nil {
		return "", err
	}
	items := a.Items
	if kind == "complete_task" {
		items, err = projectRoutineCompletionItems(nil, saved)
		if err != nil || len(items) != len(saved) || projectIntakeDigest(items) != projectIntakeDigest(prior.items) {
			return "", stale
		}
	}
	if currentPass && !projectCompletionScopeMatches(items, review.Baseline) {
		return "", errors.New("project closeout: acceptance files differ from reviewed delivery files")
	}
	refs := map[string]bool{}
	for _, item := range items {
		if item.EvidenceClass != AcceptanceArtifact || item.NodeID != "" || !slices.Contains(e.files, item.EvidenceRef) || refs[item.EvidenceRef] {
			return "", errors.New("project closeout: invalid owner evidence")
		}
		refs[item.EvidenceRef] = true
	}
	for _, req := range requiredReviewFiles(run) {
		if !refs[req] {
			return "", errors.New("project closeout: missing required evidence")
		}
	}
	for _, name := range e.files {
		if !projectRoutineDocRef(name) && !refs[name] {
			return "", errors.New("project closeout: unaccounted code change")
		}
	}
	if !currentPass || d.Report != "" || d.Command != "" || d.Result != "" {
		if !refs[d.Report] || !projectRoutineDocRef(d.Report) || strings.TrimSpace(d.Command) == "" || strings.TrimSpace(d.Result) == "" {
			return "", errors.New("project closeout: missing committed verification report")
		}
		lines := strings.Split(strings.ReplaceAll(e.reports[d.Report], "\r\n", "\n"), "\n")
		command := slices.Index(lines, d.Command)
		if command < 0 || d.Result == d.Command || !slices.Contains(lines[command+1:], d.Result) {
			return "", errors.New("project closeout: verification result absent from report")
		}
	}
	if err := verifyProjectRoutineArtifactsCommitted(ctx, svc, store, task, run, items, e.baseline); err != nil {
		return "", err
	}
	if err := validateProjectAcceptanceEvidence(ctx, svc, store, task, run, items); err != nil {
		return "", err
	}
	hash, err := projectCompletionItemsHash(ctx, svc, store, task, run, items)
	if err != nil {
		return "", err
	}
	stamp += ":" + hash
	if kind == "complete_task" {
		if prior.stamp != stamp {
			return "", stale
		}
		if !currentPass {
			report, err := svc.EvaluateCompletion(ctx, store, task, run)
			if err != nil {
				return "", err
			}
			if !report.Passed {
				return "", errors.New("project closeout: evidence gate not passed")
			}
		}
		// A later owner decision on identical bytes also invalidates old approvals.
		stamp = prior.action + ":" + stamp
	}
	return stamp, nil
}

// A negative decision records the hold without replacing registered artifacts
// or dispatching a repair before its own authorization.
func (s *TaskStore) appendOwnerHold(ctx context.Context, id, run string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = recordProjectEffect(ctx, tx, id, run, "record_acceptance"); err != nil {
		return err
	}
	return tx.Commit()
}
