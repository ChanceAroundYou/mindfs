package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/session"
)

func TestCompletionRingMarkReadEmitsOrderedReceipts(t *testing.T) {
	ring := newCompletionRing()
	now := time.Now().UTC()
	ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, now)
	ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, now)
	ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s2"}, now)

	if got := ring.MarkRead("r1", "s1", now); got != 2 {
		t.Fatalf("同一会话两条未读完成应各产生一条回执，得到 %d", got)
	}
	if got := ring.MarkRead("r1", "s1", now); got != 0 {
		t.Fatalf("重复标记已读不应再产生回执，得到 %d", got)
	}
	reads, seq, epoch := ring.ReadsSince(0)
	if len(reads) != 2 || seq != 2 || epoch == "" {
		t.Fatalf("应读到 2 条回执（readSeq=2），得到 len=%d seq=%d epoch=%q", len(reads), seq, epoch)
	}
	if reads[0].CompletionSeq != 1 || reads[1].CompletionSeq != 2 {
		t.Fatalf("回执必须带回对应的完成 seq，得到 %+v", reads)
	}
	if head, _ := ring.ReadHead(); head != 2 {
		t.Fatalf("ReadHead=%d，期望 2", head)
	}
	if ring.HasReadSince(2) {
		t.Fatal("游标追平后不应再有回执")
	}
	if !ring.HasReadSince(1) {
		t.Fatal("游标落后时应报告有新回执")
	}
	items, _, _ := ring.Since(0)
	for _, item := range items {
		if item.SessionKey == "s1" && !item.Read {
			t.Fatalf("已读完成必须带 Read 标记，得到 %+v", item)
		}
		if item.SessionKey == "s2" && item.Read {
			t.Fatalf("未读会话不应被连带标记，得到 %+v", item)
		}
	}
}

func TestCompletionRingSuppressAndExpiry(t *testing.T) {
	if completionRingTTL != 6*time.Hour {
		t.Fatalf("完成提示必须 6 小时后消失，当前 TTL=%s", completionRingTTL)
	}
	ring := newCompletionRing()
	now := time.Now().UTC()
	ring.Suppress("r1", "s1", now)
	if seq := ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, now); seq != 0 {
		t.Fatalf("归档/删除后的会话不应再入完成账本，得到 seq=%d", seq)
	}
	if seq := ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s2"}, now); seq == 0 {
		t.Fatal("只应抑制指定会话，其他会话仍应入账")
	}
	ring.Unsuppress("r1", "s1")
	if seq := ring.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, now); seq == 0 {
		t.Fatal("取消归档后应恢复完成入账")
	}

	expired := newCompletionRing()
	expired.Suppress("r1", "s9", now)
	if seq := expired.Append(SessionCompletion{RootID: "r1", SessionKey: "s9"}, now.Add(completionSuppressTTL+time.Minute)); seq == 0 {
		t.Fatal("抑制必须过期，否则归档后的会话永远不再提醒")
	}

	expiring := newCompletionRing()
	expiring.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, now)
	expiring.MarkRead("r1", "s1", now)
	expiring.pruneReadsLocked(now.Add(completionRingTTL + time.Minute))
	if len(expiring.reads) != 0 {
		t.Fatalf("超过 TTL 的已读回执必须被丢弃，得到 %+v", expiring.reads)
	}
	expiring.pruneLocked(now.Add(completionRingTTL + time.Minute))
	if len(expiring.items) != 0 {
		t.Fatalf("超过 TTL 的完成行必须被丢弃，得到 %+v", expiring.items)
	}
}

func TestReplyingPayloadCarriesReadReceipts(t *testing.T) {
	app := &AppContext{}
	hub := app.GetSessionStreamHub()
	hub.completions.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, time.Now())
	hub.MarkCompletionRead("r1", "s1")
	h := &HTTPHandler{AppContext: app}

	req := httptest.NewRequest(http.MethodGet, "/api/replying-sessions?completed_read_since=0", nil)
	payload := h.replyingPayload(req, nil, 0, false)
	reads, ok := payload["completedRead"].([]map[string]any)
	if !ok || len(reads) != 1 {
		t.Fatalf("轮询载荷必须带上已读回执，得到 %#v", payload["completedRead"])
	}
	if reads[0]["sessionKey"] != "s1" || reads[0]["completionSeq"] != uint64(1) {
		t.Fatalf("回执身份/完成 seq 不对：%#v", reads[0])
	}
	if seq, _ := payload["completedReadSeq"].(uint64); seq != 1 {
		t.Fatalf("completedReadSeq=%v，期望 1", payload["completedReadSeq"])
	}

	seeded := h.replyingPayload(httptest.NewRequest(http.MethodGet, "/api/replying-sessions", nil), nil, 0, false)
	if seeded["completedReadSeq"] != uint64(1) {
		t.Fatalf("首次播种应只带 readSeq，得到 %#v", seeded["completedReadSeq"])
	}
	if _, exists := seeded["completedRead"]; exists {
		t.Fatal("首次播种不应携带历史回执")
	}
}

