package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

// Task 6 (Phase 2): Activity HTTP API.
//
// The plan's handler sketch holds one ActivityService/ActivityStore, but this
// repository is multi-account and every task store is per-root. The tests build
// the real per-root wiring (kanban.Service -> TaskStore -> ActivityService) and
// exercise the HTTP surface through Routes(), including the root_id scoping that
// the real frontend sends.
func activitiesHandler(t *testing.T) (http.Handler, *kanban.Service, string, string) {
	t.Helper()
	ctx := context.Background()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.Workflows = kanban.NewWorkflowStoreAt(t.TempDir())

	// One published workflow so workflow_choice=empty has a real target; the
	// notifier node needs no params and keeps the fixture minimal.
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{
		{ID: "done", Name: "done", Kind: kanban.NodeKindNotify},
	}}
	if _, err := svc.Workflows.CreateDraft(ctx, "workflow-1", "", "tester", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := svc.Workflows.PublishDraft(ctx, "workflow-1", "r1", "tester"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	// Add metadata and fake LLM so the recommender can select workflow-1.
	if err := svc.Workflows.UpdateMeta(ctx, "workflow-1", &kanban.WorkflowMeta{
		Name:              "Test workflow",
		Description:       "Simple test workflow",
		AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	svc.SetWorkflowLLM(fakeWorkflowRecommenderLLM{workflowID: "workflow-1"})

	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{
		RootID: root.ID, Input: "", // empty to avoid triggering background activity goroutine
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	// 创建留言会异步派发回合，回合再唤醒 workflow driver。两条都是后台 goroutine，
	// 断言完就拆 TempDir 会撞上「driver 还在写库」。先等回合退出（此时 driver 一定
	// 已注册），再等 driver 空闲。
	t.Cleanup(func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.WaitActivityTurnsIdle(waitCtx)
		_ = svc.WaitWorkflowRunIdle(waitCtx, root.ID, detail.Task.ID)
	})
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()
	return h, svc, root.ID, detail.Task.ID
}

func TestActivityAPI_Create(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)

	body := `{"root_id":"` + rootID + `","body":"请修复 bug","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/activities", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	out := decodeBody(t, rec)
	user, ok := out["user_activity"].(map[string]any)
	if !ok || user == nil {
		t.Fatalf("user_activity missing: %s", rec.Body.String())
	}
	agent, ok := out["agent_activity"].(map[string]any)
	if !ok || agent == nil {
		t.Fatalf("agent_activity missing: %s", rec.Body.String())
	}
	if user["type"] != kanban.ActivityTypeUserMessage || user["body"] != "请修复 bug" {
		t.Fatalf("user activity = %+v", user)
	}
	if agent["type"] != kanban.ActivityTypeAgentReply {
		t.Fatalf("agent activity = %+v", agent)
	}
	if agent["run_id"] == "" || agent["run_id"] == nil {
		t.Fatalf("agent activity not linked to a run: %+v", agent)
	}
}

// Review Focus #1: 空留言必须 400，且在校验 root/task 之前就拒绝 —— 表单空提交
// 不该因为别处参数缺失而变成另一种错误。
func TestActivityAPI_Create_EmptyBody(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)

	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty", `{"body":"","workflow_choice":"empty"}`, "body cannot be empty"},
		{"whitespace", `{"root_id":"` + rootID + `","body":"   ","workflow_choice":"empty"}`, "body cannot be empty"},
		{"invalid choice", `{"body":"hi","workflow_choice":"bogus"}`, "invalid workflow_choice"},
		{"missing root", `{"body":"hi","workflow_choice":"empty"}`, "root_id required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/activities", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("body=%s, want %q", rec.Body.String(), tc.want)
			}
		})
	}
}

func TestActivityAPI_List(t *testing.T) {
	h, svc, rootID, taskID := activitiesHandler(t)

	body := `{"root_id":"` + rootID + `","body":"hello","workflow_choice":"empty"}`
	if rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/activities", body); rec.Code != http.StatusOK {
		t.Fatalf("seed create status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 留言会异步派发回合，回合再唤醒 workflow driver；两次 GET 之间若正好追加系统
	// 事件，root= 与 root_id= 就不是同一快照（并行跑包时必现）。先等回合退出（此时
	// driver 已注册）再等 driver 空闲，和 fixture 的 Cleanup 同一顺序。
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.WaitActivityTurnsIdle(waitCtx); err != nil {
		t.Fatalf("wait activity turns idle: %v", err)
	}
	if err := svc.WaitWorkflowRunIdle(waitCtx, rootID, taskID); err != nil {
		t.Fatalf("wait workflow run idle: %v", err)
	}

	rec := doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/activities?root="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	rootItems := activityItems(t, decodeBody(t, rec))
	if !containsActivityBody(rootItems, "hello") {
		t.Fatalf("列表里找不到种子留言 hello: %+v", rootItems)
	}

	// root_id 是 comments 端点的别名约定：必须和 root= 命中同一批活动。
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/activities?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("root_id alias status=%d body=%s", rec.Code, rec.Body.String())
	}
	aliasItems := activityItems(t, decodeBody(t, rec))
	if !sameActivityIDs(rootItems, aliasItems) {
		t.Fatalf("root_id 别名结果与 root= 不一致: root=%v alias=%v",
			activityIDs(rootItems), activityIDs(aliasItems))
	}

	// Without a root the activities cannot be scoped to a task store.
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/activities", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing root status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func activityItems(t *testing.T, out map[string]any) []any {
	t.Helper()
	items, ok := out["activities"].([]any)
	if !ok {
		t.Fatalf("activities = %v, want array", out["activities"])
	}
	return items
}

func containsActivityBody(items []any, body string) bool {
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["body"] == body {
			return true
		}
	}
	return false
}

func activityIDs(items []any) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			if id, ok := m["id"].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func sameActivityIDs(a, b []any) bool {
	as := make(map[string]struct{}, len(a))
	for _, id := range activityIDs(a) {
		as[id] = struct{}{}
	}
	bs := make(map[string]struct{}, len(b))
	for _, id := range activityIDs(b) {
		bs[id] = struct{}{}
	}
	if len(as) != len(bs) {
		return false
	}
	for id := range as {
		if _, ok := bs[id]; !ok {
			return false
		}
	}
	return true
}

func TestActivityAPI_Get(t *testing.T) {
	h, _, rootID, taskID := activitiesHandler(t)

	body := `{"root_id":"` + rootID + `","body":"detail","workflow_choice":"empty"}`
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+taskID+"/activities", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("seed create status=%d body=%s", rec.Code, rec.Body.String())
	}
	user := decodeBody(t, rec)["user_activity"].(map[string]any)
	activityID := user["id"].(string)

	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/activities/"+activityID+"?root_id="+rootID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", rec.Code, rec.Body.String())
	}
	got := decodeBody(t, rec)
	if got["id"] != activityID || got["body"] != "detail" {
		t.Fatalf("activity = %+v", got)
	}

	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+taskID+"/activities/missing?root_id="+rootID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown activity status=%d body=%s, want 404", rec.Code, rec.Body.String())
	}
}
