package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/api"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func TestProjectWorkspace(t *testing.T) {
	for _, role := range []nodeinfo.Role{"controller", "edge", "worker"} {
		t.Run(string(role), func(t *testing.T) { testProjectWorkspaceRole(t, role) })
	}
}

func testProjectWorkspaceRole(t *testing.T, role nodeinfo.Role) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	cli, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.shared.pool = agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude", Command: cli, Protocol: agent.ProtocolClaudeSDK}}})
	mgr, ws := prmBuildWorkspaceRole(t, ctx, f.shared, role)
	root, err := ws.Dirs.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, handler)
	h := handler.Routes()
	origin := ""
	request := func(method, path string, data map[string]any, code int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(data)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != code {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, code, rec.Body.String())
		}
		var out map[string]any
		if code == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	path := "/api/project-workspace?root_id=" + root.ID
	origin = "https://dashboard.example"
	request("GET", path, nil, 200)
	if err := ws.Prefs.UpdateCORSPreferences("allowlist", []string{"https://dashboard.example"}); err != nil {
		t.Fatal(err)
	}
	request("GET", path, nil, 200)
	origin = "https://unknown.invalid"
	request("GET", path, nil, 403)
	origin = "https://localhost.invalid"
	request("GET", path, nil, 403)
	if err := ws.Prefs.UpdateCORSPreferences("open", nil); err != nil {
		t.Fatal(err)
	}
	origin = "https://dashboard.example"
	if role.IsWorker() {
		origin = "http://localhost"
	}
	if role.IsEdge() {
		origin = "capacitor://localhost"
	}
	get := func() map[string]any { return request("GET", path, nil, 200) }
	post := func(action string, v map[string]any, body map[string]any, code int) {
		t.Helper()
		if body == nil {
			body = map[string]any{}
		}
		body["action"] = action
		body["token"] = v["token"]
		request("POST", path, body, code)
	}
	mgr.shared.sessionLinks = []SessionLink{{UserID: ws.RuntimeUserID(), FromRoot: root.ID, ToRoot: "other"}}
	// Existing links must not block agent selection or the first project message.
	cold := get()
	if _, exists := cold["link_conflict"]; exists {
		t.Fatal("legacy link blocked project chat")
	}
	if cold["enabled"] != false || f.projects.HasProjectHistory(lcGrantNodeID, root.ID) {
		t.Fatal(cold)
	}
	post("select_agent", cold, map[string]any{"agent": "unknown", "model": "unknown"}, 409)
	post("message", cold, map[string]any{"body": " ", "request_id": "one"}, 409)
	if get()["enabled"] != false {
		t.Fatal("empty input initialized project")
	}
	post("select_agent", cold, map[string]any{"agent": "claude", "model": "not-listed"}, 409)
	if role == "edge" {
		ws.Kanban.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeRoute, Agent: "codex", Model: "original"})
		cold = get()
		post("select_agent", cold, map[string]any{"agent": "claude"}, 204)
		post("select_agent", cold, map[string]any{"agent": "claude"}, 409)
		cold = get()
		if cold["model"] != "claude" || cold["active"] != true || ws.Kanban.RouterConfig().Agent != "codex" {
			t.Fatal(cold)
		}
	}
	post("message", cold, map[string]any{"body": "what is next?", "request_id": "one"}, 204)
	ready := get()
	if ready["active"] != true {
		t.Fatal(ready)
	}
	for i := 0; i < 2; i++ {
		post("message", ready, map[string]any{"body": "what is next?", "request_id": "one"}, 204)
	}
	waitForAnswer := func(count int) {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for {
			current := get()
			rows := current["messages"].([]any)
			if len(rows) == count && rows[count-1].(map[string]any)["answer"] == "reply:project-main" {
				if rows[count-1].(map[string]any)["answered_at"] == nil {
					t.Fatal("missing answer time")
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("missing authoritative answer: %v", current)
			}
			time.Sleep(60 * time.Millisecond)
		}
	}
	waitForAnswer(1)
	answered := get()
	stopBody := map[string]any{"message_id": answered["messages"].([]any)[0].(map[string]any)["id"]}
	staleStop := map[string]any{"token": "stale"}
	post("stop", staleStop, stopBody, 409)
	post("stop", answered, nil, 409)
	post("stop", answered, map[string]any{"message_id": "missing"}, 409)
	post("stop", answered, stopBody, 204)
	waitForAnswer(1)
	main, found, err := ws.Kanban.ResolveProjectContext(ctx, root.ID, ready["project_id"].(string), kanban.ProjectMainContextKey)
	if err != nil || !found {
		t.Fatal("missing main context", err)
	}
	if ready["session_key"] != main.SessionKey || main.SessionKey == "" {
		t.Fatal("usage must refer to the bound main session")
	}
	manager, err := ws.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := manager.Create(ctx, session.CreateInput{Key: main.SessionKey, Agent: "codex", Model: "test-model", Type: session.TypeRouter})
	if err != nil {
		t.Fatal(err)
	}
	cached := 99
	usage := session.WithExchangeTokenUsage(ctx, &types.TokenUsage{InputTokens: 100, CacheReadTokens: &cached})
	if err = manager.AddExchangeForAgent(usage, sess, "agent", "internal-only", "codex", "", "medium", "on"); err != nil {
		t.Fatal(err)
	}
	if err = manager.UpdateLastContextWindow(ctx, sess, types.ContextWindow{TotalTokens: 184400, ModelContextWindow: 258400}); err != nil {
		t.Fatal(err)
	}
	snapshot := get()
	status := snapshot["session_status"].(map[string]any)
	if status["agent"] != "codex" || status["model"] != "test-model" || status["fast_service"] != "on" || status["effort"] != "medium" || status["context_window"].(map[string]any)["totalTokens"] != float64(184400) || status["token_usage"].(map[string]any)["cacheReadTokens"] != float64(99) || strings.Contains(fmt.Sprint(snapshot), "internal-only") {
		t.Fatal("bad project status", status)
	}
	messages, err := ws.Kanban.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || len(messages) != 1 {
		t.Fatal("duplicate posted", err)
	}
	env, _, err := ws.Kanban.ProjectDialogTurnPrompt(ctx, messages[0])
	if err != nil || env.RawInput != "what is next?" {
		t.Fatal("rewrote user input", err)
	}
	history := request("GET", path+"&before=1", nil, 200)
	if len(history["messages"].([]any)) != 0 {
		t.Fatal("wrong pagination boundary")
	}
	post("message", get(), map[string]any{"body": "different input", "request_id": "one"}, 409)
	// 模拟旧版「暂停」留下的记录。读取、空输入和旧快照都不得签发新委托。
	legacyPause := func() map[string]any {
		t.Helper()
		previous := get()
		m, found, err := f.owners.WorkMandate(main.ProjectID, main.OwnerID, controlsync.ProjectReadMandateRole, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			m, err = f.owners.GrantWorkMandate(f.projects, main.Ref, controlsync.ProjectMandate{ActorID: main.OwnerID, Role: controlsync.ProjectReadMandateRole, Generation: 1, Scopes: []string{controlsync.ProjectReadMandateScope}})
			if err != nil {
				t.Fatal(err)
			}
		}
		if m.Revoked {
			t.Fatalf("expected current read grant: %+v", m)
		}
		if !m.ExpiresAt.IsZero() {
			t.Fatalf("owner access expires at %v", m.ExpiresAt)
		}
		if _, err := controlsync.RevokeProjectReadMandate(f.owners, main.Ref, main.OwnerID, m.Generation); err != nil {
			t.Fatal(err)
		}
		current := get()
		post("message", previous, map[string]any{"body": "stale", "request_id": "stale"}, 409)
		post("message", current, map[string]any{"body": " ", "request_id": "blank"}, 409)
		if current["active"] != false || get()["token"] != current["token"] {
			t.Fatal("reading the project or rejecting a message must not renew access")
		}
		return current
	}
	previous := legacyPause()
	post("message", previous, map[string]any{"body": "next message", "request_id": "next"}, 204)
	current := get()
	if current["active"] != true || current["session_key"] != main.SessionKey || current["token"] == previous["token"] {
		t.Fatal("an explicit message should renew access on the same main session")
	}
	for _, field := range []string{"revoked", "revocable"} {
		if _, exists := current[field]; exists {
			t.Fatalf("obsolete pause flag %s", field)
		}
	}
	for _, action := range []string{"revoke_read", "issue_read"} {
		post(action, current, nil, 400)
	}
	if get()["active"] != true {
		t.Fatal("retired workspace action changed read access")
	}
	waitForAnswer(2)

	legacyPause()
	origin = "https://localhost"
	create := map[string]any{"name": "example", "input": "review example", "root_id": root.ID}
	pending := request("POST", "/api/tasks", create, 200)
	if pending["project_handoff_pending"] != true {
		t.Fatalf("missing pending handoff: %v", pending)
	}
	pendingTask := pending["task"].(map[string]any)
	if pendingTask["runflow_id"] != nil && pendingTask["runflow_id"] != "" {
		t.Fatalf("pending task started: %v", pendingTask)
	}
	if get()["active"] != false {
		t.Fatal("task creation renewed read authority")
	}
	pendingPre := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", pendingTask["id"], root.ID), nil, 200)
	if pendingPre["owner"] != "legacy" || pendingPre["pilot_registered"] != false {
		t.Fatalf("pending task took over: %v", pendingPre)
	}
	workspace, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	if err != nil || workspace.Access.IssueRead == nil {
		t.Fatalf("read issuance unavailable: %v", err)
	}
	if err := workspace.Access.IssueRead(ctx); err != nil {
		t.Fatal(err)
	}
	task := request("POST", "/api/tasks", create, 200)["task"].(map[string]any)
	pilot := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", task["id"], root.ID), nil, 200)
	if _, limited := pilot["pilot_expires_at"]; limited {
		t.Fatalf("task management still expires: %v", pilot)
	}
	if pilot["owner"] != "project" || pilot["eligible"] != true {
		t.Fatalf("not handed off: %v", pilot)
	}
	second := request("POST", "/api/tasks", create, 200)["task"].(map[string]any)
	if second["id"] == task["id"] {
		t.Fatal("second task was not created")
	}
	secondPilot := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", second["id"], root.ID), nil, 200)
	if secondPilot["owner"] != "project" || secondPilot["eligible"] != true {
		t.Fatalf("second task not handed off: %v", secondPilot)
	}
	list, err := ws.Kanban.ListTasks(ctx, root.ID, kanban.ListTasksOptions{})
	if err != nil || len(list) != 3 {
		t.Fatal("expected three tasks", err)
	}
	if got := get(); len(got["pilots"].([]any)) != 2 {
		t.Fatal("wrong pilot statuses", got)
	}
	posted, err := ws.Kanban.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || len(posted) != 4 || !strings.Contains(posted[2].Body, task["id"].(string)) || !strings.Contains(posted[3].Body, second["id"].(string)) || !strings.Contains(posted[2].Body, "review example") {
		t.Fatal("missing handoff", posted, err)
	}
	// The workspace hides proposals even before their answers arrive. The
	// existing management route still returns the exact task handoff.
	chat := get()
	if len(chat["messages"].([]any)) != 2 || chat["next_before"] != float64(0) {
		t.Fatal("handoff leaked into project chat", chat)
	}
	logPath := "/api/tasks/project:" + main.ProjectID + "/messages?root_id=" + root.ID
	log := request("GET", logPath, nil, 200)["messages"].([]any)
	if len(log) != 4 || log[2].(map[string]any)["id"] != posted[2].ID || log[2].(map[string]any)["body"] != posted[2].Body {
		t.Fatal("missing internal handoff", log)
	}
	create["start_immediately"] = false
	deferredResult := request("POST", "/api/tasks", create, 200)
	if deferredResult["project_handoff_pending"] == true {
		t.Fatalf("deferred handoff pending: %v", deferredResult)
	}
	deferred := deferredResult["task"].(map[string]any)
	deferredID := deferred["id"].(string)
	if got := request("GET", fmt.Sprintf("/api/tasks/%s/project-pilot-preflight?root_id=%s", deferredID, root.ID), nil, 200); got["owner"] != "project" || got["binding_state"] != "bound" || got["eligible"] != true {
		t.Fatal("deferred task not handed off", got)
	}
	if (deferred["runflow_id"] != nil && deferred["runflow_id"] != "") || (deferred["started_at"] != nil && deferred["started_at"] != "") {
		t.Fatal("deferred task started a run", deferred)
	}
	activity, err := ws.Kanban.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	taskMessages, err := activity.TaskMessages(ctx, deferredID, root.ID, "")
	if err != nil || len(taskMessages) != 1 || taskMessages[0].State != string(kanban.MessageStateQueued) || taskMessages[0].Body != "review example" {
		t.Fatalf("deferred original message: %+v %v", taskMessages, err)
	}
	afterDeferred, err := ws.Kanban.ProjectDialogMessages(ctx, root.ID, main.ProjectID, main.ContextKey)
	if err != nil || len(afterDeferred) != len(posted) {
		t.Fatalf("deferred task produced proposal: %+v %v", afterDeferred, err)
	}
	list, err = ws.Kanban.ListTasks(ctx, root.ID, kanban.ListTasksOptions{})
	if err != nil || len(list) != 4 {
		t.Fatalf("expected four tasks after deferred creation: %d %v", len(list), err)
	}

	// A stale prompt can still be stopped after the read grant is gone.
	paused := legacyPause()
	queued, _, err := ws.Kanban.PostProjectDialogMessage(ctx, kanban.ProjectDialogMessageInput{
		RootID: root.ID, Ref: main.Ref, OwnerID: main.OwnerID, Origin: kanban.ProjectDialogOriginUser,
		Source: "pilot", Timeline: "project-main", Body: "queued proposal", ClientMessageID: "stop-after-pause",
	})
	if err != nil {
		t.Fatal(err)
	}
	view := get()
	if view["stop_message_id"] != queued.ID || view["internal_turn"] != true {
		t.Fatal("missing queued target", view)
	}
	for i := 0; i < 2; i++ {
		post("stop", view, map[string]any{"message_id": queued.ID}, 204)
	}
	after := get()
	rows := after["messages"].([]any)
	receipt, err := workspace.Store.ProjectInbox().GetReceipt(ctx, "dialog:"+queued.ID)
	if err != nil || receipt.State != kanban.ProjectInboxRevoked || receipt.RevokeReason != "user_stopped" {
		t.Fatal("stop receipt", receipt, err)
	}
	if after["active"] != false || after["token"] != paused["token"] || len(after["pilots"].([]any)) != 3 ||
		after["stop_message_id"] == queued.ID || len(rows) != 2 {
		t.Fatal("stop changed access, pilot or receipt", after)
	}

	if role.IsController() {
		mgr.SetRole("worker")
	} else {
		mgr.SetRole("controller")
	}
	request("GET", path, nil, 403)
}

