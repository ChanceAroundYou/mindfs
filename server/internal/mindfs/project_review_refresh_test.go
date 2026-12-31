package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func inspectRepairReview(t *testing.T, svc *Service, store *TaskStore, task string) map[string]any {
	t.Helper()
	turn := &ProjectContextTurn{RootID: store.root.ID, holder: &RouterService{service: svc}}
	out := map[string]any{}
	_, err := projectTurnEvidence(t.Context(), turn, store, "review", task, 0, out)
	must(t, err, "inspect review")
	return out
}

func checkBlockedReview(t *testing.T, out map[string]any, reason string) {
	t.Helper()
	if out["repair_source"] != nil || out["repair_blocked_reason"] != reason || out["repair_next"] == nil {
		t.Errorf("want %s and next step, got reason=%v next=%v source=%v", reason, out["repair_blocked_reason"], out["repair_next"], out["repair_source"])
	}
}

func TestProjectReviewRefreshOwner(t *testing.T) {
	ctx := t.Context()
	f := ownerFixture(t, "")
	id := f.tasks["task-a"]
	sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	raw, _ := json.Marshal(sel)
	_, err := f.store.db.Exec("UPDATE project_delivery_reviews SET selection_json=? WHERE action_id='review-a'", string(raw))
	must(t, err, "bind reviewer")
	f.approve(t, f.request(t, "record_acceptance", ownerFields(t, f, "repair"), true))
	out := inspectRepairReview(t, f.svc, f.store, id)
	if out["recovery"].(ProjectAcceptanceRecovery).State != "owner_repair" {
		t.Fatal("missing owner repair")
	}
	prior, err := lastOwnerReceipt(ctx, f.store, id, f.runID)
	must(t, err, "owner receipt")
	if out["repair_source"] != (projectRepairSource{Kind: "owner_repair", ID: prior.action}) {
		t.Fatalf("owner source: %v", out)
	}
	r := out["review"].(ProjectDeliveryReview)
	r.Baseline.Root = f.store.root.RootPath
	stamp, _ := json.Marshal(projectReviewSnapshot{r.RunRevision, r.GraphHash, r.Baseline})
	a := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &sel}
	reply, err := projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp))
	must(t, err, "prior review")
	if reply != "" {
		t.Errorf("owner repair blocked by %s", reply)
	}
	f.svc.ProjectReviewAllowed = func(got RouterSelection) bool { return got == sel }
	ask := f.request(t, "review", map[string]any{"reviewer": sel, "delivery_files": []string{"main.go", "report.md"}}, true)
	originalAgent := f.svc.routerAgent
	var calls atomic.Int32
	f.svc.SetRouterAgent(&defectSchemaAgent{test: func(ctx context.Context, req RouterAgentRequest) string {
		calls.Add(1)
		if !req.ReadOnly {
			t.Error("review must be read-only")
		}
		for _, file := range []string{"main.go", "report.md"} {
			b, _ := json.Marshal(map[string]string{"path": file})
			if _, err := req.Tools[0].Handler(ctx, b); err != nil {
				t.Error(err)
			}
		}
		return `{"verdict":"fail","findings":["wrong label"],"missing":[],"evidence_missing":[],"defect":{"requirement":"将 Label 的返回值设为 red","path":"main.go","actual":"func Label() string { return \"blue\" }","reason":"expected red"}}`
	}})
	f.approve(t, ask)
	for until := time.Now().Add(10 * time.Second); ; {
		r, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
		must(t, err, "refreshed review")
		if r.Status != "running" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A prior owner dispatch must not hide a newer, independently verified defect.
	_, err = f.store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: f.runID, Type: projectCorrectionFactEvent, CreatedAt: time.Now().Add(-time.Hour),
		Payload: map[string]any{"source_id": prior.action, "source_kind": "owner_repair",
			"project_repair_fact": "owner_repair:" + projectPayloadHash(r.Baseline.Commit)},
	})
	must(t, err, "earlier owner repair")
	out = inspectRepairReview(t, f.svc, f.store, id)
	src := projectRepairSource{Kind: "review_defect", ID: r.ActionID}
	if out["repair_source"] != src || src.ID == "review-a" || calls.Load() != 1 {
		t.Fatalf("review=%+v source=%v reason=%v calls=%d", r, out["repair_source"], out["repair_blocked_reason"], calls.Load())
	}
	f.svc.SetRouterAgent(originalAgent)
	assertApprovedReviewRepair(t, f, src)
	reply, err = projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp))
	must(t, err, "consumed prior")
	if !strings.Contains(reply, "review_reused") {
		t.Fatalf("consumed refresh repeated: %s", reply)
	}
}

