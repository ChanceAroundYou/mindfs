package kanban

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Ordinary code and documents can use owner verification; disguised source still requires review.
func TestProjectOwnerDecisionToolFailureScope(t *testing.T) {
	for _, mode := range []string{"document", "code", "source_name", "script_content", "source_content"} {
		t.Run(mode, func(t *testing.T) {
			f := ownerFixture(t, "context deadline exceeded")
			dir := f.store.root.RootPath
			if mode != "code" {
				out, err := exec.Command("git", "-C", dir, "rm", "main.go").CombinedOutput()
				if err != nil {
					t.Fatalf("remove fixture code: %s %v", out, err)
				}
				out, err = exec.Command("git", "-C", dir, "commit", "-m", "remove code").CombinedOutput()
				if err != nil {
					t.Fatalf("commit fixture: %s %v", out, err)
				}
				switch mode {
				case "source_name":
					must(t, os.WriteFile(filepath.Join(dir, "script.py.md"), []byte("print('code')\n"), 0600), "source fixture")
					if out, err := exec.Command("git", "-C", dir, "add", "-f", "--", "script.py.md").CombinedOutput(); err != nil {
						t.Fatalf("add: %s %v", out, err)
					}
					if out, err := exec.Command("git", "-C", dir, "commit", "-m", "source fixture").CombinedOutput(); err != nil {
						t.Fatalf("commit: %s %v", out, err)
					}
				case "script_content":
					tieredGitCommit(t, dir, "notes.md", "#!/bin/sh\necho code\n")
				case "source_content":
					tieredGitCommit(t, dir, "notes.md", "package main\nfunc main() {}\n")
				}
				task, err := f.store.GetTask(t.Context(), f.tasks["task-a"])
				must(t, err, "task")
				run, _, err := f.svc.runflowForTask(t.Context(), f.store, task.ID)
				must(t, err, "run")
				baseline, err := projectReviewBaseline(t.Context(), dir, task, run, projectCloseoutArgs{DeliveryFiles: []string{"report.md"}})
				must(t, err, "baseline")
				baseline.Inputs, err = projectReviewInputs(t.Context(), f.store, task, run)
				must(t, err, "inputs")
				raw, err := json.Marshal(baseline)
				must(t, err, "marshal")
				_, err = f.store.db.Exec("UPDATE project_delivery_reviews SET baseline_json=? WHERE action_id='review-a'", string(raw))
				must(t, err, "bind")
			}
			task, err := readAcceptanceTask(t.Context(), f.store, f.tasks["task-a"])
			must(t, err, "read task")
			run, _, err := f.svc.runflowForTask(t.Context(), f.store, task.ID)
			must(t, err, "load run")
			base, err := CaptureProjectDeliveryBaseline(t.Context(), dir)
			must(t, err, "read baseline")
			docs, err := projectRoutineDeliveryDocsOnly(t.Context(), dir, run.IntegrationBranch, base.Commit)
			must(t, err, "classify docs")
			if docs != (mode == "document") {
				t.Fatalf("routine gate docs=%t for %s", docs, mode)
			}
			view := ownerInspect(t, f)
			requiresReview := strings.Contains(fmt.Sprint(view["policy_questions"]), "independent_review_required")
			if requiresReview != (mode != "document" && mode != "code") {
				t.Fatalf("unexpected review policy for %s: %v", mode, view["policy_questions"])
			}
			fields := ownerFields(t, f, "complete")
			if mode != "code" {
				fields["items"] = []AcceptanceItemInput{{Text: "报告", EvidenceClass: AcceptanceArtifact, EvidenceRef: "report.md"}}
			}
			if mode != "document" && mode != "code" {
				f.request(t, "record_acceptance", fields, false)
				return
			}
			f.approve(t, f.request(t, "record_acceptance", fields, true))
			f.approve(t, f.request(t, "complete_task", map[string]any{"summary": "document verified"}, true))
		})
	}
}

func TestProjectOwnerDecisionCurrentFindingsSurviveTimeout(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET findings_json='["wrong label"]' WHERE action_id='review-a'`)
	must(t, err, "current findings")
	_, err = f.store.db.Exec(`INSERT INTO project_delivery_reviews SELECT 'later-timeout',task_id,run_id,'failed',selection_json,baseline_json,run_revision,graph_hash,'[]','context deadline exceeded',notified,updated_at FROM project_delivery_reviews WHERE action_id='review-a'`)
	must(t, err, "later timeout")
	f.request(t, "record_acceptance", ownerFields(t, f, "complete"), false)
}

func TestProjectOwnerDecisionUsesReviewVerdict(t *testing.T) {
	for _, tc := range []struct {
		verdict, findings string
		allow             bool
	}{
		{"pass", `["checked Label"]`, true},
		{"fail", `[]`, false},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			f := ownerFixture(t, "review lacks file evidence")
			_, err := f.store.db.Exec("UPDATE project_delivery_reviews SET findings_json=?", tc.findings)
			must(t, err, "bind observations")
			_, err = f.store.db.Exec("INSERT INTO project_review_verdicts VALUES('review-a',json_object('verdict',?,'version',1))", tc.verdict)
			must(t, err, "bind verdict")
			f.request(t, "record_acceptance", ownerFields(t, f, "complete"), tc.allow)
		})
	}
}
