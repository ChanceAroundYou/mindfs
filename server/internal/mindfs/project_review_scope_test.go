package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectReviewScopeAndReuse(t *testing.T) {
	for _, mode := range []string{"complete", "extend", "partial", "dependency", "attempt", "requirements", "retry"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newLCCloseout(t)
			dir := f.store.root.RootPath
			git := func(args ...string) {
				t.Helper()
				if b, e := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); e != nil {
					t.Fatalf("git %v: %s %v", args, b, e)
				}
			}
			write := func(name, s string) {
				t.Helper()
				must(t, os.WriteFile(filepath.Join(dir, name), []byte(s), 0600), "write")
			}
			git("init")
			git("config", "user.name", "test")
			git("config", "user.email", "test@example.invalid")
			write("dep.txt", "abc依赖")
			write("other.txt", "original")
			git("add", "result.txt", "dep.txt", "other.txt")
			git("commit", "-m", "initial")
			id := f.tasks["task-a"]
			f.svc.ProjectReviewAllowed = func(RouterSelection) bool { return true }
			sel := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
			args := map[string]any{"reviewer": sel, "delivery_files": []string{"result.txt"}, "dependency_files": []string{"dep.txt"}}
			if mode == "extend" {
				args["delivery_files"] = []string{"result.txt", "dep.txt"}
				delete(args, "dependency_files")
				_, err := f.store.ReplaceAcceptanceItems(ctx, id, f.runID, []AcceptanceItemInput{{Text: "manual", EvidenceClass: AcceptanceArtifact, EvidenceRef: "result.txt"}})
				must(t, err, "old item")
			}
			if mode == "requirements" {
				run, _, err := f.svc.runflowForTask(ctx, f.store, id)
				must(t, err, "run")
				run.Graph.Completion.Requirements = append(run.Graph.Completion.Requirements, CompletionRequirement{Kind: CompletionKindFileExists, Path: "other.txt"})
				task, err := f.store.GetTask(ctx, id)
				must(t, err, "task")
				var a projectCloseoutArgs
				raw, _ := json.Marshal(args)
				must(t, json.Unmarshal(raw, &a), "args")
				if _, err = projectExtraStamp(ctx, f.svc, f.store, "review", task, run, a); err == nil || !strings.Contains(err.Error(), "other.txt") {
					t.Fatalf("missing required delivery accepted: %v", err)
				}
				return
			}
			ask := f.request(t, "review", args, true)
			write("other.txt", "irrelevant")
			git("add", "other.txt")
			git("commit", "-m", "unrelated")
			f.next = func(ctx context.Context, r RouterAgentRequest) error { return nil }
			f.svc.mu.Lock()
			agent := f.svc.routerAgent
			f.svc.mu.Unlock()
			f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
				for _, path := range []string{"result.txt", "dep.txt"} {
					if (mode == "partial" || mode == "retry") && path == "dep.txt" {
						continue
					}
					for offset := 0; ; {
						raw, _ := json.Marshal(map[string]any{"path": path, "offset": offset, "max_bytes": 4})
						out, err := req.Tools[0].Handler(ctx, raw)
						if err != nil {
							t.Errorf("read %s: %v", path, err)
							break
						}
						var page struct {
							Next      int `json:"next_offset"`
							Truncated bool
						}
						if json.Unmarshal([]byte(out), &page) != nil || page.Next <= offset {
							t.Errorf("bad page: %s", out)
							break
						}
						if !page.Truncated {
							break
						}
						offset = page.Next
					}
				}
				return `{"verdict":"pass","findings":["verified result.txt"],"missing":[]}`
			}})
			f.approve(t, ask)
			var review ProjectDeliveryReview
			for deadline := time.Now().Add(45 * time.Second); ; {
				var err error
				review, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, err, "status")
				if review.Status != "running" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			f.svc.SetRouterAgent(agent)
			if mode == "partial" || mode == "retry" {
				if review.Status != "failed" || !strings.Contains(review.Error, "dep.txt") {
					t.Fatalf("partial: %+v", review)
				}
				if mode == "retry" {
					args["retry_of"] = review.ActionID
					f.request(t, "review", args, true)
				}
				return
			}
			if review.Status != "passed" {
				t.Fatalf("review: %+v", review)
			}
			write("other.txt", "unrelated dirty")
			if mode == "attempt" {
				_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET execution_gen=execution_gen+1 WHERE run_id=?", f.runID)
				must(t, err, "new attempt")
				f.request(t, "complete_task", map[string]any{"summary": "done"}, false)
				return
			}
			if mode == "dependency" {
				write("dep.txt", "changed")
				f.request(t, "complete_task", map[string]any{"summary": "done"}, false)
				return
			}
			f.next = func(ctx context.Context, r RouterAgentRequest) error {
				args["task_id"] = id
				args["run_id"] = f.runID
				args["action_seq"] = 0
				raw, _ := json.Marshal(args)
				for _, tool := range r.Tools {
					if tool.Name == "project_review" {
						reply, err := tool.Handler(ctx, raw)
						if err != nil || !strings.Contains(reply, "review_reused") || !strings.Contains(reply, review.ActionID) {
							t.Errorf("duplicate: %q %v", reply, err)
						}
						return nil
					}
				}
				t.Error("missing review")
				return nil
			}
			f.postAndServe(t, "reuse", "继续验收")
			f.request(t, "record_acceptance", lcEvidence("dep.txt"), false)
			done := f.request(t, "complete_task", map[string]any{"summary": "done"}, true)
			items, err := f.store.ListAcceptanceItems(ctx, id, f.runID)
			if mode == "extend" {
				if err != nil || len(items) != 1 {
					t.Fatal("premature change")
				}
				f.approve(t, done)
				items, err = f.store.ListAcceptanceItems(ctx, id, f.runID)
				if err != nil || len(items) != 2 || items[0].Text != "manual" || items[1].EvidenceRef != "dep.txt" {
					t.Fatalf("wrong extension %+v %v", items, err)
				}
				return
			}
			if err != nil || len(items) != 0 {
				t.Fatal("wrote before approval")
			}
			f.approve(t, done)
			items, err = f.store.ListAcceptanceItems(ctx, id, f.runID)
			if err != nil || len(items) != 1 || items[0].EvidenceRef != "result.txt" {
				t.Fatalf("expected delivery only: %+v %v", items, err)
			}
		})
	}
}

