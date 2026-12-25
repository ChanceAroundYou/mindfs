package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

// TestLCRouter228HTTPMessages 覆盖 /api/tasks/{id}/messages 的 2b 扩展：
// 项目主对话复用入口但不创建空 Task、原文/附件引用与来源字段透传、幂等/同文新
// 回复，以及 A 层 RunRouterTurn 在进入会话前校验并拆分结构化封套。
func TestLCRouter228HTTPMessages(t *testing.T) {
	t.Run("project_main_dialog_no_task", func(t *testing.T) {
		h, svc, rootID, taskID := activitiesHandler(t)
		ctx := context.Background()
		raw := "  项目主对话原文，保留首尾空白  \n"
		body, _ := json.Marshal(map[string]any{
			"root_id": rootID, "body": raw, "scope": "project", "client_message_id": "http-proj-1",
			"reply_id": "http-reply-1", "source": "desktop", "origin": "user_input", "timeline": "main",
			"project_id": "proj_api_2b", "node_id": "node-local", "root_instance": "ri-api", "revision": 2,
			"attachments": []kanban.ProjectDialogAttachment{
				{Order: 8, Kind: "image", Name: "图二", Source: "desktop", Ref: "att-b"},
				{Order: 3, Kind: "file", Name: "文件一", Source: "desktop", Ref: "att-a"},
			},
		})
		rec := doReq(t, h, http.MethodPost, "/api/tasks/project:proj_api_2b/messages", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("project post status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Message kanban.ProjectDialogMessage `json:"message"`
			Queued  bool                        `json:"queued"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode project post: %v body=%s", err, rec.Body.String())
		}
		if !resp.Queued || resp.Message.Body != raw || resp.Message.ProjectID != "proj_api_2b" ||
			resp.Message.ContextKey != kanban.ProjectMainContextKey || resp.Message.OwnerID != kanban.ProjectMainContextKey {
			t.Fatalf("project post response = %+v", resp)
		}
		if resp.Message.ReplyID != "http-reply-1" || resp.Message.Source != "desktop" ||
			resp.Message.Origin != kanban.ProjectDialogOriginUser || resp.Message.Timeline != "main" ||
			resp.Message.Sequence != 1 {
			t.Fatalf("project message metadata = %+v", resp.Message)
		}
		if len(resp.Message.Attachments) != 2 || resp.Message.Attachments[0].Ref != "att-b" ||
			resp.Message.Attachments[0].Order != 1 || resp.Message.Attachments[1].Ref != "att-a" ||
			resp.Message.Attachments[1].Order != 2 {
			t.Fatalf("attachments = %+v, want preserved input order", resp.Message.Attachments)
		}
		// 项目主对话不创建空 Task（路径 ID 与独立项目 ID 都不存在任务行）。
		if _, err := svc.GetTask(ctx, rootID, "project:proj_api_2b"); err == nil {
			t.Fatal("project main dialog created a task with path id")
		}
		if _, err := svc.GetTask(ctx, rootID, "proj_api_2b"); err == nil {
			t.Fatal("project main dialog created a task with project id")
		}
		// 幂等：同 client id 不新增；同文新 client id 生成新行。
		rec = doReq(t, h, http.MethodPost, "/api/tasks/project:proj_api_2b/messages", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("idempotent project post status=%d body=%s", rec.Code, rec.Body.String())
		}
		var dupe struct {
			Message kanban.ProjectDialogMessage `json:"message"`
			Queued  bool                        `json:"queued"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &dupe); err != nil {
			t.Fatalf("decode idempotent project post: %v", err)
		}
		if dupe.Queued || dupe.Message.ID != resp.Message.ID || dupe.Message.Body != raw {
			t.Fatalf("idempotent project post = %+v", dupe)
		}
		newBody, _ := json.Marshal(map[string]any{
			"root_id": rootID, "body": raw, "scope": "project", "client_message_id": "http-proj-2",
			"reply_id": "http-reply-2", "source": "desktop", "origin": "user_input", "timeline": "main",
		})
		rec = doReq(t, h, http.MethodPost, "/api/tasks/project:proj_api_2b/messages", string(newBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("second project post status=%d body=%s", rec.Code, rec.Body.String())
		}
		var same struct {
			Message kanban.ProjectDialogMessage `json:"message"`
			Queued  bool                        `json:"queued"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &same); err != nil || !same.Queued ||
			same.Message.ID == resp.Message.ID || same.Message.Sequence != 2 || same.Message.Body != raw {
			t.Fatalf("same-text new project message = %+v err=%v", same, err)
		}
		// 未携带绑定的旧客户端沿用当前上下文，显式旧代次不能覆盖当前目标。
		stale, _ := json.Marshal(map[string]any{
			"root_id": rootID, "body": "stale", "revision": 1, "client_message_id": "old-target",
		})
		rec = doReq(t, h, http.MethodPost, "/api/tasks/project:proj_api_2b/messages", string(stale))
		if rec.Code != http.StatusConflict {
			t.Fatalf("stale project binding status=%d", rec.Code)
		}
		// GET 复用同一入口：project_id 查询参数 + 默认 project-main 上下文。
		rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/messages?root_id="+rootID+
			"&project_id=proj_api_2b&context_key="+kanban.ProjectMainContextKey, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("project list status=%d body=%s", rec.Code, rec.Body.String())
		}
		var list struct {
			Messages []kanban.ProjectDialogMessage `json:"messages"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Messages) != 2 ||
			list.Messages[0].Body != raw || list.Messages[1].Body != raw {
			t.Fatalf("project list = %+v err=%v", list, err)
		}
		// 空白正文 400；非法 context_key 400。
		blank, _ := json.Marshal(map[string]any{"root_id": rootID, "body": " \n\t ", "scope": "project", "project_id": "proj_api_2b"})
		rec = doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", string(blank))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "empty") {
			t.Fatalf("blank project post status=%d body=%s", rec.Code, rec.Body.String())
		}
		badKey, _ := json.Marshal(map[string]any{
			"root_id": rootID, "body": "x", "scope": "project", "project_id": "proj_api_2b", "context_key": "../escape",
		})
		rec = doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", string(badKey))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad context key status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("task_message_metadata_forwarded", func(t *testing.T) {
		h, _, rootID, taskID := activitiesHandler(t)
		raw := "  任务留言保留原文  \n"
		body, _ := json.Marshal(map[string]any{
			"root_id": rootID, "body": raw, "client_message_id": "http-task-1",
			"reply_id": "task-reply-1", "reply_to_id": "task-reply-0",
			"source": "desktop", "origin": "user_input", "timeline": taskID,
			"attachments": []kanban.ProjectDialogAttachment{
				{Order: 7, Kind: "file", Name: "证据", Ref: "att-task-1"},
			},
		})
		rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/messages", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("task post status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Message kanban.TaskMessage `json:"message"`
			Queued  bool               `json:"queued"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode task post: %v body=%s", err, rec.Body.String())
		}
		if !resp.Queued || resp.Message.Body != raw ||
			resp.Message.Origin != "user_input" || resp.Message.Source != "desktop" ||
			resp.Message.Timeline != taskID || resp.Message.ReplyID != "task-reply-1" ||
			resp.Message.ReplyToID != "task-reply-0" {
			t.Fatalf("task message response = %+v", resp.Message)
		}
		if len(resp.Message.Attachments) != 1 || resp.Message.Attachments[0].Ref != "att-task-1" ||
			resp.Message.Attachments[0].Order != 1 {
			t.Fatalf("task message attachments = %+v", resp.Message.Attachments)
		}
	})

	t.Run("router_runtime_validates_envelope_before_session", func(t *testing.T) {
		_, svc, rootID, taskID := activitiesHandler(t)
		app := &AppContext{Kanban: svc}
		env := kanban.RouterPromptEnvelope{
			Version: 2, Kind: kanban.RouterPromptKindUser, MessageID: "m-api", TurnID: "turn-api",
			RawInput: "当前用户输入原文",
			Backgrounds: []kanban.RouterPromptBackground{
				{Source: "worker", Origin: kanban.ProjectDialogOriginSourceBackground, Body: "带来源背景"},
			},
		}
		rendered := kanban.RenderRouterPromptEnvelope(env)
		mutated := strings.Replace(rendered, "当前用户输入原文", "当前用户输入篡改", 1)
		if mutated == rendered {
			t.Fatal("test failed to mutate envelope body")
		}
		req := kanban.RouterAgentRequest{
			RootID: rootID, TaskID: taskID, SessionKey: "sess-api-2b",
			Prompt: mutated, DeveloperInstructions: "dev",
		}
		if _, err := app.RunRouterTurn(context.Background(), req); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Fatalf("task RunRouterTurn corrupted envelope error = %v, want digest mismatch", err)
		}
		turn := &kanban.ProjectContextTurn{
			ProjectID: "proj_api_2b", ContextKey: kanban.ProjectMainContextKey,
			OwnerID: kanban.ProjectMainContextKey, SessionKey: "sess-proj-2b", RootID: rootID,
		}
		projCtx := kanban.WithProjectContextTurn(context.Background(), turn)
		req.RootID = rootID
		if _, err := app.RunRouterTurn(projCtx, req); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Fatalf("project RunRouterTurn corrupted envelope error = %v, want digest mismatch", err)
		}
		// 旧非封套提示词仍透传（校验只拒绝损坏的新封套，不破坏兼容入口）。
		if _, _, structured, err := kanban.SplitRouterPromptForRuntime("plain legacy prompt", "legacy dev"); err != nil || structured {
			t.Fatalf("legacy prompt split = structured:%v err=%v", structured, err)
		}
	})

	// message_id 只读答复：绑定核对、项目隔离、撤权、未完成收据与坏证据。
	lcRouter228MessageResultCases(t)
}
