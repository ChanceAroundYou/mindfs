package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// 统一回答端点 POST /api/tasks/{id}/pending-asks/{askId}/answer 的契约测试：
// 关系校验、actor 门禁、提问/审批两条生命周期与 {"ask": ...} 响应形状。

type pendingAskAnswerFixture struct {
	handler     http.Handler
	svc         *kanban.Service
	root        fs.RootInfo
	taskID      string
	store       *kanban.PendingAskStore
	activities  *kanban.ActivityService
	httpHandler *HTTPHandler
	lifecycle   *kanban.PendingAskApprovalLifecycle
}

func newPendingAskAnswerFixture(t *testing.T) *pendingAskAnswerFixture {
	t.Helper()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("root-1", "root-1", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(kanban.NewWriterGate())
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: root.ID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.PendingAskStoreForRoot(root.ID)
	if err != nil {
		t.Fatalf("PendingAskStoreForRoot: %v", err)
	}
	activities, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	lifecycle := kanban.NewPendingAskApprovalLifecycle(svc, func() string { return "acct-1" })
	appCtx := &AppContext{Kanban: svc}
	appCtx.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "acct-1")
	h := &HTTPHandler{AppContext: appCtx, NodeName: "home"}
	return &pendingAskAnswerFixture{
		handler:     h.Routes(),
		svc:         svc,
		root:        root,
		taskID:      detail.Task.ID,
		store:       store,
		activities:  activities,
		httpHandler: h,
		lifecycle:   lifecycle,
	}
}

type recordedDelivery struct {
	rootID     string
	sessionKey string
	toolCallID string
	answers    map[string]string
}

type recordingQuestionDeliverer struct{ calls []recordedDelivery }

func (d *recordingQuestionDeliverer) DeliverNodeQuestionAnswer(_ context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error {
	d.calls = append(d.calls, recordedDelivery{rootID: rootID, sessionKey: sessionKey, toolCallID: toolCallID, answers: answers})
	return nil
}

func (f *pendingAskAnswerFixture) createQuestionAsk(t *testing.T, source kanban.PendingAskSource, sessionKey, toolCallID string) kanban.PendingAsk {
	t.Helper()
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		TaskID: f.taskID, RootID: f.root.ID, Source: source, Kind: kanban.PendingAskKindQuestion,
		SessionKey: sessionKey, ToolCallID: toolCallID,
		Questions: []kanban.PendingAskQuestion{{ID: "q_0", Question: "是否继续？", AllowFreeText: true}},
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk: %v", err)
	}
	return ask
}

func (f *pendingAskAnswerFixture) createApprovalAsk(t *testing.T, userID string) kanban.PendingAsk {
	t.Helper()
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		TaskID: f.taskID, RootID: f.root.ID, Source: kanban.PendingAskSourceActionGate,
		Kind: kanban.PendingAskKindApproval, UserID: userID,
		ActionKind: "session.delete", ActionSummary: "删除会话",
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk approval: %v", err)
	}
	return ask
}

func postPendingAskAnswer(t *testing.T, h http.Handler, taskID, askID, body string, header map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		"/api/tasks/"+taskID+"/pending-asks/"+askID+"/answer",
		strings.NewReader(body))
	req.Host = "127.0.0.1:7433"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec.Code, payload
}

func TestTaskPendingAskAnswerAcceptsCallerToken(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	approval := f.createApprovalAsk(t, "acct-1")
	code, body := postPendingAskAnswer(t, f.handler, f.taskID, approval.ID,
		`{"root_id":"`+f.root.ID+`","action":"reject"}`,
		map[string]string{callerTokenHeaderName: "agent-token"})
	if code != http.StatusOK {
		t.Fatalf("caller token status=%d body=%v want 200", code, body)
	}
}

