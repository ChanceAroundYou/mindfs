package mindfs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func manageFields(m map[string]any) map[string]any { return map[string]any{"management": m} }
func TestProjectManagePlanAndReceipts(t *testing.T) {
	f := newLCCloseout(t)
	ctx := context.Background()
	spec := manageFields(map[string]any{"op": "decision", "version": 0, "entry": "preserve compatibility"})
	ask := f.request(t, "manage", spec, true)
	f.approve(t, ask)
	plan, err := f.store.ProjectPlan(ctx, ProjectContext{Ref: f.ref, ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision})
	if err != nil || plan.Version != 1 || plan.Roadmap != "[decision] preserve compatibility" {
		t.Fatalf("plan %+v err %v", plan, err)
	}
	out := map[string]any{}
	must(t, projectOperations(ctx, f.store, ask.TaskID, ask.UserID, 0, out), "read operations")
	items := out["items"].([]map[string]any)
	if len(items) != 1 || items[0]["effect_recorded"] != true || items[0]["receipt"] == nil || items[0]["run_id"] != f.runID {
		t.Fatalf("operations %+v", items)
	}
	f.request(t, "manage", spec, false)
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: f.svc.ApprovalUser(), ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected task intake")
	}
	f.next = func(ctx context.Context, req RouterAgentRequest) error {
		for _, tool := range req.Tools {
			if tool.Name != "project_inspect" {
				continue
			}
			for _, view := range []string{"plan_history", "operations", "resources"} {
				args := map[string]any{"view": view}
				if view == "operations" {
					args["task"] = ask.TaskID
				}
				raw, _ := json.Marshal(args)
				reply, err := tool.Handler(ctx, raw)
				if err != nil || !json.Valid([]byte(reply)) {
					t.Errorf("%s: %s %v", view, reply, err)
				}
			}
			return nil
		}
		t.Error("missing inspect")
		return nil
	}
	f.postAndServe(t, "after-decision", "核查历史")
}

func TestProjectManageSchedule(t *testing.T) {
	f := newLCCloseout(t)
	next := map[string]any{"at": time.Now().Add(time.Hour).Format(time.RFC3339), "reason": "check"}
	a := f.request(t, "schedule_check", next, true)
	f.approve(t, a)
	var event string
	must(t, f.store.db.QueryRow("SELECT id FROM router_events WHERE task_id=? AND kind='scheduled_check'", a.TaskID).Scan(&event), "read scheduled event")
	at := time.Now().UTC().Add(2 * time.Hour)
	fields := manageFields(map[string]any{"op": "reschedule", "event_id": event, "at": at.Format(time.RFC3339)})
	f.approve(t, f.request(t, "manage", fields, true))
	var due int64
	must(t, f.store.db.QueryRow("SELECT json_extract(payload_json,'$.due') FROM router_events WHERE id=? AND status='pending'", event).Scan(&due), "read rescheduled")
	if due != at.Unix() {
		t.Fatal(due)
	}
	f.approve(t, f.request(t, "manage", manageFields(map[string]any{"op": "cancel_check", "event_id": event}), true))
	f.request(t, "manage", fields, false)
}

func TestProjectManageVerifyFailureIsAReceipt(t *testing.T) {
	if _, err := os.Stat("/usr/bin/bwrap"); err != nil {
		t.Skip("requires bwrap")
	}
	f := newLCCloseout(t)
	dir := f.store.root.RootPath
	verifyGit(t, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*\n"), 0600), "ignore runtime data")
	verifyGit(t, dir, "add", "-f", ".gitignore")
	verifyGit(t, dir, "commit", "-qm", "baseline")
	f.request(t, "manage", manageFields(map[string]any{"op": "verify", "check": "arbitrary"}), false)
	f.request(t, "manage", manageFields(map[string]any{"op": "update", "edit": map[string]any{"title": "old"}}), false)
	for _, bad := range []bool{true, false} {
		content := "clean\n"
		if bad {
			content = "bad  \n"
		}
		must(t, os.WriteFile(filepath.Join(dir, "file.txt"), []byte(content), 0600), "change")
		verifyGit(t, dir, "add", "-f", "file.txt")
		verifyGit(t, dir, "commit", "-qm", "change")
		ask := f.request(t, "manage", manageFields(map[string]any{"op": "verify", "check": "git-diff-check"}), true)
		f.approve(t, ask)
		out := map[string]any{}
		must(t, projectOperations(t.Context(), f.store, ask.TaskID, ask.UserID, 0, out), "receipt")
		item := out["items"].([]map[string]any)[0]
		receipt := item["receipt"].(map[string]any)["result"].(map[string]any)
		if item["status"] != "executed" || item["claim_state"] != "resolved" || receipt["passed"] != !bad || receipt["commit"] != strings.TrimSpace(verifyGit(t, dir, "rev-parse", "HEAD")) {
			t.Fatalf("verification receipt: %v", item)
		}
	}
}
