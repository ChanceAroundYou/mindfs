package notify

import "testing"

func TestBuildSessionPayloadDistinguishesTaskAskUser(t *testing.T) {
	payload := BuildSessionPayload(SessionNotification{
		Type:         "session.ask_user",
		SessionTitle: "任务会话",
		TaskSession:  true,
	})
	if payload.Title != "任务会话 · 任务需要你回答" {
		t.Fatalf("任务会话提问标题 = %q", payload.Title)
	}
}

func TestBuildTaskPayloadUsesTerminalStatusTitle(t *testing.T) {
	cases := map[string]string{
		"success":   "看板任务 · 任务完成",
		"fail":      "看板任务 · 任务失败",
		"cancelled": "看板任务 · 任务已取消",
	}
	for status, want := range cases {
		payload := BuildTaskPayload(TaskNotification{
			RootID:     "root-1",
			TaskID:     "task-1",
			TaskTitle:  "看板任务",
			SessionKey: "sess-1",
			Status:     status,
			Summary:    "结果摘要",
		})
		if payload.Title != want {
			t.Fatalf("status=%s title=%q want %q", status, payload.Title, want)
		}
		if payload.Type == "" || payload.Tag == "" {
			t.Fatalf("status=%s payload missing type/tag: %#v", status, payload)
		}
		if payload.URL != "./?root=root-1&session=sess-1" {
			t.Fatalf("status=%s url=%q", status, payload.URL)
		}
	}
	if payload := BuildTaskPayload(TaskNotification{Status: "waiting_user"}); payload.Type != "" {
		t.Fatalf("非终态不应生成任务提醒: %#v", payload)
	}
}
