package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// S8 收尾事实核验（计划 §19.5 的 E03/E05/E09/E10）。
//
// 既有收尾用例几乎都从 FinishTaskWorktree / BeginFinishWorktree 入口进去，
// inspectWorktreeFinishFacts 只在回合末尾被顺带调一次；探针自己的字段
// （Uncommitted / Conflicts / 空目标 / 只读语义）此前没有直接断言。这一组
// 补的是那一层：判据本身对不对，以及重复核对会不会改状态。

// s8InspectFacts 读一次收尾事实；读不出当测试失败。
func s8InspectFacts(t *testing.T, svc *Service, rootID, taskID string) WorktreeFinishFacts {
	t.Helper()
	ctx := context.Background()
	store, err := svc.taskStore(rootID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	facts, err := svc.inspectWorktreeFinishFacts(ctx, store, task)
	if err != nil {
		t.Fatalf("inspectWorktreeFinishFacts: %v", err)
	}
	return facts
}

func s8Names(list []string, name string) bool {
	for _, item := range list {
		if strings.TrimSpace(item) == name {
			return true
		}
	}
	return false
}

func s8HeadSHA(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gitForTest(t, dir, "rev-parse", "HEAD"))
}

func s8BranchNames(t *testing.T, dir string) []string {
	t.Helper()
	out := strings.TrimSpace(gitForTest(t, dir, "for-each-ref", "--format=%(refname:short)", "refs/heads/"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// s8TrackedDirty 报主 checkout 里已跟踪文件的未提交改动。未跟踪的 `.worktree/`
// 容器目录不算——它必然存在，算进来每条用例都会误判。
func s8TrackedDirty(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gitForTest(t, dir, "status", "--porcelain", "--untracked-files=no"))
}

func s8WaitForEvent(t *testing.T, store *TaskStore, taskID, eventType string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		events, err := store.ListEvents(context.Background(), taskID)
		if err == nil {
			for _, event := range events {
				if event.Type == eventType {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s was never recorded", eventType)
}

// E03：worktree 里还有没提交的活时，事实必须点出是哪些文件，而不是含糊地说「没收尾」。
func TestFinishFactsLocateUncommittedWorktreeWork(t *testing.T) {
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := os.WriteFile(filepath.Join(worktreePath, "pending.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("seed uncommitted: %v", err)
	}

	facts := s8InspectFacts(t, svc, root.ID, taskID)
	if !facts.Applicable || facts.Finished {
		t.Fatalf("未提交的活被判成已收尾: %+v", facts)
	}
	if !s8Names(facts.Uncommitted, "pending.txt") {
		t.Fatalf("事实没有点出未提交文件: %+v", facts)
	}
	if !strings.Contains(facts.Reason, "未提交内容") || !strings.Contains(facts.Reason, "pending.txt") {
		t.Fatalf("收尾原因必须带上未提交文件: %q", facts.Reason)
	}

	// 提交之后事实要往前走一步（还剩合并），不能就地判成已完成。
	gitForTest(t, worktreePath, "add", "pending.txt")
	gitForTest(t, worktreePath, "commit", "-qm", "wip")
	committed := s8InspectFacts(t, svc, root.ID, taskID)
	if s8Names(committed.Uncommitted, "pending.txt") {
		t.Fatalf("提交之后仍报未提交: %+v", committed)
	}
	if !strings.Contains(committed.Reason, "尚未合并") {
		t.Fatalf("提交之后应报还没合并: %q", committed.Reason)
	}

	if err := mergeBranchForTest(worktreePath, "task-1"); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if done := s8InspectFacts(t, svc, root.ID, taskID); !done.Finished {
		t.Fatalf("合并之后应判已完成: %+v", done)
	}
}

// 收尾事实是只读判据：重复核对不能改仓库、任务或注册表。回合末尾和完成守卫都会
// 各核一次，探针若带副作用，「重复动作只执行一次」就无从谈起。
func TestFinishFactsRepeatInspectionChangesNothing(t *testing.T) {
	ctx := context.Background()
	svc, root, mainDir, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	entriesBefore, err := store.ListActiveWorktreeEntries(ctx, taskID)
	if err != nil {
		t.Fatalf("ListActiveWorktreeEntries: %v", err)
	}
	headBefore := s8HeadSHA(t, mainDir)
	branchesBefore := s8BranchNames(t, mainDir)

	first := s8InspectFacts(t, svc, root.ID, taskID)
	for i := 0; i < 3; i++ {
		if again := s8InspectFacts(t, svc, root.ID, taskID); !reflect.DeepEqual(first, again) {
			t.Fatalf("重复核对结果漂移: %+v -> %+v", first, again)
		}
	}
	if s8HeadSHA(t, mainDir) != headBefore {
		t.Fatal("核对动了主干 HEAD")
	}
	if got := s8BranchNames(t, mainDir); !reflect.DeepEqual(branchesBefore, got) {
		t.Fatalf("核对动了分支: %v -> %v", branchesBefore, got)
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("核对把主干拖进了合并状态: %v", err)
	}
	if dirty := s8TrackedDirty(t, mainDir); dirty != "" {
		t.Fatalf("核对写了主干: %q", dirty)
	}
	entriesAfter, err := store.ListActiveWorktreeEntries(ctx, taskID)
	if err != nil {
		t.Fatalf("ListActiveWorktreeEntries: %v", err)
	}
	if !reflect.DeepEqual(entriesBefore, entriesAfter) {
		t.Fatalf("核对改了注册表: %+v -> %+v", entriesBefore, entriesAfter)
	}
	task := mustGetTask(t, svc, root.ID, taskID)
	if task.WorktreePath != worktreePath {
		t.Fatalf("核对改写了任务绑定: %q", task.WorktreePath)
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("核对拆掉了 worktree: %v", err)
	}
}

// E05：合并会冲突时，事实要给出冲突文件，判定本身不能把主干拖进合并状态。
func TestFinishFactsReportMergeConflictsAndLeaveRepoUntouched(t *testing.T) {
	svc, root, mainDir, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	if err := os.WriteFile(filepath.Join(mainDir, "note.txt"), []byte("from main\n"), 0o644); err != nil {
		t.Fatalf("seed main edit: %v", err)
	}
	gitForTest(t, mainDir, "commit", "-qam", "main edit")
	headBefore := s8HeadSHA(t, mainDir)

	facts := s8InspectFacts(t, svc, root.ID, taskID)
	if facts.Finished {
		t.Fatalf("会冲突的分支被判成已收尾: %+v", facts)
	}
	if !s8Names(facts.Conflicts, "note.txt") {
		t.Fatalf("事实没有报出冲突文件: %+v", facts)
	}
	if !strings.Contains(facts.Reason, "note.txt") {
		t.Fatalf("收尾原因必须带上冲突文件: %q", facts.Reason)
	}
	if len(facts.Uncommitted) != 0 {
		t.Fatalf("干净的 worktree 不该报未提交: %+v", facts.Uncommitted)
	}
	if s8HeadSHA(t, mainDir) != headBefore {
		t.Fatal("冲突判定动了主干 HEAD")
	}
	if _, err := os.Stat(filepath.Join(mainDir, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("冲突判定留下了 MERGE_HEAD: %v", err)
	}
	if dirty := s8TrackedDirty(t, mainDir); dirty != "" {
		t.Fatalf("冲突判定写了主干: %q", dirty)
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("冲突判定拆掉了 worktree: %v", err)
	}
}

// E09：任务勾了 worktree，但归属已清空且注册表没有活动项时，事实判「没有待收尾
// 的活」，并且一个 git 动作都不做——不伪造合并。
//
// 不能靠「建卡时不建树」造这个局面：CreateTask 勾了 worktree 就当场建树并登记，
// 所以只能从已经建好的树把归属清掉，这正是代码注释里的第二种 E09 形态。
func TestFinishFactsDoNotInventWorktreeWork(t *testing.T) {
	ctx := context.Background()
	svc, root, mainDir, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	if err := store.ClearWorktreeRefs(ctx, taskID); err != nil {
		t.Fatalf("ClearWorktreeRefs: %v", err)
	}
	// ClearWorktreeRefs 只清 path/root，分支名留在任务上；要造「归属彻底没有」
	// 的局面还得把分支一并清掉，否则探针仍按 task-1 报未合并。
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	task.WorktreeBranch = ""
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	entries, err := store.ListActiveWorktreeEntries(ctx, taskID)
	if err != nil {
		t.Fatalf("ListActiveWorktreeEntries: %v", err)
	}
	for _, entry := range entries {
		if _, err := store.UpdateWorktreeEntryState(ctx, taskID, entry.WorktreeID, WorktreeStateClosed, "", nil, ""); err != nil {
			t.Fatalf("close registry entry %s: %v", entry.WorktreeID, err)
		}
	}
	entries, err = store.ListActiveWorktreeEntries(ctx, taskID)
	if err != nil {
		t.Fatalf("ListActiveWorktreeEntries: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("归属清空后仍留着活动条目: %+v", entries)
	}

	headBefore := s8HeadSHA(t, mainDir)
	branchesBefore := s8BranchNames(t, mainDir)
	facts := s8InspectFacts(t, svc, root.ID, taskID)
	if !facts.Applicable || !facts.Finished {
		t.Fatalf("没有 worktree 的工作不能算待收尾: %+v", facts)
	}
	if !strings.Contains(facts.Reason, "没有待收尾") {
		t.Fatalf("原因应说明没有待收尾的 worktree: %q", facts.Reason)
	}
	// 不伪造合并：主干的 HEAD 与分支集合都原样。
	if s8HeadSHA(t, mainDir) != headBefore {
		t.Fatal("没有待收尾的活却动了主干 HEAD")
	}
	if got := s8BranchNames(t, mainDir); !reflect.DeepEqual(branchesBefore, got) {
		t.Fatalf("没有待收尾的活却动了分支: %v -> %v", branchesBefore, got)
	}

	// 没用 worktree 的普通任务：不适用，直接算已完成。
	plain, err := svc.CreateTask(ctx, CreateTaskInput{RootID: root.ID})
	if err != nil {
		t.Fatalf("CreateTask plain: %v", err)
	}
	plainFacts := s8InspectFacts(t, svc, root.ID, plain.Task.ID)
	if plainFacts.Applicable || !plainFacts.Finished {
		t.Fatalf("普通任务不该走 worktree 收尾判据: %+v", plainFacts)
	}
}

// finishTurnLeavesWork 是「agent 回了 done，但把活留在工作区没提交」的替身。
type finishTurnLeavesWork struct {
	mu    sync.Mutex
	calls int
	file  string
}

func (r *finishTurnLeavesWork) EnsureWorkflowNodeSession(_ context.Context, exec WorkflowNodeExecution) (string, error) {
	key := strings.TrimSpace(exec.BoundSessionKey)
	if key == "" {
		return "", errors.New("finish runner requires an existing bound session")
	}
	return key, nil
}

func (r *finishTurnLeavesWork) RunWorkflowNode(_ context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	if err := os.WriteFile(filepath.Join(exec.RuntimeRootPath, r.file), []byte("wip\n"), 0o644); err != nil {
		return WorkflowNodeResult{}, err
	}
	return WorkflowNodeResult{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "done"}}, nil
}

// E03 + E07：回合末尾以 Git 事实结算。agent 自称完成、活却还没提交时不能判成功，
// 也不能替用户把未提交内容清掉——那是下一步要接着处理的对象。
func TestFinishTurnDoesNotSettleWhileUncommittedWorkRemains(t *testing.T) {
	ctx := context.Background()
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	parkAtWaitingUser(t, svc, root.ID, taskID)
	if err := svc.SetTaskMainSessionKey(ctx, root.ID, taskID, "sess-main"); err != nil {
		t.Fatalf("SetTaskMainSessionKey: %v", err)
	}
	runner := &finishTurnLeavesWork{file: "pending.txt"}
	svc.SetWorkflowNodeRunner(runner)

	if _, err := svc.BeginFinishWorktree(ctx, BeginFinishInput{RootID: root.ID, TaskID: taskID}); err != nil {
		t.Fatalf("BeginFinishWorktree: %v", err)
	}
	waitFinishIdle(t, svc, root.ID, taskID)

	after := mustGetTask(t, svc, root.ID, taskID)
	if after.Status == StatusSuccess {
		t.Fatalf("还有未提交内容就结算成功: %+v", after)
	}
	if !strings.Contains(strings.TrimSpace(after.AuxFlags.SessionError), "pending.txt") {
		t.Fatalf("收尾失败必须报出未提交文件，session_error=%q", after.AuxFlags.SessionError)
	}
	if _, err := os.Stat(filepath.Join(worktreePath, "pending.txt")); err != nil {
		t.Fatalf("收尾失败把用户的未提交内容清掉了: %v", err)
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("收尾失败必须留下 worktree: %v", err)
	}
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	events, err := store.ListEvents(ctx, taskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	for _, event := range events {
		if event.Type == "finish_finished" {
			t.Fatal("Git 事实未完成时不得落 finish_finished")
		}
	}
}

// E10：收尾基础设施异常不能动已经成立的业务结果——任务终态、节点成功行、
// 工作树都保持原样，失败只落事件与可见错误。
func TestFinishInfrastructureFailureKeepsWorkflowNodeResults(t *testing.T) {
	ctx := context.Background()
	const runID = "run-s8-finish-infra"
	svc, root, _, worktreePath := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	graph := workflowAutoFinishTwoNodeGraph()
	attachWorkflowRun(t, store, taskID, runID, graph)
	build := startWorkflowAgentNode(t, store, runID, "build", "sess-build")
	review := startWorkflowAgentNode(t, store, runID, "review", "sess-review")
	settleWorkflowNode(t, svc, store, runID, graph.Nodes[0], build)
	settleWorkflowNode(t, svc, store, runID, graph.Nodes[1], review)

	svc.SetSessionRunningProbe(func(string) bool { return false })
	svc.SetAutoFinishEnabled(true)
	failing := newFinishTurnRunner(-1)
	failing.errs = []error{errors.New("finish infrastructure down")}
	svc.SetWorkflowNodeRunner(failing)

	if _, err := svc.setTaskStatus(ctx, root.ID, taskID, StatusSuccess, "task_completed", "", true); err != nil {
		t.Fatalf("set status: %v", err)
	}
	s8WaitForEvent(t, store, taskID, "finish_auto_failed")

	after := mustGetTask(t, svc, root.ID, taskID)
	if after.Status != StatusSuccess {
		t.Fatalf("收尾基础设施失败改写了业务结果: %s", after.Status)
	}
	if after.CompletedAt == "" {
		t.Fatal("收尾失败抹掉了任务完成时刻")
	}
	for _, node := range graph.Nodes {
		run, err := store.WorkflowNodeRunByKey(ctx, runID, node.ID, "", 0, 1)
		if err != nil {
			t.Fatalf("WorkflowNodeRunByKey(%s): %v", node.ID, err)
		}
		if run.Status != NodeRunSuccess {
			t.Fatalf("节点 %s 的成功结果被收尾失败改掉了: %s", node.ID, run.Status)
		}
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("收尾基础设施失败必须留下 worktree 供重试: %v", err)
	}
}

// E10：Git 事实读不到时，收尾判据必须 fail-closed —— 「读不出来」不等于「已收尾」，
// 否则完成守卫会拿基础设施故障当验收通过。
func TestFinishFactsFailClosedWhenGitFactsUnavailable(t *testing.T) {
	ctx := context.Background()
	svc, root, _, _ := finishFixture(t, "from worktree\n")
	taskID := mustTaskID(t, svc, root.ID)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("taskStore: %v", err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}

	// Roots 没配置 → taskWorktreeMainDir 直接失败，模拟收尾基础设施异常。
	broken := NewService(nil)
	broken.stores = map[string]*TaskStore{root.ID: store}
	facts, err := broken.inspectWorktreeFinishFacts(ctx, store, task)
	if err != nil {
		t.Fatalf("inspectWorktreeFinishFacts: %v", err)
	}
	if facts.Finished {
		t.Fatalf("Git 事实读不到却判成已收尾: %+v", facts)
	}
	if !strings.Contains(facts.Reason, "无法确认主仓库位置") {
		t.Fatalf("原因应说明读不到 Git 事实: %q", facts.Reason)
	}
}
