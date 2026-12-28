package kanban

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
		"checks":  objectSchema(checks, ownerChecks),
	}
	for _, name := range []string{"snapshot", "basis", "disagreement", "report", "command", "result"} {
		props[name] = map[string]any{"type": "string"}
	}
	return objectSchema(props, []string{"outcome", "snapshot", "basis", "disagreement", "checks"})
}

func (d *ownerDecision) validate() error {
	if !slices.Contains([]string{"complete", "supplement", "repair", "block"}, d.Outcome) || len(d.Snapshot) != 64 || len(d.Checks) != len(ownerChecks) {
		return ErrProjectActionSubmitInvalid
	}
	values := []string{d.Basis, d.Disagreement}
	for _, k := range ownerChecks {
		check := d.Checks[k]
		if check.Status != "verified" && (d.Outcome == "complete" || check.Status != "open" && check.Status != "defect") {
			return ErrProjectActionSubmitInvalid
		}
		values = append(values, check.Basis)
	}
	if d.Outcome == "complete" {
		values = append(values, d.Report, d.Command, d.Result)
	} else if d.Command != "" || d.Report != "" || d.Result != "" {
		return ErrProjectActionSubmitInvalid
	}
	for _, v := range values {
		if strings.TrimSpace(v) == "" || len(v) > 4000 {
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
	action, stamp string
	decision      *ownerDecision
	items         []AcceptanceItemInput
}

func lastOwnerReceipt(ctx context.Context, store *TaskStore, id, run string) (ownerReceipt, error) {
	var r ownerReceipt
	var digest string
	err := store.db.QueryRowContext(ctx, `SELECT json_extract(payload_json,'$.action_id'),json_extract(payload_json,'$.digest') FROM task_events
 WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=?
 AND json_extract(payload_json,'$.owner_outcome') IS NOT NULL ORDER BY rowid DESC LIMIT 1`, id, run).Scan(&r.action, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	snap, err := loadProjectActionSnapshot(ctx, store, ProjectActionIntentRequestID(r.action))
	var p projectCloseoutProposal
	if err != nil || projectPayloadHash(snap.Payload) != digest || json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Kind != "record_acceptance" || p.Args.TaskID != id || p.Args.RunID != run || p.Args.ActionSeq == nil || p.actionID() != r.action || p.Args.OwnerDecision == nil {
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
	if len(e.reviews) == 0 || projectIntakeDigest(e.reviews[len(e.reviews)-1]) != projectIntakeDigest(review) {
		return "", stale
	}
	for _, question := range e.policy {
		switch question {
		case "redacted_evidence", "missing_request", "verification_incomplete", "separate_node_workspace", "review_running", "review_unknown":
			return "", fmt.Errorf("project closeout: unresolved owner evidence: %s", question)
		}
	}
	// A valid independent pass must still satisfy its original scope and read receipts.
	if review.Status == "passed" {
		if _, _, err = checkMachineAcceptance(ctx, svc, store, task, run, kind, a, review); err != nil {
			return "", err
		}
	} else {
		if len(e.policy) > 0 || !ownerToolFailure(review) {
			return "", fmt.Errorf("project owner: independent review required (%v)", e.policy)
		}
		for _, r := range e.reviews {
			if _, active := runningProjectDeliveryReviews.Load(task.RootID + "\x00" + r.ActionID); active {
				return "", stale
			}
			if !ownerToolFailure(r) || r.RunRevision != run.Revision || r.GraphHash != run.GraphHash || r.Baseline.Inputs == "" || !r.Baseline.Git || r.Baseline.Commit != e.baseline.Commit || r.Baseline.NonfileDigest != "" || r.Baseline.DirectDigest != "" {
				return "", stale
			}
			if err := verifyProjectReviewInputs(ctx, store, task, run, r.Baseline); err != nil {
				return "", err
			}
			if err := VerifyProjectDeliveryBaseline(ctx, e.baseline.Root, r.Baseline); err != nil {
				return "", err
			}
		}
	}
	saved, err := store.ListAcceptanceItems(ctx, task.ID, run.ID)
	if err != nil {
		return "", err
	}
	items := a.Items
	if kind == "complete_task" {
		items, err = projectCompletionList(ctx, store, task, run, review, saved)
		if err != nil || len(items) != len(saved) || projectIntakeDigest(items) != projectIntakeDigest(prior.items) {
			return "", stale
		}
	}
	if !projectCompletionScopeMatches(items, review.Baseline) {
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
	if !refs[d.Report] || !projectRoutineDocRef(d.Report) {
		return "", errors.New("project closeout: missing committed verification report")
	}
	lines := strings.Split(strings.ReplaceAll(e.reports[d.Report], "\r\n", "\n"), "\n")
	command := slices.Index(lines, d.Command)
	if command < 0 || d.Result == d.Command || !slices.Contains(lines[command+1:], d.Result) {
		return "", errors.New("project closeout: verification result absent from report")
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
		if review.Status != "passed" {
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
