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

func TestProjectReviewWorkerSummaryDoesNotReplaceRequiredReport(t *testing.T) {
	for _, mode := range []string{"missing", "unread", "read"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f := newLCCloseout(t)
			dir, id := f.store.root.RootPath, f.tasks["task-a"]
			git := func(args ...string) {
				t.Helper()
				out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
			}
			git("init")
			git("config", "user.name", "test")
			git("config", "user.email", "test@example.invalid")
			must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/*\n!result.txt\n!report.md\n!.gitignore\n"), 0600), "ignore fixture state")
			if mode != "missing" {
				must(t, os.WriteFile(filepath.Join(dir, "report.md"), []byte("formal verification report\n"), 0600), "report")
			}
			git("add", ".gitignore", "result.txt")
			if mode != "missing" {
				git("add", "report.md")
			}
			git("commit", "-m", "delivery")
			graph := BuiltinWorkflowDefinition()
			graph.Nodes[0].ID = "build"
			graph.Completion = &CompletionContract{Requirements: []CompletionRequirement{{Kind: CompletionKindFileExists, Path: "report.md"}}}
			graphJSON, err := json.Marshal(graph)
			must(t, err, "graph")
			_, err = f.store.db.ExecContext(ctx, `UPDATE runflows SET workflow_id=?,graph_json=?,graph_hash=? WHERE id=?`, WorkflowBuiltInID, string(graphJSON), WorkflowGraphHash(graph), f.runID)
			must(t, err, "set fixture graph")
			must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-closeout", RunID: f.runID, NodeID: "build", Status: RunflowNodeSuccess, Output: map[string]any{"outcome": "done", "summary": "工作已完成，已核验"}}), "worker summary")
			_, err = f.store.db.ExecContext(ctx, `INSERT INTO task_events(id,task_id,type,payload_json,created_at) VALUES(?,?,'task_created',?,?)`, "report-origin", id, `{"input":"交付 result.txt，并随成果提交正式报告文件 report.md","project_split":{"goal":"交付成果和正式报告文件 report.md"}}`, time.Now().UTC().Format(time.RFC3339Nano))
			must(t, err, "requirements")
			task, err := f.store.GetTask(ctx, id)
			must(t, err, "task")
			run, _, err := f.svc.runflowForTask(ctx, f.store, id)
			must(t, err, "run")
			if _, err := projectReviewBaseline(ctx, dir, task, run, projectCloseoutArgs{DeliveryFiles: []string{"result.txt"}}); err == nil || !strings.Contains(err.Error(), "report.md") {
				t.Fatalf("scoped review omitted required report: %v", err)
			}
			if mode == "missing" {
				if _, err := projectReviewBaseline(ctx, dir, task, run, projectCloseoutArgs{DeliveryFiles: []string{"result.txt", "report.md"}}); err == nil {
					t.Fatal("missing report accepted into scope")
				}
			}
			base, err := CaptureProjectDeliveryBaseline(ctx, dir)
			must(t, err, "baseline")
			base.Inputs, err = projectReviewInputs(ctx, f.store, task, run)
			must(t, err, "inputs")
			calls := make(chan string, 1)
			f.svc.SetRouterAgent(&codexVerifierAgent{testTurn: func(req RouterAgentRequest) string {
				calls <- req.Prompt
				if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"result.txt"}`)); err != nil {
					t.Errorf("read result: %v", err)
				}
				if mode == "read" {
					if _, err := req.Tools[0].Handler(ctx, json.RawMessage(`{"path":"report.md"}`)); err != nil {
						t.Errorf("read report: %v", err)
					}
				}
				return `{"verdict":"pass","findings":["result.txt checked"],"missing":[]}`
			}})
			selection := RouterSelection{Agent: "codex", Model: "test-luna", Effort: "high"}
			must(t, f.svc.StartProjectDeliveryReview(ctx, f.rootID, id, f.runID, "report-review", selection, base), "start review")
			var review ProjectDeliveryReview
			for deadline := time.Now().Add(30 * time.Second); ; {
				review, err = f.svc.ProjectDeliveryReviewStatus(ctx, f.rootID, id, f.runID)
				must(t, err, "review status")
				if review.Status != "running" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("review timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			var prompt string
			select {
			case prompt = <-calls:
			default:
				t.Fatalf("reviewer was not invoked: %+v", review)
			}
			if !strings.Contains(prompt, "工作已完成，已核验") || !strings.Contains(prompt, "report.md") {
				t.Fatalf("missing report or worker summary in prompt: %s", prompt)
			}
			if mode == "read" {
				if review.Status != "passed" {
					t.Fatalf("read report rejected: %+v", review)
				}
			} else if review.Status != "failed" || !strings.Contains(review.Error, "report.md") {
				t.Fatalf("missing/unread report accepted or wrong failure: %+v", review)
			}
		})
	}
}