func TestTaskPendingAskAnswerValidatesRequest(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ask := f.createQuestionAsk(t, kanban.PendingAskSourceSession, "sess-1", "tool-1")
	otherTask, err := f.svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: f.root.ID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask other: %v", err)
	}
	otherAsk := f.createQuestionAskForTask(t, otherTask.Task.ID, "sess-2", "tool-2")
	ownedAsk := f.createQuestionAskOwnedBy(t, "someone-else")

	cases := []struct {
		name   string
		taskID string
		askID  string
		body   string
		want   int
	}{
		{"missing root_id", f.taskID, ask.ID, `{"action":"answer","answers":{"q_0":"yes"}}`, http.StatusBadRequest},
		{"invalid action", f.taskID, ask.ID, `{"root_id":"` + f.root.ID + `","action":"maybe"}`, http.StatusBadRequest},
		{"invalid json", f.taskID, ask.ID, `{"root_id":`, http.StatusBadRequest},
		{"unknown task", "task-nope", ask.ID, `{"root_id":"` + f.root.ID + `","action":"answer"}`, http.StatusNotFound},
		{"unknown root", f.taskID, ask.ID, `{"root_id":"root-nope","action":"answer"}`, http.StatusNotFound},
		{"unknown ask", f.taskID, "ask-nope", `{"root_id":"` + f.root.ID + `","action":"answer"}`, http.StatusNotFound},
		{"ask of other task (task side)", otherTask.Task.ID, ask.ID, `{"root_id":"` + f.root.ID + `","action":"answer"}`, http.StatusNotFound},
		{"ask of other task (ask side)", f.taskID, otherAsk.ID, `{"root_id":"` + f.root.ID + `","action":"answer"}`, http.StatusNotFound},
		{"ask owned by other user", f.taskID, ownedAsk.ID, `{"root_id":"` + f.root.ID + `","action":"answer"}`, http.StatusNotFound},
		{"question with approve", f.taskID, ask.ID, `{"root_id":"` + f.root.ID + `","action":"approve"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := postPendingAskAnswer(t, f.handler, tc.taskID, tc.askID, tc.body, nil)
			if code != tc.want {
				t.Fatalf("status=%d want %d", code, tc.want)
			}
		})
	}
	// 审批只接受 approve/reject。
	approval := f.createApprovalAsk(t, "acct-1")
	code, _ := postPendingAskAnswer(t, f.handler, f.taskID, approval.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer"}`, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("approval with answer status=%d want 400", code)
	}
}

func (f *pendingAskAnswerFixture) createQuestionAskForTask(t *testing.T, taskID, sessionKey, toolCallID string) kanban.PendingAsk {
	t.Helper()
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		TaskID: taskID, RootID: f.root.ID, Source: kanban.PendingAskSourceSession, Kind: kanban.PendingAskKindQuestion,
		SessionKey: sessionKey, ToolCallID: toolCallID,
		Questions: []kanban.PendingAskQuestion{{ID: "q_0", Question: "继续？", AllowFreeText: true}},
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk for task: %v", err)
	}
	return ask
}

func (f *pendingAskAnswerFixture) createQuestionAskOwnedBy(t *testing.T, userID string) kanban.PendingAsk {
	t.Helper()
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		TaskID: f.taskID, RootID: f.root.ID, Source: kanban.PendingAskSourceSession, Kind: kanban.PendingAskKindQuestion,
		SessionKey: "sess-owned", ToolCallID: "tool-owned", UserID: userID,
		Questions: []kanban.PendingAskQuestion{{ID: "q_0", Question: "继续？", AllowFreeText: true}},
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk owned: %v", err)
	}
	return ask
}

func TestTaskPendingAskAnswerQuestionSessionDelivers(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	deliverer := &recordingQuestionDeliverer{}
	f.svc.SetNodeQuestionDeliverer(deliverer)
	payload := `{"questions":[{"question":"是否继续？","options":[{"label":"继续"},{"label":"取消"}]}]}`
	act, created, err := f.activities.RecordTaskQuestion(context.Background(), kanban.TaskQuestionInput{
		TaskID: f.taskID, SessionKey: "sess-1", ToolUseID: "tool-1", PayloadJSON: payload,
	})
	if err != nil || act == nil {
		t.Fatalf("RecordTaskQuestion: %v", err)
	}
	ask, err := f.store.GetPendingAskByToolCall(context.Background(), "sess-1", "tool-1")
	if err != nil {
		t.Fatalf("GetPendingAskByToolCall: %v", err)
	}
	if !created && ask.Status != kanban.PendingAskStatusPending {
		t.Fatalf("ask status = %q, want pending", ask.Status)
	}

	code, body := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{"q_0":"继续"}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%v want 200", code, body)
	}
	askJSON, ok := body["ask"].(map[string]any)
	if !ok || askJSON["id"] != ask.ID {
		t.Fatalf("response ask = %#v, want id %s", body["ask"], ask.ID)
	}
	if askJSON["status"] != string(kanban.PendingAskStatusDelivered) {
		t.Fatalf("response ask status = %v, want delivered", askJSON["status"])
	}
	if askJSON["source"] != string(kanban.PendingAskSourceSession) || askJSON["kind"] != string(kanban.PendingAskKindQuestion) {
		t.Fatalf("response ask shape = %#v", askJSON)
	}
	if len(deliverer.calls) != 1 || deliverer.calls[0].sessionKey != "sess-1" ||
		deliverer.calls[0].toolCallID != "tool-1" || deliverer.calls[0].answers["q_0"] != "继续" {
		t.Fatalf("deliverer calls = %#v", deliverer.calls)
	}
	current, err := f.store.GetPendingAsk(context.Background(), ask.ID)
	if err != nil || current.Status != kanban.PendingAskStatusDelivered {
		t.Fatalf("ask after answer: %+v err=%v", current, err)
	}
	// 第二次回答必须冲突，不得重复投递。
	code, _ = postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{"q_0":"再来"}}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("second answer status=%d want 409", code)
	}
	if len(deliverer.calls) != 1 {
		t.Fatalf("second answer delivered again: %#v", deliverer.calls)
	}
}

