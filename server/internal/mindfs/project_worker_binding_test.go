package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type changingWorkerReader struct {
	*fakeTranscriptReader
	afterRead func()
}

func (r changingWorkerReader) ReadSessionBlocks(ctx context.Context, root, key string) ([]RouterTranscriptBlock, error) {
	blocks, err := r.fakeTranscriptReader.ReadSessionBlocks(ctx, root, key)
	if r.afterRead != nil {
		r.afterRead()
	}
	return blocks, err
}

func TestProjectWorkerReadBoundary(t *testing.T) {
	f := newLCCloseout(t)
	ctx := t.Context()
	_, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET session_key='old-worker' WHERE id='node-closeout'")
	must(t, err, "history")
	run := supervisionRun(t, f)
	row := workflowTopLevelNode(run, run.Graph.Nodes[0])
	row.Status = RunflowNodeRunning
	row.SessionKey = "current-worker"
	must(t, f.store.UpsertRunflowNode(ctx, row), "running")
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "operator-dialog-pilot", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected intake")
	}
	reader := &fakeTranscriptReader{blocks: map[string][]RouterTranscriptBlock{
		"old-worker":   {{Type: "text", Text: "historical"}},
		row.SessionKey: {{Type: "thinking", Text: "private-data"}, {Type: "text", Text: "observed token=abcdefghijklmnopqrst " + row.SessionKey}},
	}}
	f.svc.SetRouterTranscriptReader(reader)
	f.svc.SetRouterToolCallReplayReader(&fakeToolCallReader{calls: map[string][]RouterToolCallBlock{row.SessionKey: {{Kind: "sk-abcdefghijklmnopqrst", Status: "complete", Title: "private-data", Body: "private-data", Paths: []string{"private-data"}}}}})
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		if tools["project_inspect"].Handler == nil || tools["router_read_node_session"].Handler == nil {
			t.Error("missing project tools")
			return nil
		}
		reply, err := tools["project_inspect"].Handler(ctx, []byte(`{"view":"nodes","task":"task-task-a"}`))
		var page struct{ Items []map[string]string }
		if err != nil || json.Unmarshal([]byte(reply), &page) != nil || len(page.Items) != 2 {
			t.Errorf("nodes: %v count=%d", err, len(page.Items))
			return nil
		}
		read := tools["router_read_node_session"].Handler
		for _, item := range page.Items {
			id := item["node_run_id"]
			raw, _ := json.Marshal(map[string]string{"node_run_id": id})
			reply, err := read(ctx, raw)
			var out map[string]any
			if err != nil || json.Unmarshal([]byte(reply), &out) != nil || out["run_id"] != item["run_id"] || out["node_run_id"] != id || out["task_id"] != run.TaskID {
				t.Errorf("read %q: %v", id, err)
				continue
			}
			current := id == "run-9fb7f9a5b9fa5258:tiered_closeout::0"
			if out["current_binding"] != current || (current && (out["redacted"] != true || !strings.Contains(reply, "observed"))) || (!current && out["text"] != "historical") {
				t.Errorf("wrong binding or content for %q", id)
			}
			for _, private := range []string{"private-data", "abcdefghijklmnopqrst", "old-worker", row.SessionKey} {
				if strings.Contains(reply, private) {
					t.Error("sensitive session data returned")
				}
			}
			t.Logf("inspect → read %s current=%v gen=%v redacted=%v", id, out["current_binding"], out["execution_gen"], out["redacted"])
		}
		for _, raw := range []string{`{"session_key":"current-worker"}`, `{"node_run_id":"r:n::x"}`, `{"node_run_id":"r:n:../x:0"}`, `{"node_run_id":"r:n::0","offset":-1}`} {
			if value, err := read(ctx, []byte(raw)); value != "" || err == nil || err.Error() != "NODE_RUN_ID_REQUIRED" {
				t.Error("invalid selector accepted")
			}
		}
		raw, _ := json.Marshal(map[string]string{"node_run_id": row.ID})
		for _, column := range []string{"execution_gen", "binding_version"} {
			f.svc.SetRouterTranscriptReader(changingWorkerReader{reader, func() {
				if _, err := f.store.db.ExecContext(ctx, "UPDATE runflow_nodes SET "+column+"="+column+"+1 WHERE id=?", row.ID); err != nil {
					t.Error(err)
				}
			}})
			if value, err := read(ctx, raw); value != "" || err == nil || err.Error() != "WORKER_BINDING_CHANGED" {
				t.Errorf("read spanned change in %s", column)
			}
		}
		f.svc.SetRouterTranscriptReader(reader)
		_, err = f.store.db.ExecContext(ctx, "UPDATE tasks SET main_session_key=? WHERE id=?", row.SessionKey, f.tasks["task-b"])
		if err != nil {
			t.Error(err)
		}
		count := len(reader.seen)
		if value, err := read(ctx, raw); value != "" || err == nil || err.Error() != "WORKER_SESSION_NOT_BOUND" || len(reader.seen) != count {
			t.Error("read cross-task session")
		}
		return nil
	}
	f.postAndServe(t, "read-ownership", "核对两次执行")
	f.request(t, "control_node", map[string]any{"node_run_id": "node-closeout", "run_id": "run-closeout", "operation": "send", "instruction": "stale"}, false)
}
