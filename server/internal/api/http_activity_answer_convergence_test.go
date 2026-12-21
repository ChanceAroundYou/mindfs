package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

// 旧活动入口 POST /api/tasks/{id}/activities/{activityId}/answer 与统一入口
// POST /api/tasks/{id}/pending-asks/{askId}/answer 必须共用同一次领取。
//
// 迁移期内前端还在用活动入口作答 Router 提问卡，所以两条路由都活着；但作答状态
// 机只能有一个。计划 10.6：用户在 Node Session 手动回答与 Router 回答共用 CAS，
// 竞争时只有一个答案生效。

// routerQuestionPayloadJSON 是 Router 提问卡的载荷，形状与会话卡一致：
// questions[].question / header / options[].label，外加 source=router 分流作答路径。
const routerQuestionPayloadJSON = `{"source":"router","questions":[{"question":"继续执行吗？","header":"确认","options":[{"label":"继续"},{"label":"停止"}]}]}`

// routerQuestionSeed 在任务里放一张 Router 发起的提问卡。
//
// 卡用 RecordTaskQuestion 建（payload.source=router 决定作答走留言而不是会话），
// 待办单独建：会话入口派生的待办 id 来自 (session, tool)，Router 卡的待办 id 由卡
// id 推出，两者不是一回事。
func routerQuestionSeed(t *testing.T, f *pendingAskAnswerFixture) *kanban.TaskActivity {
	t.Helper()
	// 答案要落成用户留言并触发 Router 回合；没有 Router agent 时留言只进队列，
	// 接口返回 ErrRouterUnavailable，测不到作答本身的收口。
	f.svc.SetRouterConfig(kanban.RouterConfig{Mode: kanban.RouterModeRoute, IdleClose: time.Hour})
	f.svc.SetRouterAgent(staticRouterAgent{})
	if router := f.svc.RouterServiceForRoot(f.root.ID); router != nil {
		t.Cleanup(router.Close)
	}
	activity, _, err := f.activities.RecordTaskQuestion(context.Background(), kanban.TaskQuestionInput{
		TaskID:      f.taskID,
		SessionKey:  "sess-router-q",
		ToolUseID:   "tool-router-q",
		Body:        "继续执行吗？",
		PayloadJSON: routerQuestionPayloadJSON,
	})
	if err != nil {
		t.Fatalf("RecordTaskQuestion: %v", err)
	}
	if activity.Status != kanban.ActivityStatusWaitingUser {
		t.Fatalf("card status = %q, want waiting_user", activity.Status)
	}
	return activity
}

func seedRouterQuestionAsk(t *testing.T, f *pendingAskAnswerFixture, cardID string) kanban.PendingAsk {
	t.Helper()
	questions, err := kanban.PendingAskQuestionsFromTaskPayload(routerQuestionPayloadJSON)
	if err != nil || len(questions) != 1 {
		t.Fatalf("PendingAskQuestionsFromTaskPayload: %v (%d)", err, len(questions))
	}
	ask, err := f.store.CreatePendingAsk(context.Background(), kanban.PendingAskCreate{
		ID:         kanban.RouterQuestionPendingAskID(cardID),
		TaskID:     f.taskID,
		Source:     kanban.PendingAskSourceRouter,
		Kind:       kanban.PendingAskKindQuestion,
		SessionKey: kanban.RouterQuestionPendingAskSession(f.taskID),
		// Router 卡没有真实会话，投递目标就记这张卡的 id（统一端点据此作答）。
		ToolCallID: cardID,
		Questions:  questions,
		RootID:     f.root.ID,
	})
	if err != nil {
		t.Fatalf("CreatePendingAsk: %v", err)
	}
	return ask
}

