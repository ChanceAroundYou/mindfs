package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

// 第九批 p2api（G-WTQ）：GET /api/tasks/{id}/messages?message_id= 只读回
// #269 的答复结果。绑定只认 URL 的 root/project/context 与服务端权威
// ProjectContext；调用方给的 owner/session/version 不采信。无 message_id 时
// 旧列表响应逐字兼容。

// lcDialogAgent 是项目对话回合的假执行端：返回固定答复，可注入失败。
type lcDialogAgent struct {
	fail  error
	calls atomic.Int64
}

func (a *lcDialogAgent) RunRouterTurn(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
	a.calls.Add(1)
	if err := a.fail; err != nil {
		return mindfs.RouterAgentResult{}, err
	}
	contextKey := req.SessionKey
	if turn, ok := mindfs.ProjectContextTurnFromContext(ctx); ok && turn != nil {
		contextKey = turn.ContextKey
	}
	return mindfs.RouterAgentResult{
		SessionKey: req.SessionKey, FinalText: "reply:" + contextKey,
		ConfigDir: "cfg:" + contextKey, Cwd: "cwd:" + contextKey,
		Meta: mindfs.RouterTurnMeta{PromptTokens: 5, CompletionTokens: 2},
	}, nil
}

func (a *lcDialogAgent) CloseRouterSession(context.Context, string, string) error { return nil }

// lcTwoRootProviderT 只承认已登记的 root，用于验证入口不绕过 root 校验。
type lcTwoRootProviderT struct{ roots []fs.RootInfo }

func (p lcTwoRootProviderT) GetRoot(id string) (fs.RootInfo, error) {
	for _, r := range p.roots {
		if r.ID == id {
			return r, nil
		}
	}
	return fs.RootInfo{}, fmt.Errorf("root not found: %s", id)
}

func (p lcTwoRootProviderT) ListRoots() []fs.RootInfo { return p.roots }

type lcDialogFixture struct {
	svc     *mindfs.Service
	h       http.Handler
	agent   *lcDialogAgent
	rootID  string
	taskID  string
	project string
}

func newLCDialogFixture(t *testing.T, projectID string) *lcDialogFixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	h, svc, rootID, taskID := activitiesHandler(t)
	return lcAttachRouter(t, svc, h, rootID, taskID, projectID)
}

// newLCCrossRootFixture 造两个受管 root，验证按 message_id 读不到别的 root。
func newLCCrossRootFixture(t *testing.T, projectID string) (*lcDialogFixture, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DATA_HOME", dir)
	roots := []fs.RootInfo{
		fs.NewRootInfo("root-a", "root-a", t.TempDir()),
		fs.NewRootInfo("root-b", "root-b", t.TempDir()),
	}
	svc := mindfs.NewService(lcTwoRootProviderT{roots: roots})
	svc.SetWriterGate(mindfs.NewWriterGate())
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()
	f := lcAttachRouter(t, svc, h, roots[0].ID, "", projectID)
	lcAttachRouter(t, svc, h, roots[1].ID, "", projectID)
	return f, roots[1].ID
}

func lcAttachRouter(t *testing.T, svc *mindfs.Service, h http.Handler, rootID, taskID, projectID string) *lcDialogFixture {
	t.Helper()
	agent := &lcDialogAgent{}
	svc.SetRouterConfig(mindfs.RouterConfig{
		Mode: mindfs.RouterModeShadow, Agent: "claude-test", IdleClose: time.Hour,
	}.Normalized())
	svc.SetRouterAgent(agent)
	rs := svc.RouterServiceForRoot(rootID)
	if rs == nil {
		t.Fatal("RouterServiceForRoot returned nil")
	}
	t.Cleanup(rs.Close)
	return &lcDialogFixture{svc: svc, h: h, agent: agent, rootID: rootID, taskID: taskID, project: projectID}
}