func assertApprovedReviewRepair(t *testing.T, f *lcCloseoutFixture, src projectRepairSource) {
	t.Helper()
	ctx, id := t.Context(), f.tasks["task-a"]
	fields := map[string]any{"node_run_id": "node-closeout", "instruction": "将 Label 的返回值修正为 red"}
	fields["repair_source"] = projectRepairSource{Kind: src.Kind, ID: "not-the-current-source"}
	f.request(t, "request_repair", fields, false)
	delete(fields, "repair_source")
	delete(fields, "node_run_id")
	repair := f.request(t, "request_repair", fields, true)
	snap, err := loadProjectActionSnapshot(ctx, f.store, repair.DecisionID)
	must(t, err, "repair snapshot")
	var proposal projectCloseoutProposal
	must(t, json.Unmarshal([]byte(snap.Payload), &proposal), "repair proposal")
	if proposal.Args.RepairSource == nil || *proposal.Args.RepairSource != src || proposal.Args.NodeRunID != "node-closeout" {
		t.Fatalf("unexpected repair defaults: %+v", proposal.Args)
	}
	before, err := f.store.RunflowNodeByID(ctx, "node-closeout")
	must(t, err, "before approval")
	if before.Status != RunflowNodeSuccess {
		t.Fatal("repair before approval")
	}
	f.svc.workflowDrives = map[string]*workflowDrive{workflowDriveKey(f.rootID, id): {done: make(chan struct{})}}
	defer func() { f.svc.workflowDrives = nil }()
	f.approve(t, repair)
	after, err := f.store.RunflowNodeByID(ctx, before.ID)
	must(t, err, "after approval")
	if after.ExecutionGen != before.ExecutionGen+1 || after.RunID != before.RunID || after.Input["project_correction"] != fields["instruction"] {
		t.Fatalf("repair: %+v", after)
	}
	checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "consumed")
	var count int
	must(t, f.store.db.QueryRow(`SELECT count(*) FROM runflow_events WHERE type=? AND run_id=? AND json_extract(payload_json,'$.source_id')=?`, projectCorrectionFactEvent, f.runID, src.ID).Scan(&count), "fact")
	if count != 1 {
		t.Fatalf("facts: %d", count)
	}

}

func TestProjectReviewRefreshOnce(t *testing.T) {
	ctx := t.Context()
	f := recoveryFixture(t, "failed", "review did not pass", true)
	id := f.tasks["task-a"]
	_, err := f.store.db.Exec(`UPDATE project_delivery_reviews SET findings_json='["defect: result.txt fake line"]' WHERE action_id='review-original'`)
	must(t, err, "legacy findings")
	out := inspectRepairReview(t, f.svc, f.store, id)
	if out["recovery"].(ProjectAcceptanceRecovery).State != "review_not_passed" {
		t.Fatal("missing negative review")
	}
	checkBlockedReview(t, out, "legacy_unstructured")
	r := out["review"].(ProjectDeliveryReview)
	r.Baseline.Root = f.store.root.RootPath
	stamp, _ := json.Marshal(projectReviewSnapshot{r.RunRevision, r.GraphHash, r.Baseline})
	a := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &r.Selection}
	prior := func() string {
		reply, e := projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp))
		must(t, e, "prior review")
		return reply
	}
	if prior() != "" {
		t.Fatal("legacy review blocked")
	}
	var calls atomic.Int32
	f.svc.SetRouterAgent(&defectSchemaAgent{test: func(ctx context.Context, req RouterAgentRequest) string {
		calls.Add(1)
		if !req.ReadOnly {
			t.Error("writable review")
		}
		if _, e := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); e != nil {
			t.Error(e)
		}
		return `{"verdict":"uncertain","findings":["unconfirmed"],"missing":["log"],"evidence_missing":["log"],"defect":null}`
	}})
	start := func(i int) error {
		return f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, fmt.Sprintf("refresh-%d", i), r.Selection, r.Baseline)
	}
	done := make(chan error, 4)
	for i := range 4 {
		go func() { done <- start(i) }()
	}
	for range 4 {
		if e := <-done; e != nil && !errors.Is(e, ErrProjectActionSubmitConflict) {
			t.Fatal(e)
		}
	}
	for until := time.Now().Add(10 * time.Second); ; {
		var running int
		must(t, f.store.db.QueryRow("SELECT count(*) FROM project_delivery_reviews WHERE status='running'").Scan(&running), "running")
		if running == 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() != 1 {
		t.Errorf("review calls=%d want 1", calls.Load())
	}
	checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "mixed_evidence")
	if reply := prior(); !strings.Contains(reply, "review_reused") {
		t.Errorf("same version can loop: %q", reply)
	}
	if err := start(5); !errors.Is(err, ErrProjectActionSubmitConflict) {
		t.Errorf("late duplicate: %v", err)
	}
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "current run")
	nodes, err := f.store.ListRunflowNodes(ctx, run.ID)
	must(t, err, "nodes")
	if err := preflightProjectRepairFact(ctx, f.store, run, nodes[0], nil); err == nil {
		t.Error("mixed findings authorized a source-free repair")
	}
	_, err = f.store.db.Exec("UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE run_id=?", run.ID)
	must(t, err, "change attempt")
	checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "stale_version")
	a.DeliveryFiles = []string{"result.txt"}
	_, _, newStamp, err := checkProjectCloseout(ctx, f.svc, f.store, f.rootID, "review", a)
	must(t, err, "new stamp")
	if reply, err := projectPriorReview(ctx, f.svc, f.rootID, a, newStamp); err != nil || reply != "" {
		t.Fatalf("new version blocked: %s %v", reply, err)
	}
}

