package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
)

func TestLCProjectPilotOperator(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	r, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := r.ID
	mgr.SetNodeIdentity(lcGrantNodeID, "controller-display")
	handler := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, handler)
	h := handler.Routes()
	request := func(method, path, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path+"?root_id="+root, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s %s status=%d want=%d %s", method, path, body, rec.Code, want, rec.Body.String())
		}
		var v map[string]any
		if want == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	newTask := func() string {
		d := request("POST", "/api/tasks", fmt.Sprintf(`{"root_id":%q,"name":"pilot","input":"isolated fixture","start_immediately":false}`, root), 200)
		return d["task"].(map[string]any)["id"].(string)
	}
	task := newTask()
	second := newTask()
	base := "/api/tasks/" + task + "/project-pilot"
	snap := func() map[string]any { return request("GET", base+"-preflight", "", 200) }
	command := func(action string, pre map[string]any) string {
		return fmt.Sprintf(`{"action":%q,"binding_token":%q,"generation":%v,"read_mandate_generation":%v}`, action, pre["binding_token"], pre["generation"], pre["read_mandate_generation"])
	}
	bind := func(fresh bool, expectedReadGeneration float64) {
		pre := snap()
		if pre["binding_state"] != "none" || pre["can_initialize"] != true || pre["controls_enabled"] != true || pre["binding_token"] == nil {
			t.Fatalf("ordinary task has no initialization entry: %v", pre)
		}
		if f.projects.HasProjectHistory(lcGrantNodeID, root) == fresh {
			t.Fatal("preflight changed the project mapping")
		}
		body := command("initialize", pre)
		request("POST", base, command("issue_read", pre), 409)
		if fresh {
			request("POST", "/api/tasks/"+second+"/project-pilot", body, 409)
		}
		request("POST", base, body, 204)
		request("POST", base, body, 409)
		got := snap()
		if got["binding_state"] != "bound" || got["main_same_generation"] != true || got["owner"] != "legacy" || got["generation"] != float64(0) || got["read_mandate_active"] != (expectedReadGeneration > 0) || got["read_mandate_generation"] != expectedReadGeneration || got["pilot_registered"] != false {
			t.Fatalf("initialization must only bind: %v", got)
		}
	}
	bind(true, 0)
	ref, ok, err := f.projects.Resolve(lcGrantNodeID, root)
	if err != nil || !ok {
		t.Fatal("missing project mapping", err)
	}
	for _, action := range []string{"issue_read", "freeze", "switch", "register", "revoke", "freeze", "rollback"} {
		pre := snap()
		if pre["controls_enabled"] != true || pre["binding_token"] == nil {
			t.Fatalf("unavailable %v", pre)
		}
		if action == "rollback" {
			deadline := time.Now().Add(22 * time.Second)
			for pre["unresolved_claims"] != float64(0) && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
				pre = snap()
			}
			if pre["unresolved_claims"] != float64(0) {
				messages, _ := ws.Kanban.ProjectDialogMessages(ctx, root, ref.ProjectID, kanban.ProjectMainContextKey)
				t.Fatalf("claims not settled after project delivery: pre=%v messages=%+v", pre, messages)
			}
		}
		if action == "revoke" {
			agent := &pilotProposalAgent{task: task, called: make(chan error, 4)}
			ws.Kanban.SetRouterAgent(agent)
			if pre["eligible"] != true || pre["can_propose"] != true {
				t.Fatal(pre)
			}
			msg := strings.TrimSuffix(command("propose", pre), "}") + `,"instruction":"review pilot example"}`
			request("POST", base, msg, 204)
			request("POST", base, msg, 204)
			select {
			case err := <-agent.called:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(12 * time.Second):
				t.Fatalf("no project turn: %+v", ws.Kanban.ProjectDialogSupervisorStatus())
			}
			asks, err := ws.Kanban.PendingAskStoreForRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			cards, err := asks.ListOpenPendingAsks(ctx, kanban.PendingAskFilter{TaskID: task, Kind: kanban.PendingAskKindApproval})
			if err != nil || len(cards) != 1 {
				t.Fatalf("expected one approval: %v %v", cards, err)
			}
			store, err := ws.Kanban.TaskStoreForRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			if runs, err := store.ListRunflowsForTask(ctx, task); err != nil || len(runs) != 0 {
				t.Fatal("run before approval", err)
			}
			answer := fmt.Sprintf(`{"root_id":%q,"action":"approve"}`, root)
			path := "/api/tasks/" + task + "/pending-asks/" + cards[0].ID + "/answer"
			request("POST", path, answer, 200)
			request("POST", path, answer, 409)
			if runs, err := store.ListRunflowsForTask(ctx, task); err != nil || len(runs) != 1 {
				t.Fatal("expected exactly one run", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				run, err := store.RunflowForTask(ctx, task)
				if err != nil {
					t.Fatal(err)
				}
				if run != nil && run.NodeStates["notify"] == kanban.RunflowNodeSuccess {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("notify did not finish: %+v", run)
				}
				time.Sleep(20 * time.Millisecond)
			}
			generation := pre["read_mandate_generation"]
			pre = snap()
			if pre["read_mandate_active"] != true || pre["read_mandate_generation"] != generation {
				t.Fatalf("approved launch should retain the original read grant: %v", pre)
			}
			request("POST", base, command("issue_read", pre), 409)
		}
		body := command(action, pre)
		request("POST", base, body, 204)
		request("POST", base, body, 409)
	}
	request("POST", base, command("revoke_read", snap()), 400)
	if got := snap(); got["owner"] != "legacy" || got["frozen"] != false || got["read_mandate_active"] != true || got["read_mandate_revocable"] != nil || got["pilot_registered"] != false {
		t.Fatal(got)
	}
	// 回退单任务不影响同项目其他任务。新绑定沿用项目已有委托，不能另发一代。
	generation := snap()["read_mandate_generation"].(float64)
	base = "/api/tasks/" + newTask() + "/project-pilot"
	bind(false, generation)
	if err := f.projects.VerifyRef(ref); err != nil {
		t.Fatal(err)
	}
	mgr.SetRole("worker")
	if snap()["controls_enabled"] == true {
		t.Fatal("non-controller workspace retained controls")
	}
	mgr.SetRole("controller")
	base = "/api/tasks/" + second + "/project-pilot"
	before := command("initialize", snap())
	if _, err := f.projects.Unbind(lcGrantNodeID, root); err != nil {
		t.Fatal(err)
	}
	request("POST", base, before, 409)
	if snap()["can_initialize"] == true {
		t.Fatal("revived a retired mapping")
	}
}

