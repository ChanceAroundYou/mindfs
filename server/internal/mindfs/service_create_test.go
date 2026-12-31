package mindfs

import (
	"context"
	"strings"
	"testing"
)

// 建任务 = 建一张对话卡 + 把首条留言持久进 message_queue。任务本身没有阶段：
// 状态是这一轮运行的投影，初始停在 pending。新运行时不再写 task_activities：
// 留言真值是队列行，会话正文在 Router Session 转录里。
func TestCreateTaskCreatesConversationWithFirstMessage(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID: root.ID,
		Name:   "修登录按钮",
		Input:  "broken button",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if detail.Task.Status != StatusPending {
		t.Fatalf("task status=%s, want pending", detail.Task.Status)
	}
	if detail.Task.Name != "修登录按钮" {
		t.Fatalf("task name=%q, want 修登录按钮", detail.Task.Name)
	}
	// 新任务不记录模板来源（模板库已下线），也绝不写阶段字段。
	if detail.Task.TaskTemplateID != "" || detail.Task.TaskTemplateName != "" {
		t.Fatalf("new tasks must not record a template source, got %q/%q",
			detail.Task.TaskTemplateID, detail.Task.TaskTemplateName)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	if msg.Body != "broken button" {
		t.Fatalf("queued message body=%q, want broken button", msg.Body)
	}
	if !strings.HasPrefix(msg.IdempotencyKey, taskMessageKeyPrefixFresh) {
		t.Fatalf("idempotency key=%q, want a taskmsg: key", msg.IdempotencyKey)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// 没给输入就只建一张空卡：不产生留言，请求也不报错（面板允许先建卡、后留言）。
func TestCreateTaskWithoutInputCreatesEmptyCard(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID, Name: "空卡"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if detail.Task.Status != StatusPending {
		t.Fatalf("task status=%s, want pending", detail.Task.Status)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	rows, err := store.MessageQueue().ListPending(ctx, detail.Task.ID)
	if err != nil || len(rows) != 0 {
		t.Fatalf("queue=%v err=%v（没有输入就没有留言）", rows, err)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

func TestCreateTaskRequiresRootID(t *testing.T) {
	svc, _ := newTestService(t, &fakeRunner{})
	if _, err := svc.CreateTask(context.Background(), CreateTaskInput{Input: "go"}); err == nil {
		t.Fatal("CreateTask must reject an empty root_id")
	}
}

// worktree 选项原样落库：它们决定这一轮对话在哪个工作树里跑。
func TestCreateTaskStoresWorktreeOptions(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:             root.ID,
		CreateWorktree:     true,
		WorktreeBranchMode: "existing",
		WorktreeBranch:     "task-login",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !detail.Task.CreateWorktree || detail.Task.WorktreeBranch != "task-login" {
		t.Fatalf("worktree options lost: %+v", detail.Task)
	}
}

// 勾掉「立即执行」：留言带 deferred 标记入队、不进 Router lane，任务停在
// 「待开始」；等用户点「立即执行」再派发。task_activities 不再留排队行。
func TestCreateTaskStartImmediatelyFalseQueuesFirstMessage(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:           root.ID,
		Input:            "晚点再跑",
		StartImmediately: &start,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if detail.Task.Status != StatusPending {
		t.Fatalf("task status=%s, want pending", detail.Task.Status)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	if msg.Body != "晚点再跑" {
		t.Fatalf("queued message body=%q, want 晚点再跑", msg.Body)
	}
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if !payload.Deferred {
		t.Fatal("deferred first message must carry the deferred marker")
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// 「立即执行」把带 deferred 标记的最早留言清标派发一次；重复点击是幂等空操作。
func TestRunNowDispatchesQueuedFirstMessageOnce(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	created, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:           root.ID,
		Input:            "晚点再跑",
		StartImmediately: &start,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := svc.RunNow(ctx, MoveInput{RootID: root.ID, TaskID: created.Task.ID}); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, created.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.Deferred {
		t.Fatal("RunNow must clear the deferred marker before dispatching")
	}
	if _, err := svc.RunNow(ctx, MoveInput{RootID: root.ID, TaskID: created.Task.ID}); err != nil {
		t.Fatalf("second RunNow: %v", err)
	}
	again := onlyQueuedTaskMessage(t, svc, root.ID, created.Task.ID)
	if again.ID != msg.ID {
		t.Fatalf("second RunNow re-dispatched: %s -> %s", msg.ID, again.ID)
	}
	assertNoActivityRows(t, svc, root.ID, created.Task.ID)
}

// 新建面板的「选择工作流」：首条留言的工作流选择要随留言载荷一起落库。
// 排队路径尤其重要 —— 用户建完卡过一阵才点「立即执行」，那时选择只能从
// 留言载荷里恢复，不能重新问一遍界面。
func TestCreateTaskQueuedFirstMessageKeepsWorkflowChoice(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:            root.ID,
		Input:             "跑 debug 流程",
		StartImmediately:  &start,
		WorkflowChoice:    CommentWorkflowChoiceSpecified,
		WorkflowVersionID: "workflow-debug:v1",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.WorkflowChoice != CommentWorkflowChoiceSpecified {
		t.Fatalf("workflow choice=%q, want specified", payload.WorkflowChoice)
	}
	if payload.WorkflowVersionID != "workflow-debug:v1" {
		t.Fatalf("workflow version=%q, want workflow-debug:v1", payload.WorkflowVersionID)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// 新建面板选中的 Agent 要随首条留言一起落库。排队路径尤其重要：勾掉「立即执行」
// 时派发要等用户之后点按钮，Agent 只能从留言载荷里恢复。
func TestCreateTaskForwardsAgentToFirstActivity(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:           root.ID,
		Input:            "用 codex 跑",
		StartImmediately: &start,
		Agent:            "codex",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.Agent != "codex" {
		t.Fatalf("payload agent = %q, want codex", payload.Agent)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// 空选择归一化成 empty；此时即使带了版本 id 也不保存（只有 specified 才有意义）。
func TestCreateTaskBlankWorkflowChoiceNormalizesToEmpty(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:            root.ID,
		Input:             "随便走",
		StartImmediately:  &start,
		WorkflowChoice:    "   ",
		WorkflowVersionID: "workflow-debug:v1",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.WorkflowChoice != CommentWorkflowChoiceEmpty {
		t.Fatalf("workflow choice=%q, want empty", payload.WorkflowChoice)
	}
	if payload.WorkflowVersionID != "" {
		t.Fatalf("workflow version=%q, want empty for an auto choice", payload.WorkflowVersionID)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// 非法选择不许被悄悄吞成 empty：界面传错值时要当场报出来，否则用户选了工作流、
// 实际却走了 Router 自动挑选。
func TestCreateTaskRejectsUnknownWorkflowChoice(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	start := false
	_, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:           root.ID,
		Input:            "x",
		StartImmediately: &start,
		WorkflowChoice:   "bogus",
	})
	if err == nil {
		t.Fatal("CreateTask accepted workflow_choice=bogus")
	}
}

// 排队留言真的带着当初选的工作流跑起来：派发时从留言载荷恢复版本，不是重新问
// Router 挑一个。这里用一条只有 notify 节点的 workflow —— 不派 Agent 也能看出
// Run 建在了那个版本上。
func TestRunNowDispatchesQueuedFirstMessageWithSavedWorkflowVersion(t *testing.T) {
	ctx := context.Background()
	svc, root := newTestService(t, &fakeRunner{})
	svc.Workflows = NewWorkflowStoreAt(t.TempDir())
	versionID := publishTestVersion(t, svc, WorkflowDefinition{
		Nodes: []WorkflowNode{wfNode("notify", NodeKindNotify)},
	})
	start := false
	detail, err := svc.CreateTask(ctx, CreateTaskInput{
		RootID:            root.ID,
		Input:             "跑这个流程",
		StartImmediately:  &start,
		WorkflowChoice:    CommentWorkflowChoiceSpecified,
		WorkflowVersionID: versionID,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := svc.RunNow(ctx, MoveInput{RootID: root.ID, TaskID: detail.Task.ID, Reason: "test"}); err != nil {
		t.Fatalf("RunNow: %v", err)
	}
	if err := svc.WaitRunflowIdle(ctx, root.ID, detail.Task.ID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	runs, err := store.ListRunflowsForTask(ctx, detail.Task.ID)
	if err != nil {
		t.Fatalf("ListRunflowsForTask: %v", err)
	}
	if len(runs) != 0 {
		t.Fatal("started a workflow without a Router decision")
	}
	msg := onlyQueuedTaskMessage(t, svc, root.ID, detail.Task.ID)
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.WorkflowVersionID != versionID {
		t.Fatalf("lost queued version: %q, want %q", payload.WorkflowVersionID, versionID)
	}
	assertNoActivityRows(t, svc, root.ID, detail.Task.ID)
}

// onlyQueuedTaskMessage 取任务里唯一一条待投递留言；没有或多于一条都判红。
func onlyQueuedTaskMessage(t *testing.T, svc *Service, rootID, taskID string) QueuedMessage {
	t.Helper()
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	rows, err := store.MessageQueue().ListPending(context.Background(), taskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("queued messages = %d, want exactly 1: %+v", len(rows), rows)
	}
	return rows[0]
}

// assertNoActivityRows 钉住「新运行时不再写 task_activities」：任务的活动行
// 必须为 0。
func assertNoActivityRows(t *testing.T, svc *Service, rootID, taskID string) {
	t.Helper()
	acts, err := svc.ListTaskActivities(context.Background(), rootID, taskID)
	if err != nil {
		t.Fatalf("ListTaskActivities: %v", err)
	}
	if len(acts) != 0 {
		t.Fatalf("task_activities rows leaked: %+v", acts)
	}
}