func TestProjectReviewRefreshNoDefect(t *testing.T) {
	for _, tc := range []struct{ name, output, want string }{
		{"malformed", "not JSON", "refresh_failed"},
		{"free text", `{"verdict":"fail","findings":["defect in result.txt"],"missing":[],"evidence_missing":[],"defect":null}`, "no_verified_defect"},
		{"pure missing", `{"verdict":"uncertain","findings":[],"missing":["log"],"evidence_missing":["log"],"defect":null}`, "review_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := recoveryFixture(t, "failed", "review did not pass", true)
			id := f.tasks["task-a"]
			_, err := f.store.db.Exec(`INSERT INTO project_review_verdicts VALUES('review-original','{"verdict":"fail"}')`)
			must(t, err, "legacy verdict only")
			checkBlockedReview(t, inspectRepairReview(t, f.svc, f.store, id), "legacy_unstructured")
			r, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
			must(t, err, "legacy")
			f.svc.SetRouterAgent(&defectSchemaAgent{test: func(ctx context.Context, req RouterAgentRequest) string {
				if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); err != nil {
					t.Error(err)
				}
				return tc.output
			}})
			must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, "new", r.Selection, r.Baseline), "refresh")
			for until := time.Now().Add(10 * time.Second); ; {
				current, err := f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, err, "current")
				if current.Status != "running" {
					break
				}
				if time.Now().After(until) {
					t.Fatal("timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			out := inspectRepairReview(t, f.svc, f.store, id)
			if tc.want == "review_missing" {
				if out["repair_source"] != (projectRepairSource{Kind: tc.want, ID: "new"}) {
					t.Fatalf("missing source %v", out["repair_source"])
				}
			} else {
				checkBlockedReview(t, out, tc.want)
			}
			stamp, _ := json.Marshal(projectReviewSnapshot{r.RunRevision, r.GraphHash, r.Baseline})
			a := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &r.Selection}
			reply, err := projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp))
			must(t, err, "reuse")
			if tc.want == "refresh_failed" {
				if reply != "" {
					t.Fatalf("technical failure reused: %s", reply)
				}
				prev, refresh, err := reviewLaunchGuard(ctx, f.store, id, f.runID, "next", projectReviewSnapshot{r.RunRevision, r.GraphHash, r.Baseline}, "")
				if err != nil || prev != "new" || refresh {
					t.Fatalf("technical retry: %q %t %v", prev, refresh, err)
				}
			} else if !strings.Contains(reply, "review_reused") {
				t.Fatal("refresh loop")
			}
			var raw string
			must(t, f.store.db.QueryRow("SELECT verdict_json FROM project_review_verdicts WHERE action_id='review-original'").Scan(&raw), "original")
			if raw != `{"verdict":"fail"}` {
				t.Fatalf("changed original %s", raw)
			}
		})
	}
}
