package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectOwnerSourceAfterMixed(t *testing.T) {
	for _, outcome := range []string{"repair", "supplement"} {
		t.Run(outcome, func(t *testing.T) {
			f := ownerFixture(t, "")
			id, ctx := f.tasks["task-a"], t.Context()
			f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, outcome), true))
			prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
			must(t, err, "owner receipt")
			first := inspectRepairReview(t, f.svc, f.store, id)["review"].(ProjectDeliveryReview)
			tieredReviewRow(t, f, "review-mixed", id, f.runID, "failed", first.RunRevision, `["finding","missing"]`, errProjectReviewRejected.Error())
			_, err = f.store.db.Exec(`UPDATE project_delivery_reviews SET graph_hash=?,baseline_json=(SELECT baseline_json FROM project_delivery_reviews WHERE action_id='review-a') WHERE action_id='review-mixed'`, first.GraphHash)
			must(t, err, "same delivery")
			_, err = f.store.db.Exec(`INSERT INTO project_review_verdicts VALUES('review-mixed','{"verdict":"uncertain","mixed":true,"evidence_version":1}')`)
			must(t, err, "mixed verdict")
			out := inspectRepairReview(t, f.svc, f.store, id)
			checkBlockedReview(t, out, "mixed_evidence")
			task, err := f.store.GetTask(ctx, id)
			must(t, err, "task")
			run, err := projectBoundRun(ctx, f.store, id)
			must(t, err, "run")
			stored, err := projectTaskReview(ctx, f.store, task, run)
			must(t, err, "persisted review before display redaction")
			projection, err := projectReviewRepairProjection(ctx, f.svc, f.store, task, run, stored)
			must(t, err, "summary projection")
			if projection["repair_next"] != out["repair_next"] || projection["repair_source"] != nil {
				t.Fatalf("inconsistent summary %v", projection)
			}
			if outcome == "supplement" {
				if !strings.Contains(out["repair_next"].(string), "supplement") {
					t.Fatal("missing supplement explanation")
				}
				return
			}
			if !strings.Contains(out["repair_next"].(string), "owner_evidence") {
				t.Errorf("lost owner recovery instructions: %v", out["repair_next"])
			}
			f.request(t, "request_repair", map[string]any{"instruction": "修正颜色", "repair_source": projectRepairSource{Kind: "owner_repair", ID: prior.action}}, false)
			f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "repair"), true))
			current, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
			must(t, err, "replacement")
			if current.action == prior.action {
				t.Fatal("stale receipt reused")
			}
			assertApprovedReviewRepair(t, f, projectRepairSource{Kind: "owner_repair", ID: current.action})
		})
	}
}

func TestProjectMissingMixedSource(t *testing.T) {
	for _, mode := range []string{"mixed", "dual"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := ownerFixture(t, "review did not pass")
			id := f.tasks["task-a"]
			run, err := projectBoundRun(ctx, f.store, id)
			must(t, err, "run")
			at := time.Now().UTC().Format(time.RFC3339Nano)
			_, err = f.store.db.Exec(`INSERT INTO project_review_evidence_missing VALUES('review-a',?,?,?,?)`, id, run.ID, `["log"]`, at)
			must(t, err, "missing")
			if mode == "mixed" {
				_, err = f.store.db.Exec(`INSERT INTO project_review_verdicts VALUES('review-a','{"verdict":"uncertain","mixed":true,"evidence_version":1}')`)
			} else {
				_, err = f.store.db.Exec(`INSERT INTO project_review_defects VALUES('review-a',?,?,?,?)`, id, run.ID, "{}", at)
			}
			must(t, err, "conflict")
			checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "mixed_evidence")
			var raw string
			must(t, f.store.db.QueryRow("SELECT baseline_json FROM project_delivery_reviews WHERE action_id='review-a'").Scan(&raw), "baseline")
			tx, err := f.store.db.BeginTx(ctx, nil)
			must(t, err, "transaction")
			defer tx.Rollback()
			verified := context.WithValue(ctx, verifiedReviewMissingKey{}, "review-a:"+projectPayloadHash(raw))
			if _, _, err = projectReviewMissingSourceTx(verified, tx, run, projectRepairSource{Kind: "review_missing", ID: "review-a"}); !errors.Is(err, ErrProjectActionSubmitInvalid) {
				t.Fatalf("mixed source passed missing guard: %v", err)
			}
		})
	}
}