type pilotProposalAgent struct {
	task   string
	called chan error
}

func (a *pilotProposalAgent) CloseRouterSession(context.Context, string, string) error { return nil }
func (a *pilotProposalAgent) RunRouterTurn(ctx context.Context, req kanban.RouterAgentRequest) (kanban.RouterAgentResult, error) {
	out := kanban.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "等待批准"}
	if !strings.Contains(req.Prompt, "review pilot example") || !strings.Contains(req.Prompt, a.task) {
		a.called <- errors.New("missing instruction or target")
		return out, nil
	}
	for _, tool := range req.Tools {
		if tool.Name != "router_start_runflow" {
			continue
		}
		args := fmt.Sprintf(`{"action_seq":0,"task_id":%q,"graph":{"nodes":[{"id":"notify","kind":"notify","params":{"message":"pilot example"}}]}}`, a.task)
		body, err := tool.Handler(ctx, []byte(args))
		if err != nil || !strings.Contains(body, `"state":"approval_requested"`) {
			a.called <- fmt.Errorf("expected approval request: %v", err)
		} else {
			a.called <- nil
		}
		return out, nil
	}
	a.called <- errors.New("missing proposal tool")
	return out, nil
}

func TestLCProjectPilotRootRegistration(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	dir := t.TempDir()
	r, err := ws.Dirs.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	start := false
	d, err := ws.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: r.ID, Input: "test", StartImmediately: &start})
	if err != nil {
		t.Fatal(err)
	}
	view := func() (api.PilotSnapshot, error) {
		pre, err := ws.Kanban.ProjectPilotPreflight(ctx, r.ID, d.Task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ws.ProjectPilotControl.Snapshot(ctx, pre)
	}
	v, err := view()
	if err != nil || v.Initialize == nil {
		t.Fatal(err)
	}
	if err = v.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	ref, ok, err := f.projects.Resolve(lcGrantNodeID, r.ID)
	if err != nil || !ok {
		t.Fatal(err)
	}
	src := newProjectDialogReadGrantSource(mgr, ws.Kanban).(*projectDialogReadGrantSource)
	req := kanban.ProjectDialogReadGrantRequest{RootID: r.ID, RootPath: dir, ProjectID: ref.ProjectID, ContextKey: kanban.ProjectMainContextKey, OwnerID: kanban.ProjectMainContextKey, Ref: ref, Adapter: "claude"}
	if err = src.checkTrustedFacts(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err = ws.Dirs.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err = ws.Dirs.Upsert(dir); err != nil {
		t.Fatal(err)
	}
	if _, err = view(); err == nil {
		t.Fatal("old binding still usable")
	}
	if err = src.checkTrustedFacts(ctx, req); err == nil {
		t.Fatal("read grant accepted a re-registered directory")
	}
}
