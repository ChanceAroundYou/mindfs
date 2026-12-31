package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/mindfs"
)

type staticRouterAgent struct{}

func (staticRouterAgent) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	for _, tool := range req.Tools {
		if tool.Name != "router_message_user" {
			continue
		}
		if _, err := tool.Handler(ctx, json.RawMessage(`{"body":"我先看一下","purpose":"chat"}`)); err != nil {
			return mindfs.RouterAgentResult{}, err
		}
	}
	return mindfs.RouterAgentResult{
		SessionKey: "router-test",
		FinalText:  "我先看一下",
		Meta:       mindfs.RouterTurnMeta{PromptTokens: 11, CompletionTokens: 3},
	}, nil
}

func (staticRouterAgent) CloseRouterSession(context.Context, string, string) error { return nil }

// Historical receipts must remain readable after retirement. Seed the test
// database explicitly so the public API test never needs a live task model.
func archivedRouterStore(t *testing.T) *mindfs.RouterStore {
	t.Helper()
	return mindfs.NewRouterStore(isolatedTaskDB(t))
}

func isolatedTaskDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := os.Getenv(mindfs.TestTaskDBDirEnv)
	if dir == "" {
		t.Fatal("isolated task directory required")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "mindfs-tasks-*", "mindfs-tasks.db"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("test DB: %v %v", paths, err)
	}
	db, err := sql.Open("sqlite", paths[0]+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestRouterAPI_RouteDecisionAndStatus(t *testing.T) {
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	h, svc, rootID, taskID := activitiesHandler(t)
	svc.SetRouterConfig(mindfs.RouterConfig{Mode: mindfs.RouterModeRoute, IdleClose: time.Hour})
	svc.SetRouterAgent(staticRouterAgent{})
	if router := svc.RouterServiceForRoot(rootID); router != nil {
		t.Cleanup(router.Close)
	}

	body := `{"root_id":"` + rootID + `","body":"请修复登录","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	base := "/api/tasks/" + taskID + "/router-decisions?root_id=" + rootID
	fetch := func() []any {
		rec = doReq(t, h, http.MethodGet, base, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list %d: %s", rec.Code, rec.Body.String())
		}
		items, _ := decodeBody(t, rec)["decisions"].([]any)
		return items
	}
	decisions := fetch()
	if len(decisions) != 0 {
		t.Fatal("unbound task invoked retired model")
	}
	history := archivedRouterStore(t)
	ctx := context.Background()
	session := "router-test"
	if err := history.InsertDecision(ctx, &mindfs.RouterDecision{ID: "historical", BriefJSON: `{"source":"history"}`, RootID: rootID, TaskID: taskID, TurnID: "turn-historical", RouterSessionKey: session, TriggerKind: mindfs.RouterTriggerUserMessage, UserActivityID: "message-archived", Status: mindfs.RouterDecisionApplied, Agreement: mindfs.RouterAgreementNoRouter, Actions: []mindfs.RouterAction{{Kind: mindfs.RouterActionSay, Body: "历史答复"}}}); err != nil {
		t.Fatal(err)
	}
	if err := history.UpsertSession(ctx, &mindfs.RouterSessionRecord{RootID: rootID, OwnerID: taskID, SessionKey: session, Agent: "claude", Model: "sonnet", Status: mindfs.RouterSessionActive, LastTurnAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	decisions = fetch()
	if len(decisions) != 1 {
		t.Fatalf("decisions = %#v, want one", decisions)
	}
	summary := decisions[0].(map[string]any)
	if summary["status"] != string(mindfs.RouterDecisionApplied) {
		t.Fatalf("status = %v (error=%v)", summary["status"], summary["error"])
	}
	if summary["legacy_kind"] == "workflow" {
		t.Fatalf("legacy_kind = %v", summary["legacy_kind"])
	}
	if kinds, ok := summary["action_kinds"].([]any); !ok || len(kinds) != 1 || kinds[0] != "say" {
		t.Fatalf("action_kinds = %#v", summary["action_kinds"])
	}
	if summary["agreement"] != mindfs.RouterAgreementNoRouter {
		t.Fatalf("agreement = %v", summary["agreement"])
	}

	decisionID, _ := summary["id"].(string)
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/router-decisions/"+decisionID+"?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeBody(t, rec)
	if detail["turn_id"] == "" || detail["brief"] == nil || detail["router_session_key"] != "router-test" {
		t.Fatalf("detail = %#v", detail)
	}

	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/router-session?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("session status=%d body=%s", rec.Code, rec.Body.String())
	}
	sessionOut, _ := decodeBody(t, rec)["session"].(map[string]any)
	if sessionOut == nil || sessionOut["key"] != "router-test" || sessionOut["status"] != string(mindfs.RouterSessionActive) {
		t.Fatalf("session = %#v", sessionOut)
	}
	if _, leaked := sessionOut["config_dir"]; leaked {
		t.Fatalf("session endpoint leaked config_dir: %#v", sessionOut)
	}

	rec = doReq(t, h, http.MethodGet, "/api/router/status?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status status=%d body=%s", rec.Code, rec.Body.String())
	}
	status, _ := decodeBody(t, rec)["router"].(map[string]any)
	if status == nil || status["mode"] != string(mindfs.RouterModeRoute) || status["enabled"] != true {
		t.Fatalf("router status = %#v", status)
	}
}

func TestRouterAPI_RequiresRootAndTaskScope(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)
	for _, path := range []string{
		"/api/tasks/" + taskID + "/router-decisions",
		"/api/tasks/" + taskID + "/router-decisions?root_id=" + rootID + "&before=not-a-time",
		"/api/tasks/" + taskID + "/router-decisions/dec_missing?root_id=" + rootID,
	} {
		rec := doReq(t, h, http.MethodGet, path, "")
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestTruncateRouterRunes(t *testing.T) {
	if got := truncateRouterRunes("你好世界", 2); got != "你好…" {
		t.Fatalf("truncate = %q", got)
	}
	if got := truncateRouterRunes("short", 10); got != "short" {
		t.Fatalf("short truncate = %q", got)
	}
}