func postActivityAnswer(t *testing.T, f *pendingAskAnswerFixture, cardID string, answers map[string]string) *http.Response {
	t.Helper()
	body, err := json.Marshal(map[string]any{"root_id": f.root.ID, "answers": answers})
	if err != nil {
		t.Fatalf("marshal answer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost,
		"/api/tasks/"+f.taskID+"/activities/"+cardID+"/answer", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Body = io.NopCloser(bytes.NewReader(rec.Body.Bytes()))
	return resp
}

// assertStatus 断言状态码，失败时把响应体一起打出来（500 只有服务端日志时很难定位）。
func assertStatus(t *testing.T, resp *http.Response, want int, when string) {
	t.Helper()
	if resp.StatusCode == want {
		return
	}
	body, _ := io.ReadAll(resp.Body)
	t.Fatalf("%s: status = %d, want %d; body = %s", when, resp.StatusCode, want, strings.TrimSpace(string(body)))
}

// TestActivityQuestionAnswerRunsUnifiedClaim 走活动入口作答时，统一待办必须先被
// 领取再投递，最后确认送达 —— 与统一端点同一套生命周期。
func TestActivityQuestionAnswerRunsUnifiedClaim(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	card := routerQuestionSeed(t, f)
	ask := seedRouterQuestionAsk(t, f, card.ID)

	resp := postActivityAnswer(t, f, card.ID, map[string]string{"q_0": "继续"})
	assertStatus(t, resp, http.StatusOK, "answer via activity route")
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode answer: %v", err)
	}
	if payload["user_activity"] == nil || payload["agent_activity"] == nil {
		t.Fatalf("answer response missing activities: %#v", payload)
	}

	current, err := f.store.GetPendingAsk(context.Background(), ask.ID)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if current.Status != kanban.PendingAskStatusDelivered {
		t.Fatalf("ask status = %q, want delivered (answer bypassed the unified lifecycle)", current.Status)
	}

	updated, err := f.svc.GetTaskActivity(context.Background(), f.root.ID, f.taskID, card.ID)
	if err != nil {
		t.Fatalf("Get card: %v", err)
	}
	if updated.Status != kanban.ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed", updated.Status)
	}
}

// TestActivityQuestionAnswerLosesClaimRace 别人先领取时，活动入口不能作答：
// 409，且提问卡保持等待态 —— 没有偷偷写下第二条用户留言。
func TestActivityQuestionAnswerLosesClaimRace(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	card := routerQuestionSeed(t, f)
	ask := seedRouterQuestionAsk(t, f, card.ID)

	live, err := kanban.PendingAskAnswerFromLiveAnswers(ask, map[string]string{"q_0": "停止"})
	if err != nil {
		t.Fatalf("PendingAskAnswerFromLiveAnswers: %v", err)
	}
	if _, err := f.store.ClaimQuestionAnswer(context.Background(), ask.ID, kanban.PendingAskAnswerClaim{
		Answers: live, AnsweredBy: kanban.PendingAskActorUser, ClaimToken: "router-claim",
	}); err != nil {
		t.Fatalf("ClaimQuestionAnswer by router: %v", err)
	}

	resp := postActivityAnswer(t, f, card.ID, map[string]string{"q_0": "停止"})
	assertStatus(t, resp, http.StatusConflict, "lost answerer")

	updated, err := f.svc.GetTaskActivity(context.Background(), f.root.ID, f.taskID, card.ID)
	if err != nil {
		t.Fatalf("Get card: %v", err)
	}
	if updated.Status != kanban.ActivityStatusWaitingUser {
		t.Fatalf("card status = %q, want waiting_user (lost answerer must not write a second reply)", updated.Status)
	}
}

// TestActivityQuestionAnswerFallsBackWithoutAsk 迁移前的旧数据没有对应待办：
// 活动入口按原有规则直接作答，不能因为待办缺失就拒绝用户。
func TestActivityQuestionAnswerFallsBackWithoutAsk(t *testing.T) {
	f := newPendingAskAnswerFixture(t)
	card := routerQuestionSeed(t, f)

	resp := postActivityAnswer(t, f, card.ID, map[string]string{"q_0": "继续"})
	assertStatus(t, resp, http.StatusOK, "answer via activity route")
	updated, err := f.svc.GetTaskActivity(context.Background(), f.root.ID, f.taskID, card.ID)
	if err != nil {
		t.Fatalf("Get card: %v", err)
	}
	if updated.Status != kanban.ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed", updated.Status)
	}
}