func TestProjectWorkspaceAccountChat(t *testing.T) {
	for _, role := range []nodeinfo.Role{"controller", "edge", "worker"} {
		t.Run(string(role), func(t *testing.T) { testAccountChat(t, role) })
	}
}

func testAccountChat(t *testing.T, role nodeinfo.Role) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, primary := prmBuildWorkspaceRole(t, ctx, f.shared, role)
	mgr.SetBaseDir(t.TempDir())
	if _, err := f.shared.auth.Create("bob", "bob-secret", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	prev := workspaceBuildTestSeam
	defer func() { workspaceBuildTestSeam = prev }()
	workspaceBuildTestSeam = workspaceBuildSeam{routerAgent: func(*api.AppContext) kanban.RouterAgent { return newLCSupervisorAgent() }}
	other, err := mgr.Workspace("bob")
	if err != nil {
		t.Fatal(err)
	}
	if other.ProjectPilotControl == nil || other.ProjectPilotControl.Snapshot == nil {
		t.Fatal("alternate profile needs its own project task controls")
	}
	dir := t.TempDir()
	var primaryProject string
	for _, ws := range []*api.AppContext{primary, other} {
		root, err := ws.Dirs.Upsert(dir)
		if err != nil {
			t.Fatal(err)
		}
		handler := mgr.NewHTTPHandler(ws, "test").Routes()
		path := "/api/project-workspace?root_id=" + root.ID
		call := func(method, body string, want int) api.ProjectWorkspace {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("%s %s: %d %s", ws.RuntimeUserID(), method, rec.Code, rec.Body.String())
			}
			var view api.ProjectWorkspace
			if want == 200 {
				if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
					t.Fatal(err)
				}
			}
			return view
		}
		cold := call("GET", "", 200)
		if cold.Enabled || len(cold.Messages) > 0 {
			t.Fatal("another profile's project leaked")
		}
		call("POST", fmt.Sprintf(`{"action":"message","body":"hello","request_id":"same","token":"%s"}`, cold.Token), 204)
		deadline := time.Now().Add(12 * time.Second)
		for {
			current := call("GET", "", 200)
			if len(current.Messages) == 1 && current.Messages[0].Answer == "reply:project-main" {
				if current.ProjectID == "" || current.ProjectID == primaryProject {
					t.Fatal("shared identity")
				}
				primaryProject = current.ProjectID
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no reply", current.State)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
