package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProjectCloseoutDiagnosis(t *testing.T) {
	ctx := t.Context()
	store, _, run, _ := newWorkflowCommentFixture(t, "diagnosis-task", "diagnosis-run", agentGraph("worker"))
	card, err := readAcceptanceTask(ctx, store, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	call := func() map[string]any {
		t.Helper()
		out := map[string]any{}
		if err := projectCloseoutDiagnosis(ctx, nil, store, card, run, out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	initial := call()
	if initial["review"].(map[string]any)["state"] != "not_requested" {
		t.Fatalf("initial: %#v", initial)
	}
	other := *run
	other.TaskID = "other"
	if err := projectCloseoutDiagnosis(ctx, nil, store, card, &other, map[string]any{}); err == nil {
		t.Fatal("cross-card run accepted")
	}
	if err := projectReviewSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,findings_json,error,updated_at) VALUES('diagnosis-review',?,?,'failed','{}','{}',?,?, '[]','review lacks file evidence',?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_review_evidence_missing VALUES('diagnosis-review',?,?,?,?)`, run.TaskID, run.ID, `["secret evidence"]`, now)
	if err != nil {
		t.Fatal(err)
	}
	before := call()
	if before["classification"] != "evidence_missing" || before["missing_evidence"].(map[string]any)["consumed"] != false {
		t.Fatalf("missing: %#v", before)
	}
	encoded, _ := json.Marshal(before)
	if strings.Contains(string(encoded), "secret evidence") {
		t.Fatal("raw evidence leaked")
	}
	// A prior supplement for another gap, including a legacy receipt without
	// a fact identity, must not consume the current verified gap.
	for _, fact := range []string{"", "review_missing:" + projectPayloadHash(`["other evidence"]`)} {
		_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"category": "evidence_missing", "project_repair_fact": fact}, CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := call()["missing_evidence"].(map[string]any)["consumed"]; got != false {
		t.Fatalf("different gap consumed: %v", got)
	}
	_, err = store.AppendRunflowEvent(ctx, RunflowEvent{RunID: run.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"category": "evidence_missing", "project_repair_fact": "review_missing:" + projectPayloadHash(`["secret evidence"]`)}, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	after := call()
	if after["missing_evidence"].(map[string]any)["consumed"] != true {
		t.Fatalf("consumption: %#v", after)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_delivery_reviews SET status='passed' WHERE action_id='diagnosis-review'`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `DELETE FROM project_review_evidence_missing WHERE action_id='diagnosis-review'`)
	if err != nil {
		t.Fatal(err)
	}
	passed := call()
	if passed["state"] == "completed" || passed["classification"] != "review_recorded" {
		t.Fatalf("passed treated as completion: %#v", passed)
	}
	// The same fact in a later run of this task stays consumed.
	run.NodeStates = map[string]string{"worker": RunflowNodeSuccess}
	must(t, store.SaveRunflow(ctx, run), "finish original run")
	run = &Runflow{ID: "diagnosis-next", TaskID: card.ID, Revision: 1, Graph: agentGraph("worker")}
	if err = store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_delivery_reviews(action_id,task_id,run_id,status,selection_json,baseline_json,run_revision,graph_hash,findings_json,error,updated_at) VALUES('diagnosis-next-review',?,?,'failed','{}','{}',?,?, '[]','missing',?)`, run.TaskID, run.ID, run.Revision, run.GraphHash, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_review_evidence_missing VALUES('diagnosis-next-review',?,?,?,?)`, run.TaskID, run.ID, `["secret evidence"]`, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := call()["missing_evidence"].(map[string]any)["consumed"]; got != true {
		t.Fatalf("same fact in previous run not consumed: %v", got)
	}
}

func TestProjectCloseoutDiagnosisTool(t *testing.T) {
	f := ownerFixture(t, "context deadline exceeded")
	for i := 0; i < 22; i++ {
		seedProjectReviewDelivery(t, f, fmt.Sprintf("row-%d", i), 1, time.Minute)
	}
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			call := func(args map[string]any) (map[string]any, error) {
				args["task"] = f.tasks["task-a"]
				raw, _ := json.Marshal(args)
				value, err := tool.Handler(ctx, raw)
				if err != nil {
					return nil, err
				}
				var result map[string]any
				err = json.Unmarshal([]byte(value), &result)
				return result, err
			}
			d, err := call(map[string]any{"view": "diagnosis", "run_id": f.runID})
			if err != nil || d["run_id"] != f.runID || d["state"] != "open" {
				return fmt.Errorf("diagnosis: %v %v", d, err)
			}
			if _, err = call(map[string]any{"view": "diagnosis", "run_id": "stale"}); err == nil {
				return fmt.Errorf("accepted stale run")
			}
			first, err := call(map[string]any{"view": "wake"})
			if err != nil || first["review_next_before"] == nil {
				return fmt.Errorf("first: %v %v", first, err)
			}
			last, err := call(map[string]any{"view": "wake", "review_before": first["review_next_before"]})
			if err != nil || last["review_next_before"] != float64(0) {
				return fmt.Errorf("next: %v %v", last, err)
			}
			return nil
		}
		return fmt.Errorf("missing project_inspect")
	}
	f.postAndServe(t, "inspect-diagnosis", "核对原卡诊断及早期事件")
}