// post 走真实 POST 入口存一条项目原文，返回落库消息。
func (f *lcDialogFixture) post(t *testing.T, clientID, body, replyID, contextKey string) mindfs.ProjectDialogMessage {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"root_id": f.rootID, "body": body, "scope": "project", "project_id": f.project,
		"context_key": contextKey, "client_message_id": clientID, "reply_id": replyID,
		"origin": mindfs.ProjectDialogOriginUser, "source": "desktop",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, f.h, http.MethodPost, "/api/tasks/project:"+f.project+"/messages", string(payload))
	if rec.Code != http.StatusOK {
		t.Fatalf("project post status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Message mindfs.ProjectDialogMessage `json:"message"`
		Queued  bool                        `json:"queued"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode project post: %v body=%s", err, rec.Body.String())
	}
	return out.Message
}

func (f *lcDialogFixture) runTurn(t *testing.T, msg mindfs.ProjectDialogMessage) error {
	t.Helper()
	_, err := f.svc.RunProjectDialogTurn(context.Background(), msg, 0)
	return err
}

func (f *lcDialogFixture) get(t *testing.T, messageID, query string) *httptest.ResponseRecorder {
	t.Helper()
	url := "/api/tasks/project:" + f.project + "/messages?root_id=" + f.rootID
	if messageID != "" {
		url += "&message_id=" + messageID
	}
	if query != "" {
		url += "&" + query
	}
	return doReq(t, f.h, http.MethodGet, url, "")
}

// lcResult 是入口响应的结构化视图；Raw 用于检查是否泄漏正文。
type lcResult struct {
	MessageID string `json:"message_id"`
	State     string `json:"state"`
	ReplyID   string `json:"reply_id"`
	Body      string `json:"body"`
}

func (f *lcDialogFixture) answerText(contextKey string) string { return "reply:" + contextKey }

// lcRouter228MessageResultCases 把 message_id 用例挂在 TestLCRouter228HTTPMessages 下。
func lcRouter228MessageResultCases(t *testing.T) {
	t.Run("processed_message_returns_its_own_answer", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_result")
		msg := f.post(t, "cid-1", "核对一下部署日志", "reply-1", "")
		if err := f.runTurn(t, msg); err != nil {
			t.Fatalf("turn: %v", err)
		}
		got := f.get(t, msg.ID, "")
		if got.Code != http.StatusOK {
			t.Fatalf("result status=%d body=%s", got.Code, got.Body.String())
		}
		var payload struct {
			Result lcResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(got.Body.String()), &payload); err != nil {
			t.Fatalf("decode result: %v body=%s", err, got.Body.String())
		}
		want := f.answerText(mindfs.ProjectMainContextKey)
		if payload.Result.MessageID != msg.ID || payload.Result.State != string(mindfs.ProjectInboxProcessed) ||
			payload.Result.ReplyID != "answer:"+msg.ID || payload.Result.Body != want {
			t.Fatalf("result = %+v, want reply %s", payload.Result, want)
		}
		// 无 message_id：旧列表响应保持原形状，正文与逐条字段不变。
		list := f.get(t, "", "")
		if list.Code != http.StatusOK || strings.Contains(list.Body.String(), `"result"`) {
			t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
		}
		var listed struct {
			Messages []mindfs.ProjectDialogMessage `json:"messages"`
		}
		if err := json.Unmarshal([]byte(list.Body.String()), &listed); err != nil || len(listed.Messages) != 1 ||
			listed.Messages[0].ID != msg.ID || listed.Messages[0].Body != "核对一下部署日志" {
			t.Fatalf("list = %+v err=%v", listed, err)
		}
		// 空 message_id 等价于未提供：仍回列表。
		empty := f.get(t, "", "message_id=")
		if empty.Code != http.StatusOK || strings.Contains(empty.Body.String(), `"result"`) {
			t.Fatalf("empty message_id status=%d body=%s", empty.Code, empty.Body.String())
		}
	})

	t.Run("unanswered_message_exposes_phase_without_body", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_phase")
		msg := f.post(t, "cid-phase", "还没消费", "reply-phase", "")
		received := f.get(t, msg.ID, "")
		if received.Code != http.StatusOK || strings.Contains(received.Body.String(), f.answerText(mindfs.ProjectMainContextKey)) {
			t.Fatalf("received status=%d body=%s", received.Code, received.Body.String())
		}
		var payload struct {
			Result lcResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(received.Body.String()), &payload); err != nil {
			t.Fatalf("decode received: %v", err)
		}
		if payload.Result.MessageID != msg.ID || payload.Result.State != string(mindfs.ProjectInboxReceived) ||
			payload.Result.ReplyID != "" || payload.Result.Body != "" {
			t.Fatalf("received result = %+v", payload.Result)
		}
		f.agent.fail = fmt.Errorf("turn failed before answer")
		if err := f.runTurn(t, msg); err == nil {
			t.Fatal("expected failed turn")
		}
		f.agent.fail = nil
		consumed := f.get(t, msg.ID, "")
		if consumed.Code != http.StatusOK || strings.Contains(consumed.Body.String(), f.answerText(mindfs.ProjectMainContextKey)) {
			t.Fatalf("consumed status=%d body=%s", consumed.Code, consumed.Body.String())
		}
		var after struct {
			Result lcResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(consumed.Body.String()), &after); err != nil {
			t.Fatalf("decode consumed: %v", err)
		}
		if after.Result.State != string(mindfs.ProjectInboxConsumed) || after.Result.ReplyID != "" || after.Result.Body != "" {
			t.Fatalf("consumed result = %+v", after.Result)
		}
	})

	t.Run("missing_message_and_other_context_are_refused", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_missing")
		msg := f.post(t, "cid-missing", "只在本上下文", "reply-missing", "")
		if err := f.runTurn(t, msg); err != nil {
			t.Fatalf("turn: %v", err)
		}
		secret := f.answerText(mindfs.ProjectMainContextKey)
		missing := f.get(t, "msg_does_not_exist", "")
		if missing.Code != http.StatusNotFound || strings.Contains(missing.Body.String(), secret) {
			t.Fatalf("missing status=%d body=%s", missing.Code, missing.Body.String())
		}
		// 同项目另一条上下文的消息在主上下文里读不到。
		other := f.post(t, "cid-other", "工作范围里的消息", "reply-other", "work-scope")
		if err := f.runTurn(t, other); err != nil {
			t.Fatalf("work turn: %v", err)
		}
		crossed := f.get(t, other.ID, "context_key="+mindfs.ProjectMainContextKey)
		if crossed.Code != http.StatusConflict || strings.Contains(crossed.Body.String(), f.answerText("work-scope")) {
			t.Fatalf("cross context status=%d body=%s", crossed.Code, crossed.Body.String())
		}
		// 自己的上下文照常读到自己的答复。
		own := f.get(t, other.ID, "context_key=work-scope")
		if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "answer:"+other.ID) {
			t.Fatalf("own context status=%d body=%s", own.Code, own.Body.String())
		}
		// 未登记的项目：不泄漏任何正文。
		unknown := doReq(t, f.h, http.MethodGet,
			"/api/tasks/project:proj_api_unknown/messages?root_id="+f.rootID+"&message_id="+msg.ID, "")
		if unknown.Code != http.StatusNotFound || strings.Contains(unknown.Body.String(), secret) {
			t.Fatalf("unknown project status=%d body=%s", unknown.Code, unknown.Body.String())
		}
	})

	t.Run("other_root_is_not_readable", func(t *testing.T) {
		f, otherRoot := newLCCrossRootFixture(t, "proj_api_root")
		msg := f.post(t, "cid-root", "只在 root-a", "reply-root", "")
		if err := f.runTurn(t, msg); err != nil {
			t.Fatalf("turn: %v", err)
		}
		secret := f.answerText(mindfs.ProjectMainContextKey)
		url := "/api/tasks/project:" + f.project + "/messages?message_id=" + msg.ID
		// 另一个受管 root 上没有这条消息：404，不跨 root 读。
		rec := doReq(t, f.h, http.MethodGet, url+"&root_id="+otherRoot, "")
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("other root status=%d body=%s", rec.Code, rec.Body.String())
		}
		// 未登记的 root 仍由既有 root 校验挡住，不因为 message_id 绕过。
		unmanaged := doReq(t, f.h, http.MethodGet, url+"&root_id=root-not-managed", "")
		if unmanaged.Code == http.StatusOK || strings.Contains(unmanaged.Body.String(), secret) {
			t.Fatalf("unmanaged root status=%d body=%s", unmanaged.Code, unmanaged.Body.String())
		}
		// 缺 root 仍是旧 400 校验，不因为 message_id 绕过。
		noRoot := doReq(t, f.h, http.MethodGet, url, "")
		if noRoot.Code != http.StatusBadRequest {
			t.Fatalf("missing root status=%d body=%s", noRoot.Code, noRoot.Body.String())
		}
	})

	t.Run("stale_binding_and_client_authority_are_refused", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_stale")
		msg := f.post(t, "cid-stale", "旧绑定下的消息", "reply-stale", "")
		if err := f.runTurn(t, msg); err != nil {
			t.Fatalf("turn: %v", err)
		}
		first := f.get(t, msg.ID, "")
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "answer:"+msg.ID) {
			t.Fatalf("first read status=%d body=%s", first.Code, first.Body.String())
		}
		rebound, err := f.svc.EnsureProjectContext(context.Background(), mindfs.EnsureProjectContextInput{
			RootID: f.rootID, ContextKey: mindfs.ProjectMainContextKey, OwnerID: mindfs.ProjectMainContextKey,
			Ref: projectref.ProjectRef{
				ProjectID: f.project, NodeID: "node-rebound", RootID: f.rootID,
				RootInstance: "ri-rebound", Revision: 2,
			},
		})
		if err != nil {
			t.Fatalf("rebind: %v", err)
		}
		if rebound.Revision != 2 {
			t.Fatalf("rebound revision = %d, want 2", rebound.Revision)
		}
		secret := f.answerText(mindfs.ProjectMainContextKey)
		// 调用方带上旧代次与权威字段也不能把读取拉回旧绑定。
		stale := f.get(t, msg.ID, "revision=1&owner_id="+mindfs.ProjectMainContextKey+
			"&session_key="+rebound.SessionKey+"&node_id=node-rebound&root_instance=ri-rebound")
		if stale.Code != http.StatusConflict || strings.Contains(stale.Body.String(), secret) {
			t.Fatalf("stale binding status=%d body=%s", stale.Code, stale.Body.String())
		}
		plain := f.get(t, msg.ID, "")
		if plain.Code != http.StatusConflict || strings.Contains(plain.Body.String(), secret) {
			t.Fatalf("plain read after rebind status=%d body=%s", plain.Code, plain.Body.String())
		}
	})

	t.Run("forged_evidence_and_revocation_withhold_body", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_evidence")
		msg := f.post(t, "cid-evidence", "收据被伪造的消息", "reply-evidence", "")
		f.agent.fail = fmt.Errorf("model failed")
		if err := f.runTurn(t, msg); err == nil {
			t.Fatal("expected failed turn")
		}
		f.agent.fail = nil
		store, err := f.svc.TaskStoreForRoot(f.rootID)
		if err != nil {
			t.Fatalf("taskStore: %v", err)
		}
		receipt, changed, err := store.ProjectInbox().ConfirmProcessed(context.Background(),
			mindfs.ProjectInboxProcessRequest{RequestID: "dialog:" + msg.ID, Evidence: "answer:forged"})
		if err != nil || !changed {
			t.Fatalf("forge evidence: changed=%v err=%v", changed, err)
		}
		if receipt.State != mindfs.ProjectInboxProcessed {
			t.Fatalf("receipt = %+v", receipt)
		}
		forged := f.get(t, msg.ID, "")
		if forged.Code != http.StatusConflict || strings.Contains(forged.Body.String(), "answer:forged") {
			t.Fatalf("forged evidence status=%d body=%s", forged.Code, forged.Body.String())
		}
		// 撤权后的消息只报拒绝，不给正文。
		revoked := f.post(t, "cid-revoked", "撤权前的消息", "reply-revoked", "")
		n, err := store.ProjectInbox().RevokeScope(context.Background(), mindfs.ProjectInboxScope{
			RootID: f.rootID, ProjectID: f.project,
			SessionKey: mindfs.RouterSessionKeyForProjectContext(f.project, mindfs.ProjectMainContextKey),
		}, "withdraw")
		if err != nil || n == 0 {
			t.Fatalf("revoke n=%d err=%v", n, err)
		}
		got := f.get(t, revoked.ID, "")
		if got.Code != http.StatusConflict || strings.Contains(got.Body.String(), f.answerText(mindfs.ProjectMainContextKey)) {
			t.Fatalf("revoked status=%d body=%s", got.Code, got.Body.String())
		}
	})

	t.Run("duplicate_message_reads_the_original_answer", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_duplicate")
		msg := f.post(t, "cid-duplicate", "同一条原文", "reply-duplicate", "")
		if err := f.runTurn(t, msg); err != nil {
			t.Fatalf("turn: %v", err)
		}
		want := f.get(t, msg.ID, "")
		if want.Code != http.StatusOK {
			t.Fatalf("first read status=%d body=%s", want.Code, want.Body.String())
		}
		again := f.post(t, "cid-duplicate", "同一条原文", "reply-duplicate", "")
		if again.ID != msg.ID {
			t.Fatalf("duplicate post created %s, want %s", again.ID, msg.ID)
		}
		got := f.get(t, again.ID, "")
		if got.Code != http.StatusOK || got.Body.String() != want.Body.String() {
			t.Fatalf("duplicate read status=%d body=%s want %s", got.Code, got.Body.String(), want.Body.String())
		}
		if f.agent.calls.Load() != 1 {
			t.Fatalf("model calls = %d, want 1", f.agent.calls.Load())
		}
	})

	t.Run("plain_task_route_list_is_unchanged", func(t *testing.T) {
		f := newLCDialogFixture(t, "proj_api_task_route")
		if f.taskID == "" {
			t.Fatal("fixture has no task")
		}
		body := `{"root_id":"` + f.rootID + `","body":"普通任务留言","client_message_id":"cid-task"}`
		rec := doReq(t, f.h, http.MethodPost, "/api/tasks/"+f.taskID+"/messages", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("task post status=%d body=%s", rec.Code, rec.Body.String())
		}
		messageID := decodeTaskMessage(t, rec).Message.ID
		got := doReq(t, f.h, http.MethodGet,
			"/api/tasks/"+f.taskID+"/messages?root_id="+f.rootID+"&message_id="+messageID, "")
		if got.Code != http.StatusOK || strings.Contains(got.Body.String(), `"result"`) {
			t.Fatalf("task list status=%d body=%s", got.Code, got.Body.String())
		}
		if !strings.Contains(got.Body.String(), "普通任务留言") {
			t.Fatalf("task list body=%s", got.Body.String())
		}
	})
}
