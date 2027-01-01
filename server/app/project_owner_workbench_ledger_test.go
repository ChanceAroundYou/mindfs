package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/mindfs"
)

// Compare the user's request, node receipt, review, completion and delivery
// using persisted records. This opens only the test's isolated database.
func assertOwnerWorkbenchLedger(t *testing.T, ctx context.Context, store *mindfs.TaskStore, svc *mindfs.Service, main mindfs.ProjectContext, rootPath, taskID, nodeID string, gen int64, runID, sessionKey, commit, requestID, feedbackID, firstCommit, finalPrompt string) {
	t.Helper()
	node, err := store.RunflowNodeByID(ctx, nodeID)
	if err != nil || node.RunID != runID || node.ExecutionGen != gen || node.Status != mindfs.RunflowNodeSuccess || node.Output["commit"] != commit || node.SessionKey == "" || node.SessionKey != sessionKey {
		t.Fatalf("persisted worker receipt: %+v %v", node, err)
	}
	if node.WorktreePath != "" && filepath.Clean(node.WorktreePath) != filepath.Clean(rootPath) {
		t.Fatalf("worker node points outside verified execution root: %s", node.WorktreePath)
	}
	report, _ := node.Output["verification_report"].(string)
	for _, fact := range []string{"git ls-tree --name-only HEAD -- notes.md", "git show HEAD:notes.md", "git status --porcelain --untracked-files=no", commit} {
		if !strings.Contains(report, fact) {
			t.Fatalf("worker verification report missing %q", fact)
		}
	}
	events, err := store.ListEvents(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	var created, archived int
	for _, event := range events {
		var body struct {
			Split struct {
				MessageID string `json:"message_id"`
			} `json:"project_split"`
			Kind  string `json:"kind"`
			RunID string `json:"run_id"`
		}
		if json.Unmarshal([]byte(event.Payload), &body) != nil {
			t.Fatalf("bad event %s", event.ID)
		}
		if event.Type == "task_created" && body.Split.MessageID == requestID {
			created++
		}
		if event.Type == "project_effect" && body.Kind == "archive_task" && body.RunID == runID {
			archived++
		}
	}
	if created != 1 || archived != 1 {
		t.Fatalf("request/task links created=%d archive=%d", created, archived)
	}
	review, err := svc.ProjectDeliveryReviewStatus(ctx, main.RootID, taskID, runID)
	if err != nil || review.Status != "passed" || review.ActionID == "" || review.Baseline.Commit != commit {
		t.Fatalf("review receipt: %+v %v", review, err)
	}
	completion, found, err := store.GetTaskCompletion(ctx, taskID)
	if err != nil || !found || completion.RunID != runID || completion.Status != mindfs.CompletionStatusCompleted || completion.DecisionID == "" {
		t.Fatalf("completion receipt: %+v %t %v", completion, found, err)
	}
	messages, err := svc.ProjectDialogMessages(ctx, main.RootID, main.ProjectID, main.ContextKey)
	if err != nil {
		t.Fatal(err)
	}
	var delivered int
	for _, message := range messages {
		if message.ID == feedbackID && message.Origin == "task_delivery" && message.ReplyToID == requestID && message.State == "processed" {
			delivered++
		}
	}
	if delivered != 1 {
		t.Fatalf("feedback %s is not linked once to request %s", feedbackID, requestID)
	}
	dir := os.Getenv(mindfs.TestTaskDBDirEnv)
	if dir == "" {
		t.Fatal("isolated task database directory is not configured")
	}
	sum := sha256.Sum256([]byte(rootPath))
	dbPath := filepath.Join(dir, "mindfs-tasks-"+hex.EncodeToString(sum[:8]), "mindfs-tasks.db")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if firstCommit != commit {
		var rejected, earlyPass, finalPass int
		err = db.QueryRowContext(ctx, `SELECT
		 COUNT(*) FILTER(WHERE json_extract(baseline_json,'$.commit')=? AND status='failed'),
		 COUNT(*) FILTER(WHERE json_extract(baseline_json,'$.commit')=? AND status='passed'),
		 COUNT(*) FILTER(WHERE json_extract(baseline_json,'$.commit')=? AND status='passed')
		 FROM project_delivery_reviews WHERE task_id=? AND run_id=?`, firstCommit, firstCommit, commit, taskID, runID).Scan(&rejected, &earlyPass, &finalPass)
		if err != nil || rejected < 1 || earlyPass != 0 || finalPass != 1 {
			t.Fatalf("expected rejected first delivery and approved supplement: rejected=%d early_pass=%d final_pass=%d error=%v", rejected, earlyPass, finalPass, err)
		}
		// Tie the second execution to the rejected version and the exact
		// missing-evidence decision. A generic retry cannot satisfy this check.
		var source, action, instruction string
		var repairs int
		err = db.QueryRowContext(ctx, `SELECT COUNT(*),r.action_id,json_extract(e.payload_json,'$.action_id'),json_extract(d.payload_json,'$.Args.instruction')
 FROM runflow_events e
 JOIN project_delivery_reviews r ON r.action_id=json_extract(e.payload_json,'$.source_id') AND r.run_id=e.run_id
 JOIN project_review_evidence_missing m ON m.action_id=r.action_id AND m.run_id=e.run_id AND m.task_id=r.task_id
 JOIN task_events a ON a.task_id=r.task_id AND a.type='project_effect' AND json_extract(a.payload_json,'$.kind')='request_repair'
 AND json_extract(a.payload_json,'$.action_id')=json_extract(e.payload_json,'$.action_id')
 JOIN project_decisions d ON d.project_id=? AND d.kind='project_request_repair'
 AND json_extract(d.payload_json,'$.Args.repair_source.kind')='review_missing'
 AND json_extract(d.payload_json,'$.Args.repair_source.id')=r.action_id
 AND json_extract(d.payload_json,'$.Args.task_id')=r.task_id AND json_extract(d.payload_json,'$.Args.run_id')=e.run_id
 WHERE e.run_id=? AND e.node_run_id=? AND e.type='project_correction_fact'
 AND json_extract(e.payload_json,'$.execution_gen')=? AND json_extract(e.payload_json,'$.source_kind')='review_missing'
 AND r.task_id=? AND r.status='failed' AND json_extract(r.baseline_json,'$.commit')=? AND json_array_length(m.missing_json)>0`,
			main.ProjectID, runID, nodeID, gen, taskID, firstCommit).Scan(&repairs, &source, &action, &instruction)
		if err != nil || repairs != 1 || instruction == "" || !strings.Contains(finalPrompt, instruction) {
			t.Fatalf("missing linked supplement: count=%d instruction delivered=%t error=%v", repairs, instruction != "" && strings.Contains(finalPrompt, instruction), err)
		}
		t.Logf("supplement source=%s action=%s generation=%d", source, action, gen)
		t.Logf("first delivery rejected=%d premature acceptances=%d supplement passed=%d", rejected, earlyPass, finalPass)
	}
	var payload string
	err = db.QueryRowContext(ctx, `SELECT payload_json FROM project_decisions WHERE project_id=? AND decision_id=? AND kind='project_complete_task'`, main.ProjectID, completion.DecisionID).Scan(&payload)
	if err != nil {
		t.Fatal(err)
	}
	var proposal struct {
		Decision, Kind string
		Args           struct {
			TaskID    string `json:"task_id"`
			RunID     string `json:"run_id"`
			ActionSeq *int   `json:"action_seq"`
		} `json:"Args"`
	}
	if json.Unmarshal([]byte(payload), &proposal) != nil || proposal.Decision != completion.DecisionID || proposal.Kind != "complete_task" || proposal.Args.TaskID != taskID || proposal.Args.RunID != runID || proposal.Args.ActionSeq == nil {
		t.Fatalf("completion decision mismatch: %s", payload)
	}
	actionID := mindfs.DeriveProjectActionSubmitID(mindfs.ProjectActionSubmitRequest{RootID: main.RootID, ProjectID: main.ProjectID, ContextKey: mindfs.ProjectTaskContextKey(taskID), DecisionID: proposal.Decision, ActionSeq: *proposal.Args.ActionSeq})
	if feedbackID != "delivery:"+actionID {
		t.Fatalf("feedback %s does not derive from completion action %s", feedbackID, actionID)
	}
	if !strings.HasPrefix(review.ActionID, "pact-") {
		t.Fatalf("invalid review action %q", review.ActionID)
	}
}
