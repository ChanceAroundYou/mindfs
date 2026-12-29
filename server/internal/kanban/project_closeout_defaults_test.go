package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestCloseoutDefaultsReplayAfterBindingChange(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic_seq_%v", automatic), func(t *testing.T) {
			f := newLCCloseout(t)
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				args := map[string]any{"task": f.tasks["task-a"], "items": []any{map[string]any{"text": "artifact", "evidence_class": "artifact", "evidence_ref": "result.txt"}}}
				if !automatic {
					args["action_seq"] = 12
				}
				raw, _ := json.Marshal(args)
				for _, tool := range req.Tools {
					if tool.Name != "project_record_acceptance" {
						continue
					}
					first, err := tool.Handler(ctx, raw)
					if err != nil {
						return err
					}
					if err := f.store.CreateRunflowAndSetEngine(ctx, &Runflow{ID: "run-replacement", TaskID: f.tasks["task-a"], Revision: 1, Graph: wfDef(wfNode("other", NodeKindAgent))}); err != nil {
						return err
					}
					second, err := tool.Handler(ctx, raw)
					if err != nil || first != second {
						return fmt.Errorf("replay changed: %s / %s: %v", first, second, err)
					}
					if !automatic {
						args["items"] = []any{map[string]any{"text": "changed", "evidence_class": "artifact", "evidence_ref": "result.txt"}}
						changed, _ := json.Marshal(args)
						if _, err := tool.Handler(ctx, changed); err == nil {
							return fmt.Errorf("changed proposal accepted")
						}
					}
					return nil
				}
				return fmt.Errorf("tool missing")
			}
			f.postAndServe(t, "defaults-replay", "处理当前工作")
		})
	}
}

func TestCloseoutDefaultsRejectAmbiguousAgent(t *testing.T) {
	f := newLCCloseout(t)
	ctx, id := t.Context(), f.tasks["task-a"]
	run := &Runflow{ID: "two-agents", TaskID: id, Revision: 1, Graph: wfDef(wfNode("first", NodeKindAgent), wfNode("second", NodeKindAgent))}
	must(t, f.store.CreateRunflowAndSetEngine(ctx, run), "replace with two agents")
	for _, name := range []string{"first", "second"} {
		must(t, f.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-" + name, RunID: run.ID, NodeID: name, Status: RunflowNodeSuccess}), "add agent")
	}
	a := projectCloseoutArgs{TaskID: id, RunID: run.ID}
	if err := applyCloseoutDefaults(ctx, f.svc, f.store, "request_repair", &a); err == nil || a.NodeRunID != "" {
		t.Fatalf("implicitly selected an ambiguous agent: %+v", a)
	}
}

func TestProjectPendingRepairScopedToOwner(t *testing.T) {
	f := newLCCloseout(t)
	a := f.request(t, "request_repair", map[string]any{"instruction": "核对产物后修正"}, true)
	task, err := f.store.GetTask(t.Context(), a.TaskID)
	must(t, err, "read task")
	for user, want := range map[string]bool{a.UserID: true, "unrelated-account": false} {
		progress := projectTaskExecutionSummaries(t.Context(), f.store, []Task{task}, user)[task.ID]
		if progress == nil || (progress["pending_action"] == true) != want {
			t.Fatalf("pending repair for %q: %+v", user, progress)
		}
	}
}