func TestCompletionReadEndpointMarksUnread(t *testing.T) {
	app := &AppContext{}
	hub := app.GetSessionStreamHub()
	hub.completions.Append(SessionCompletion{RootID: "r1", SessionKey: "s1"}, time.Now())
	h := &HTTPHandler{AppContext: app}

	req := httptest.NewRequest(http.MethodPost, "/api/replying-sessions/completions/read",
		strings.NewReader(`{"root_id":"r1","session_key":"s1"}`))
	rec := httptest.NewRecorder()
	h.handleCompletionRead(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"read":1`) {
		t.Fatalf("应标记 1 条已读，得到 %s", rec.Body.String())
	}
	reads, _, _ := hub.CompletionReadsSince(0)
	if len(reads) != 1 || reads[0].SessionKey != "s1" {
		t.Fatalf("已读回执未落账：%+v", reads)
	}

	bad := httptest.NewRequest(http.MethodPost, "/api/replying-sessions/completions/read", strings.NewReader(`{"root_id":"r1"}`))
	badRec := httptest.NewRecorder()
	h.handleCompletionRead(badRec, bad)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("缺 session_key 应 400，得到 %d", badRec.Code)
	}
}

func TestArchiveAndDeleteClearAndSuppressCompletions(t *testing.T) {
	app, rootID := newWorkflowAdapterTestApp(t)
	ctx := context.Background()
	created, err := (&usecase.Service{Registry: app}).CreateSession(ctx, usecase.CreateSessionInput{
		RootID: rootID,
		Input:  session.CreateInput{Type: session.TypeChat, Agent: "claude", Name: "完成提示会话"},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	hub := app.GetSessionStreamHub()
	hub.completions.Append(SessionCompletion{RootID: rootID, SessionKey: created.Key}, time.Now())

	h := &HTTPHandler{AppContext: app}
	req := httptest.NewRequest(http.MethodPost,
		"/api/sessions/"+created.Key+"/archive?root="+rootID, strings.NewReader(`{"archived":true}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("归档 status=%d body=%s", rec.Code, rec.Body.String())
	}
	reads, _, _ := hub.CompletionReadsSince(0)
	if len(reads) != 1 || reads[0].SessionKey != created.Key {
		t.Fatalf("归档必须撤销既有完成提示，得到 %+v", reads)
	}
	if seq := hub.completions.Append(SessionCompletion{RootID: rootID, SessionKey: created.Key}, time.Now()); seq != 0 {
		t.Fatalf("归档中的会话不应再入完成账本，得到 seq=%d", seq)
	}

	// 取消归档恢复提醒；删除则永久抑制。
	unarchive := httptest.NewRequest(http.MethodPost,
		"/api/sessions/"+created.Key+"/archive?root="+rootID, strings.NewReader(`{"archived":false}`))
	unarchiveRec := httptest.NewRecorder()
	h.Routes().ServeHTTP(unarchiveRec, unarchive)
	if unarchiveRec.Code != http.StatusOK {
		t.Fatalf("取消归档 status=%d body=%s", unarchiveRec.Code, unarchiveRec.Body.String())
	}
	if seq := hub.completions.Append(SessionCompletion{RootID: rootID, SessionKey: created.Key}, time.Now()); seq == 0 {
		t.Fatal("取消归档后应恢复完成入账")
	}

	del := httptest.NewRequest(http.MethodDelete, "/api/sessions/"+created.Key+"?root="+rootID, nil)
	delRec := httptest.NewRecorder()
	h.Routes().ServeHTTP(delRec, del)
	if delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("删除 status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if seq := hub.completions.Append(SessionCompletion{RootID: rootID, SessionKey: created.Key}, time.Now()); seq != 0 {
		t.Fatalf("删除后的会话不应再入完成账本，得到 seq=%d", seq)
	}
}
