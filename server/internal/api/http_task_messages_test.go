package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 任务对话消息入口：POST/GET/DELETE /api/tasks/{id}/messages。
// 旧 /activities 运行时路由已删除；这里钉住新契约：请求体兼容旧字段、
// 幂等、未消费列表与取消语义。

type taskMessageResponse struct {
	Message struct {
		ID         string `json:"id"`
		TaskID     string `json:"task_id"`
		RootID     string `json:"root_id"`
		Body       string `json:"body"`
		State      string `json:"state"`
		TargetKind string `json:"target_kind"`
		CreatedAt  string `json:"created_at"`
	} `json:"message"`
	Queued bool `json:"queued"`
}

func decodeTaskMessage(t *testing.T, rec *httptest.ResponseRecorder) taskMessageResponse {
	t.Helper()
	var out taskMessageResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode message response: %v body=%s", err, rec.Body.String())
	}
	return out
}

func TestTaskMessageAPI_Create(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)
	body := `{"root_id":"` + rootID + `","body":"帮我查一下部署日志","workflow_choice":"empty","client_message_id":"cm-1"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	got := decodeTaskMessage(t, rec)
	if !got.Queued {
		t.Fatalf("queued=%v, want true（本次新入队）", got.Queued)
	}
	if got.Message.Body != "帮我查一下部署日志" || got.Message.TaskID != taskID || got.Message.RootID != rootID {
		t.Fatalf("message payload=%+v", got.Message)
	}
	if got.Message.ID == "" || got.Message.State == "" || got.Message.TargetKind == "" || got.Message.CreatedAt == "" {
		t.Fatalf("message missing stable fields: %+v", got.Message)
	}
	// 同一 client_message_id 重复提交：幂等返回既有消息，queued=false。
	rec = doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	dup := decodeTaskMessage(t, rec)
	if dup.Queued {
		t.Fatalf("duplicate queued=%v, want false", dup.Queued)
	}
	if dup.Message.ID != got.Message.ID {
		t.Fatalf("duplicate id=%s, want %s", dup.Message.ID, got.Message.ID)
	}
	// 无 client_message_id 的两条不同留言都入队。
	for i, text := range []string{"第一条", "第二条"} {
		rec = doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages",
			`{"root_id":"`+rootID+`","body":"`+text+`"}`)
		if rec.Code != http.StatusOK || !decodeTaskMessage(t, rec).Queued {
			t.Fatalf("fresh #%d status=%d body=%s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestTaskMessageAPI_Create_EmptyBody(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "missing root", body: `{"body":"hello"}`, want: "root_id required"},
		{name: "invalid choice", body: `{"root_id":"` + rootID + `","body":"hi","workflow_choice":"bogus"}`, want: "invalid workflow_choice"},
		{name: "empty", body: `{"root_id":"` + rootID + `","body":""}`, want: "body cannot be empty"},
		{name: "whitespace", body: `{"root_id":"` + rootID + `","body":"   "}`, want: "body cannot be empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("body=%s, want containing %q", rec.Body.String(), tt.want)
			}
		})
	}
}

func TestTaskMessageAPI_List(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages",
		`{"root_id":"`+rootID+`","body":"列表可见的留言"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(out.Messages) == 0 {
		t.Fatalf("list empty, want the queued message")
	}
	found := false
	for _, msg := range out.Messages {
		if body, _ := msg["body"].(string); body == "列表可见的留言" {
			found = true
			if msg["project_routing"] != "handoff_required" {
				t.Fatalf("unassigned message routing=%v", msg["project_routing"])
			}
		}
	}
	if !found {
		t.Fatalf("list missing created message: %+v", out.Messages)
	}
	// root 别名与缺 root 的行为与旧入口一致。
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages?root="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("root alias status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing root status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestTaskMessageAPI_Cancel(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages",
		`{"root_id":"`+rootID+`","body":"稍后取消"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	messageID := decodeTaskMessage(t, rec).Message.ID
	rec = doReq(t, h, http.MethodDelete, "/api/tasks/"+taskID+"/messages/"+messageID+"?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancel body=%s, want cancelled=true", rec.Body.String())
	}
	// 已取消的消息再删：幂等返回 false。
	rec = doReq(t, h, http.MethodDelete, "/api/tasks/"+taskID+"/messages/"+messageID+"?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("recancel status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"cancelled":false`) {
		t.Fatalf("recancel body=%s, want cancelled=false", rec.Body.String())
	}
	// 取消后不再出现在未消费列表里。
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "稍后取消") {
		t.Fatalf("cancelled message still listed: %s", rec.Body.String())
	}
}
