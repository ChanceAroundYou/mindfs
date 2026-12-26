package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLCProjectCloseout(t *testing.T) {
	var fx *lcDialogActionFixture
	var results = map[string]error{}
	script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		call := func(label, name string, args map[string]any) {
			tool, ok := tools[name]
			if !ok {
				results[label] = fmt.Errorf("tool %s missing", name)
				return
			}
			raw, _ := json.Marshal(args)
			_, results[label] = tool.Handler(ctx, raw)
		}
		task := fx.tasks["task-a"]
		base := func(seq int) map[string]any {
			return map[string]any{"task_id": task, "run_id": "run-closeout", "action_seq": seq}
		}
		a := base(0)
		a["task_id"] = fx.tasks["task-b"]
		call("wrong task", "project_archive_task", a)
		a = base(0)
		a["run_id"] = "old-run"
		call("old run", "project_complete_task", a)
		a = base(0)
		a["summary"] = "done"
		call("no evidence", "project_complete_task", a)
		call("nonterminal archive", "project_archive_task", base(0))
		a = base(1)
		a["items"] = []any{map[string]any{"text": "only a claim", "evidence_class": "self_report"}}
		call("self report", "project_record_acceptance", a)
		a = base(9)
		a["items"] = []any{map[string]any{"text": "missing artifact", "evidence_class": "artifact", "evidence_ref": "missing.txt"}}
		call("missing artifact registration", "project_record_acceptance", a)
		a = base(10)
		a["summary"] = "not verified"
		call("missing artifact completion", "project_complete_task", a)
		a = base(1)
		a["items"] = []any{map[string]any{"text": "artifact", "evidence_class": "artifact", "evidence_ref": "result.txt"}}
		call("acceptance", "project_record_acceptance", a)
		call("acceptance replay", "project_record_acceptance", a)
		a = base(2)
		a["summary"] = "verified result"
		call("complete", "project_complete_task", a)
		call("complete replay", "project_complete_task", a)
		call("archive", "project_archive_task", base(3))
		call("archive replay", "project_archive_task", base(3))
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
	fx = newLCDialogActionFixture(t, "proj_closeout", script)
	fx.switchTaskToProject(t, "task-a")
	fx.registerPilot(t, "task-a", 2)
	ctx := context.Background()
	graph := wfDef(wfNode("build", NodeKindAgent))
	graph.Completion = nodeDoneContract()
	run := &Runflow{ID: "run-closeout", TaskID: fx.tasks["task-a"], Revision: 1, Graph: graph}
	must(t, fx.store.CreateRunflowAndSetEngine(ctx, run), "create run")
	must(t, fx.store.UpsertRunflowNode(ctx, RunflowNode{ID: "node-closeout", RunID: run.ID, NodeID: "build", Status: RunflowNodeSuccess, Output: map[string]any{"outcome": "done"}}), "node evidence")
	must(t, os.WriteFile(filepath.Join(fx.store.root.RootPath, "result.txt"), []byte("result"), 0600), "artifact")
	fx.postAndServe(t, "closeout", "检查并完成")
	for _, label := range []string{"wrong task", "old run", "no evidence", "nonterminal archive", "self report", "missing artifact completion"} {
		if results[label] == nil {
			t.Errorf("%s should be rejected", label)
		}
	}
	for _, label := range []string{"missing artifact registration", "acceptance", "acceptance replay", "complete", "complete replay", "archive", "archive replay"} {
		if results[label] != nil {
			t.Errorf("%s: %v", label, results[label])
		}
	}
	task, err := fx.store.GetTask(ctx, fx.tasks["task-a"])
	must(t, err, "task")
	if task.Status != StatusSuccess || task.ArchivedAt == "" {
		t.Errorf("task status=%s archived=%q", task.Status, task.ArchivedAt)
	}
	t.Run("revocation and stale generation", func(t *testing.T) {
		for _, mode := range []string{"revoke", "generation"} {
			t.Run(mode, func(t *testing.T) {
				var fx *lcDialogActionFixture
				var callErr error
				script := func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
					if mode == "revoke" {
						_ = fx.svc.SetProjectDialogActionPilot(nil)
					} else {
						p := fx.svc.projectDialogActionPilot(fx.rootID)
						p.CutoverGeneration++
					}
					for _, tool := range req.Tools {
						if tool.Name == "project_archive_task" {
							raw, _ := json.Marshal(map[string]any{"action_seq": 0, "task_id": fx.tasks["task-a"], "run_id": "r"})
							_, callErr = tool.Handler(ctx, raw)
							return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
						}
					}
					callErr = fmt.Errorf("tool missing")
					return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
				}
				fx = newLCDialogActionFixture(t, "proj_closeout_"+mode, script)
				fx.switchTaskToProject(t, "task-a")
				fx.registerPilot(t, "task-a", 2)
				before := fx.mustActionState(t)
				fx.postAndServe(t, "stale", "查看")
				if callErr == nil {
					t.Fatal("stale pilot allowed")
				}
				if after := fx.mustActionState(t); after != before {
					t.Fatalf("stale call wrote action state: before=%+v after=%+v", before, after)
				}
			})
		}
	})

}