// Router 源的提问待办不再依赖任何活动卡：作答直接收成 delivered 并落成
// 下一条用户留言，绝不经过会话投递器（Router 不在任何会话里）。重复作答
// 幂等命中同一条待办，不再次投递。
func TestTaskPendingAskAnswerQuestionRouterBypassesSessionDeliverer(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	deliverer := &recordingQuestionDeliverer{}
	f.svc.SetNodeQuestionDeliverer(deliverer)
	ask := f.createQuestionAsk(t, kanban.PendingAskSourceRouter, "router-question:"+f.taskID, "act-missing")
	code, body := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{"q_0":"继续"}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("router ask answer status=%d body=%v want 200", code, body)
	}
	if len(deliverer.calls) != 0 {
		t.Fatalf("router ask must not go through the session deliverer: %#v", deliverer.calls)
	}
	current, err := f.store.GetPendingAsk(context.Background(), ask.ID)
	if err != nil || current.Status != kanban.PendingAskStatusDelivered {
		t.Fatalf("router ask after answer: %+v err=%v", current, err)
	}
	code, _ = postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{"q_0":"再来"}}`, nil)
	if code != http.StatusOK {
		t.Fatalf("repeat router answer status=%d want 200 (idempotent)", code)
	}
	if len(deliverer.calls) != 0 {
		t.Fatalf("repeat answer delivered again: %#v", deliverer.calls)
	}
}

func TestTaskPendingAskAnswerQuestionStaleClaimAndInvalidAnswers(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ask := f.createQuestionAsk(t, kanban.PendingAskSourceSession, "sess-1", "tool-1")
	live, err := kanban.PendingAskAnswerFromLiveAnswers(ask, map[string]string{"q_0": "别人先答了"})
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if _, err := f.store.ClaimQuestionAnswer(context.Background(), ask.ID, kanban.PendingAskAnswerClaim{
		Answers: live, AnsweredBy: kanban.PendingAskActorUser, ClaimToken: "other-claim",
	}); err != nil {
		t.Fatalf("ClaimQuestionAnswer: %v", err)
	}
	code, _ := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{"q_0":"继续"}}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("stale claim status=%d want 409", code)
	}
	// 缺答案 → 400。
	ask2 := f.createQuestionAsk(t, kanban.PendingAskSourceSession, "sess-2", "tool-2")
	code, _ = postPendingAskAnswer(t, f.handler, f.taskID, ask2.ID,
		`{"root_id":"`+f.root.ID+`","action":"answer","answers":{}}`, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("empty answers status=%d want 400", code)
	}
}

func TestTaskPendingAskAnswerApprovalDecides(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ask := f.createApprovalAsk(t, "acct-1")
	code, body := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"approve","note":"ok"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("approve status=%d body=%v want 200", code, body)
	}
	askJSON, ok := body["ask"].(map[string]any)
	if !ok || askJSON["status"] != string(kanban.PendingAskStatusFailed) {
		t.Fatalf("response ask = %#v, want failed", body["ask"])
	}
	// 已决的 ask 再答必须 409。
	code, _ = postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"reject"}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("second decide status=%d want 409", code)
	}
}

func TestTaskPendingAskAnswerDoesNotReplayDifferentApprovalDecision(t *testing.T) {
	for _, tc := range []struct {
		name string
		role kanban.PendingAskActorRole
		note string
	}{
		{name: "different note", role: kanban.PendingAskActorUser, note: "original"},
		{name: "different actor role", role: kanban.PendingAskActorController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			ctx := context.Background()
			expires := time.Now().Add(time.Hour)
			in := kanban.TaskApprovalRequest{
				UserID: "acct-1", OriginNode: "home", OriginRootID: f.root.ID, OriginTaskID: f.taskID,
				TargetNode: "home", TargetRootID: f.root.ID, ActionKind: "session.delete",
				Summary: "删除会话", Payload: map[string]any{"session_key": "sess-1"}, DecisionID: "decision-replay-check",
			}
			if _, err := f.lifecycle.CreateTaskApprovalWithID(ctx, in, "replay-check", &expires); err != nil {
				t.Fatal(err)
			}
			if _, err := f.lifecycle.DecideTaskApproval(ctx, "replay-check", kanban.PendingAskDecisionInput{
				Decision: kanban.PendingAskDecisionApprove, ActorRole: tc.role, ActorUserID: "acct-1", Note: tc.note,
			}); err != nil {
				t.Fatal(err)
			}
			code, _ := postPendingAskAnswer(t, f.handler, f.taskID, "replay-check",
				`{"root_id":"root-1","action":"approve"}`, nil)
			if code != http.StatusConflict {
				t.Fatalf("mismatched replay status=%d want 409", code)
			}
			current, err := f.store.GetPendingAsk(ctx, "replay-check")
			if err != nil || current.Status != kanban.PendingAskStatusApproved || current.ExecutionClaimToken != "" {
				t.Fatalf("mismatched replay changed approval: %+v err=%v", current, err)
			}
		})
	}
}

func TestTaskPendingAskAnswerApprovalRejectDropsNote(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	ask := f.createApprovalAsk(t, "acct-1")
	code, _ := postPendingAskAnswer(t, f.handler, f.taskID, ask.ID,
		`{"root_id":"`+f.root.ID+`","action":"reject","note":"不该带上"}`, nil)
	if code != http.StatusOK {
		t.Fatalf("reject status=%d want 200", code)
	}
	current, err := f.store.GetPendingAsk(context.Background(), ask.ID)
	if err != nil || current.Status != kanban.PendingAskStatusRejected {
		t.Fatalf("ask after reject: %+v err=%v", current, err)
	}
	if current.DecisionNote != "" {
		t.Fatalf("reject must not carry a note, got %q", current.DecisionNote)
	}
}

func TestTaskPendingAskAnswerApprovalNative(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  kanban.PendingAskStatus
		calls int
	}{
		{"proxied", kanban.PendingAskStatusExecuted, 1}, {"success", kanban.PendingAskStatusExecuted, 1}, {"lost", kanban.PendingAskStatusExecutionUnknown, 1}, {"stale", kanban.PendingAskStatusFailed, 0},
		{"approved-before-execution-retry", kanban.PendingAskStatusApproved, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPendingAskAnswerFixture(t)
			ctx := context.Background()
			calls := 0
			router, err := agentgw.NewRouter(agentgw.RouterConfig{LocalNodeName: "home", LocalControlPlane: func(_ context.Context, user, method, path string, _ []byte) (agentgw.Response, error) {
				calls++
				if user != "acct-1" || method != "DELETE" || path != "/api/sessions/sess-1?root=root-1" {
					t.Errorf("unexpected dispatch %s %s %s", user, method, path)
				}
				if tc.name == "lost" {
					return agentgw.Response{}, context.DeadlineExceeded
				}
				return agentgw.Response{StatusCode: 204}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			f.httpHandler.AgentRouter = router
			expires := time.Now().Add(time.Hour)
			in := kanban.TaskApprovalRequest{UserID: "acct-1", OriginNode: "home", OriginRootID: f.root.ID, OriginTaskID: f.taskID, CallerRole: "user", CallerAgent: "cli", TargetNode: "home", TargetRootID: f.root.ID, ActionKind: "session.delete", Summary: "删除会话", Reason: "清理", Payload: map[string]any{"session_key": "sess-1"}, DecisionID: "decision-native"}
			if tc.name == "stale" {
				in.Precondition = map[string]any{"updated_at": "old"}
			}
			if _, err := f.lifecycle.CreateTaskApprovalWithID(ctx, in, "native", &expires); err != nil {
				t.Fatal(err)
			}
			if tc.name == "approved-before-execution-retry" {
				if _, err := f.lifecycle.DecideTaskApproval(ctx, "native", kanban.PendingAskDecisionInput{
					Decision: kanban.PendingAskDecisionApprove, ActorRole: kanban.PendingAskActorUser, ActorUserID: "acct-1",
				}); err != nil {
					t.Fatal(err)
				}
			}
			var headers map[string]string
			if tc.name == "proxied" {
				f.httpHandler.ApprovalPrimaryURL = "https://home.example.org/mindfs"
				headers = map[string]string{"Origin": "https://home.example.org", "Sec-Fetch-Site": ""}
			}
			first := http.StatusOK
			if tc.name == "approved-before-execution-retry" {
				first = http.StatusConflict
			}
			for _, want := range []int{first, 409} {
				code, body := postPendingAskAnswer(t, f.handler, f.taskID, "native", `{"root_id":"root-1","action":"approve"}`, headers)
				if code != want {
					t.Fatalf("status %d: %v", code, body)
				}
			}
			ask, err := f.store.GetPendingAsk(ctx, "native")
			if err != nil || ask.Status != tc.want || calls != tc.calls {
				t.Fatalf("status=%s error=%s calls=%d err=%v", ask.Status, ask.ExecutionError, calls, err)
			}
		})
	}
}