func TestProjectReviewReceiptStopsRepeatedWork(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	must(t, projectReviewSchema(ctx, f.store), "schema")
	selection := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
	id := f.tasks["task-a"]
	a := projectCloseoutArgs{TaskID: id, RunID: f.runID, Reviewer: &selection}
	sel, _ := json.Marshal(selection)
	baseline := ProjectDeliveryBaseline{Git: true, Commit: "commit", Inputs: "original"}
	raw, _ := json.Marshal(baseline)
	stamp, _ := json.Marshal(projectReviewSnapshot{1, "graph", baseline})
	_, err := f.store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,updated_at) VALUES('old',?,?,'running',?,?,1,'graph',?)`, id, f.runID, string(sel), string(raw), time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano))
	must(t, err, "receipt")
	key := f.rootID + "\x00old"
	runningProjectDeliveryReviews.Store(key, struct{}{})
	t.Cleanup(func() { runningProjectDeliveryReviews.Delete(key) })
	for _, state := range []string{"running", "unknown", "failed", "passed"} {
		if state == "unknown" {
			runningProjectDeliveryReviews.Delete(key)
		}
		if state == "failed" || state == "passed" {
			_, err = f.store.db.ExecContext(ctx, "UPDATE project_delivery_reviews SET status=? WHERE action_id='old'", state)
			must(t, err, "status")
		}
		result, err := projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp))
		if err != nil {
			t.Fatalf("%s %v", state, err)
		}
		if state == "unknown" || state == "failed" {
			if result != "" {
				t.Fatalf("new explicit review blocked after %s: %s", state, result)
			}
		} else if !strings.Contains(result, `"action_id":"old"`) || !strings.Contains(result, `"status":"`+state+`"`) {
			t.Fatalf("%s %s", state, result)
		}
	}
	changed := strings.Replace(string(stamp), "original", "another", 1)
	if result, err := projectPriorReview(ctx, f.svc, f.rootID, a, changed); err != nil || result != "" {
		t.Fatalf("new requirement blocked: %s %v", result, err)
	}
	a.RetryOf = "old"
	if _, err := projectPriorReview(ctx, f.svc, f.rootID, a, string(stamp)); err == nil {
		t.Fatal("allowed retry of a passed review")
	}
}
