package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectReviewSplitDefect(t *testing.T) {
	const input, latest, goal, other = "动手修复吧", "请继续", "将 Label 的返回值设为 red", "将图标设为 green"
	for _, tc := range []struct{ name, requirement, blocked string }{
		{"goal_only", goal, ""},
		{"other_card", other, "no_verified_defect"},
		{"input_latest", input + "\n" + latest, "no_verified_defect"},
		{"input_goal", input + "\n" + goal, "no_verified_defect"},
		{"goal_latest", goal + "\n" + latest, "no_verified_defect"},
		{"free_text", goal, "no_verified_defect"},
		{"missing", goal, "mixed_evidence"},
		{"evidence_missing", goal, "mixed_evidence"},
		{"missing_on_input", input, "mixed_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			id := f.tasks["task-a"]
			dir := f.store.root.RootPath
			tieredGitDocs(t, dir)
			const actual = `func Label() string { return "blue" }`
			tieredGitCommit(t, dir, "main.go", "package labels\n"+actual+"\n")
			for i, task := range []string{id, f.tasks["task-b"]} {
				g := []string{goal, other}[i]
				raw, _ := json.Marshal(projectReviewOrigin{Input: input, Split: ProjectTaskSplit{MessageID: "shared", Sequence: i + 1, Goal: g}})
				_, err := f.store.db.Exec(`INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?,'task_created',?,?)`, "origin-"+task, task, string(raw), time.Now().UTC().Format(time.RFC3339Nano))
				must(t, err, "split")
			}
			must(t, NewActivityStore(f.store.db).Insert(ctx, &TaskActivity{ID: "latest", TaskID: id, Type: ActivityTypeUserMessage, Role: RoleUser, Body: latest, CreatedAt: time.Now()}), "latest")
			sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
			f.svc.ProjectReviewAllowed = func(got RouterSelection) bool { return got == sel }
			ask := f.request(t, "review", map[string]any{"reviewer": sel, "delivery_files": []string{"main.go"}}, true)
			original := f.svc.routerAgent
			f.svc.SetRouterAgent(&defectSchemaAgent{test: func(ctx context.Context, req RouterAgentRequest) string {
				if !req.ReadOnly || !strings.Contains(req.Prompt, goal) || !strings.Contains(req.Prompt, latest) || strings.Contains(req.Prompt, other) {
					t.Error("wrong review scope")
				}
				if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"main.go"}`)); err != nil {
					t.Error(err)
				}
				defect := map[string]string{"requirement": tc.requirement, "path": "main.go", "actual": actual, "reason": "wrong label"}
				raw, _ := json.Marshal(defect)
				receipt := map[string]any{"verdict": "fail", "findings": []string{string(raw)}, "missing": []string{}, "evidence_missing": []string{}, "defect": defect}
				switch tc.name {
				case "free_text":
					receipt["defect"] = nil
				case "missing", "missing_on_input":
					receipt["missing"] = []string{"report"}
				case "evidence_missing":
					receipt["evidence_missing"] = []string{"report"}
				}
				result, _ := json.Marshal(receipt)
				return string(result)
			}})
			f.approve(t, ask)
			var r ProjectDeliveryReview
			for until := time.Now().Add(10 * time.Second); ; {
				var err error
				r, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, err, "review")
				if r.Status != "running" {
					break
				}
				if time.Now().After(until) {
					t.Fatal("timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if r.Status != "failed" || r.Error != errProjectReviewRejected.Error() {
				t.Fatalf("unexpected verdict: %s %s", r.Status, r.Error)
			}
			f.svc.SetRouterAgent(original)
			out := inspectRepairReview(t, f.svc, f.store, id)
			src := projectRepairSource{Kind: "review_defect", ID: r.ActionID}
			if tc.blocked != "" {
				checkBlockedReview(t, out, tc.blocked)
				var n int
				must(t, f.store.db.QueryRow("SELECT count(*) FROM project_review_defects WHERE action_id=?", r.ActionID).Scan(&n), "defects")
				if n != 0 {
					t.Error("invalid defect persisted")
				}
				return
			}
			if out["repair_source"] != src {
				t.Fatalf("goal-only requirement lost source: %v", out["repair_blocked_reason"])
			}
			checkSplitDefectFence(t, f, src, input+"\n"+latest)
			assertApprovedReviewRepair(t, f, src)
		})
	}
}

// Exercise the writer with a previously verified snapshot. Each simulated
// legacy receipt or changed input exists only in its own rolled-back transaction.
func checkSplitDefectFence(t *testing.T, f *lcCloseoutFixture, src projectRepairSource, joined string) {
	t.Helper()
	ctx, id := t.Context(), f.tasks["task-a"]
	task, err := f.store.GetTask(ctx, id)
	must(t, err, "task")
	run, _, err := f.svc.runflowForTask(ctx, f.store, id)
	must(t, err, "run")
	verified, err := withVerifiedReviewMissing(ctx, f.svc, f.store, task, run, &src)
	must(t, err, "verify baseline")
	for _, tc := range []struct {
		name, query string
		args        []any
	}{
		{"legacy_joined", `UPDATE project_review_defects SET defect_json=json_set(defect_json,'$.requirement',?) WHERE action_id=?`, []any{joined, src.ID}},
		{"legacy_mixed", `UPDATE project_review_verdicts SET verdict_json=json_set(verdict_json,'$.mixed',json('true')) WHERE action_id=?`, []any{src.ID}},
		{"changed_goal", `UPDATE task_events SET payload_json=json_set(payload_json,'$.project_split.goal',json_extract(payload_json,'$.project_split.goal')||'，同时提交报告') WHERE id=?`, []any{"origin-" + id}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := f.store.db.BeginTx(ctx, nil)
			must(t, err, "begin")
			defer tx.Rollback()
			result, err := tx.ExecContext(ctx, tc.query, tc.args...)
			must(t, err, "simulate changed receipt")
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("fixture rows: %d %v", n, err)
			}
			if _, _, err = projectReviewDefectSourceTx(verified, tx, run, src, nil); !errors.Is(err, ErrProjectActionSubmitInvalid) {
				t.Fatalf("invalid source: %v", err)
			}
		})
	}
}
