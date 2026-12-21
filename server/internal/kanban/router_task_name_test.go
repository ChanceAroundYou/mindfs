package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRouterTaskNameUnits(t *testing.T) {
	cases := []struct {
		name string
		want int
	}{
		{"workflow展开收起", 5},
		{"修复 login 页面", 5},
		{"fix login-button", 2},
		{"一二三四五六七八九十", 10},
		{"", 0},
	}
	for _, c := range cases {
		if got := routerTaskNameUnits(c.name); got != c.want {
			t.Fatalf("routerTaskNameUnits(%q) = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestNormalizeRouterTaskName(t *testing.T) {
	cases := map[string]string{
		`「workflow展开收起」`:  "workflow展开收起",
		`"修复登录按钮..."`:     "修复登录按钮",
		`  调整  导出按钮  …  `: "调整 导出按钮",
	}
	for in, want := range cases {
		if got := normalizeRouterTaskName(in); got != want {
			t.Fatalf("normalizeRouterTaskName(%q) = %q, want %q", in, got, want)
		}
	}
}

func renameToolEnv(taskName string, kind RouterTriggerKind) (*routerToolEnv, *routerTurnCollector) {
	collector := newRouterTurnCollector(RouterConfig{}.Normalized())
	env := &routerToolEnv{
		brief: &SituationBrief{
			Trigger: RouterBriefTrigger{Kind: kind},
			Task:    RouterBriefTask{Name: taskName},
		},
		collector: collector,
	}
	return env, collector
}

func TestRouterRenameTaskRecordsSummarizedName(t *testing.T) {
	env, collector := renameToolEnv("", RouterTriggerUserMessage)
	out, err := env.renameTaskTool().Handler(context.Background(), json.RawMessage(`{"name":"「workflow展开收起」"}`))
	if err != nil {
		t.Fatalf("rename handler: %v", err)
	}
	if !strings.Contains(out, "recorded") {
		t.Fatalf("output = %q, want recorded", out)
	}
	actions := collector.snapshot()
	if len(actions) != 1 || actions[0].Kind != RouterActionRenameTask || actions[0].TaskName != "workflow展开收起" {
		t.Fatalf("actions = %#v, want one rename_task with the normalized name", actions)
	}
}

func TestRouterRenameTaskRejectsLongNameWithoutRecording(t *testing.T) {
	env, collector := renameToolEnv("", RouterTriggerUserMessage)
	_, err := env.renameTaskTool().Handler(context.Background(), json.RawMessage(`{"name":"一二三四五六七八九十一"}`))
	if err == nil || !strings.Contains(err.Error(), "显示单位") {
		t.Fatalf("err = %v, want display-unit rejection", err)
	}
	if actions := collector.snapshot(); len(actions) != 0 {
		t.Fatalf("actions = %#v, want none recorded", actions)
	}
}

func TestRouterRenameTaskRejectsNamedTaskAndEventTurn(t *testing.T) {
	named, _ := renameToolEnv("用户起的名字", RouterTriggerUserMessage)
	if _, err := named.renameTaskTool().Handler(context.Background(), json.RawMessage(`{"name":"新名字"}`)); err == nil ||
		!strings.Contains(err.Error(), "已有名字") {
		t.Fatalf("err = %v, want named-task rejection", err)
	}

	event, _ := renameToolEnv("", RouterTriggerTurnSettled)
	if _, err := event.renameTaskTool().Handler(context.Background(), json.RawMessage(`{"name":"新名字"}`)); err == nil ||
		!strings.Contains(err.Error(), "user message turn") {
		t.Fatalf("err = %v, want event-turn rejection", err)
	}
}

func TestValidateRouterActionsRenameRules(t *testing.T) {
	brief := &SituationBrief{}
	config := RouterConfig{}.Normalized()
	ok := []RouterAction{
		{Seq: 0, Kind: RouterActionSay, Body: "好的", Purpose: "chat"},
		{Seq: 1, Kind: RouterActionRenameTask, TaskName: "workflow展开收起"},
	}
	if err := validateRouterActions(brief, ok, config); err != nil {
		t.Fatalf("rename beside say should validate: %v", err)
	}

	twice := []RouterAction{
		{Seq: 0, Kind: RouterActionRenameTask, TaskName: "一个名字"},
		{Seq: 1, Kind: RouterActionRenameTask, TaskName: "另一个名字"},
	}
	// 每轮一次 rename 的上限已按 2026-12-17 裁决移除（spec：不用动作次数限制
	// Router 的流程选择）；名字本身仍要站得住。
	if err := validateRouterActions(brief, twice, config); err != nil {
		t.Fatalf("two renames should validate: %v", err)
	}

	long := []RouterAction{{Seq: 0, Kind: RouterActionRenameTask, TaskName: "一二三四五六七八九十一"}}
	if err := validateRouterActions(brief, long, config); err == nil ||
		!strings.Contains(err.Error(), "max 10") {
		t.Fatalf("err = %v, want length rejection", err)
	}
}

func applyRenameDecision(t *testing.T, decision *RouterDecision) (*TaskStore, *ActivityService) {
	t.Helper()
	ctx := context.Background()
	store, svc, _, root := newWorkflowCommentFixture(t, decision.TaskID, "run-"+decision.TaskID, workflowCommentTestGraph)
	activity, err := svc.ActivityServiceForRoot(root.ID)
	if err != nil {
		t.Fatalf("ActivityServiceForRoot: %v", err)
	}
	user, err := activity.QueueUserActivity(ctx, decision.TaskID, "加上workflow级的展开收起", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("QueueUserActivity: %v", err)
	}
	decision.RootID = root.ID
	decision.UserActivityID = user.ID
	decision.TurnID = "msg:" + user.ID
	decision.TriggerKind = RouterTriggerUserMessage
	decision.Status = RouterDecisionApplying
	if err := NewRouterStore(store.db).InsertDecision(ctx, decision); err != nil {
		t.Fatalf("InsertDecision: %v", err)
	}
	return store, activity
}

func TestRenameCoexistsWithAskUserAndSay(t *testing.T) {
	collector := newRouterTurnCollector(RouterConfig{}.Normalized())
	if _, err := collector.record(RouterAction{Kind: RouterActionAskUser, Body: "要 A 还是 B？"}); err != nil {
		t.Fatalf("record ask_user: %v", err)
	}
	if _, err := collector.record(RouterAction{Kind: RouterActionRenameTask, TaskName: "登录页跳转"}); err != nil {
		t.Fatalf("rename after ask_user must be allowed: %v", err)
	}
	if _, err := collector.record(RouterAction{Kind: RouterActionSay, Body: "好的"}); err != nil {
		t.Fatalf("say after rename must be allowed: %v", err)
	}
	if actions := collector.snapshot(); len(actions) != 3 {
		t.Fatalf("actions = %#v, want ask + rename + say", actions)
	}
}

func TestRouterRenameTaskOnlyUsesTheFirstUserMessage(t *testing.T) {
	ctx := context.Background()
	store, _, _, root := newWorkflowCommentFixture(t, "task-late-name", "run-late-name", workflowCommentTestGraph)
	activities := NewActivityStore(store.db)
	insert := func(id string) {
		t.Helper()
		if err := activities.Insert(ctx, &TaskActivity{
			ID: id, TaskID: "task-late-name", RootID: root.ID,
			Type: ActivityTypeUserMessage, Role: RoleUser, Body: id, Status: ActivityStatusCompleted,
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	env := &routerToolEnv{
		store:     store,
		brief:     &SituationBrief{Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage}, Task: RouterBriefTask{ID: "task-late-name"}},
		collector: newRouterTurnCollector(RouterConfig{}),
	}
	tool := env.renameTaskTool()

	insert("act-first")
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"workflow展开收起"}`)); err != nil {
		t.Fatalf("first user message should be nameable: %v", err)
	}
	insert("act-later")
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"继续"}`)); err == nil ||
		!strings.Contains(err.Error(), "首条") {
		t.Fatalf("err = %v, want first-message rejection", err)
	}
}

func TestRouterRenameGuidanceAndToolExposed(t *testing.T) {
	prompt := RouterDeveloperInstructions()
	for _, want := range []string{"router_update_task", "≤10 个显示单位", "已有名字"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("提示词缺少 %q", want)
		}
	}
	env := &routerToolEnv{brief: &SituationBrief{}, collector: newRouterTurnCollector(RouterConfig{})}
	tool := toolByName(t, env, "router_update_task")
	if tool.Class != RouterToolWrite {
		t.Fatalf("router_update_task class = %s, want write", tool.Class)
	}
}

func TestApplyRouteRenameTaskOnlyFillsEmptyNameOnce(t *testing.T) {
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-rename", TaskID: "task-rename",
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionRenameTask, TaskName: "workflow展开收起"}},
	}
	store, activity := applyRenameDecision(t, decision)
	notified := 0
	activity.SetTaskCardNotifier(func(_ context.Context, _, taskID string) {
		if taskID != "task-rename" {
			t.Fatalf("notified task %q", taskID)
		}
		notified++
	})
	for i := 0; i < 2; i++ {
		if err := activity.ApplyRouteActions(ctx, decision); err != nil {
			t.Fatalf("ApplyRouteActions #%d: %v", i+1, err)
		}
	}
	task, err := store.GetTask(ctx, "task-rename")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Name != "workflow展开收起" {
		t.Fatalf("task name = %q, want %q", task.Name, "workflow展开收起")
	}
	if notified != 1 {
		t.Fatalf("notified %d times, want exactly 1", notified)
	}
}

func TestApplyRouteRenameTaskNeverOverwritesExistingName(t *testing.T) {
	ctx := context.Background()
	decision := &RouterDecision{
		ID: "decision-rename-existing", TaskID: "task-rename-existing",
		Actions: []RouterAction{{Seq: 0, Kind: RouterActionRenameTask, TaskName: "Router 起的名"}},
	}
	store, activity := applyRenameDecision(t, decision)
	task, err := store.GetTask(ctx, "task-rename-existing")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	task.Name = "用户起的名字"
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	if err := activity.ApplyRouteActions(ctx, decision); err != nil {
		t.Fatalf("ApplyRouteActions: %v", err)
	}
	task, err = store.GetTask(ctx, "task-rename-existing")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Name != "用户起的名字" {
		t.Fatalf("task name = %q, want the user's name preserved", task.Name)
	}
}
