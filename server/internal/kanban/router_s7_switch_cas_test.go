package kanban

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
)

// S7 验收项 A08 / A09 的针对性补测（docs/plans/2026-12-19-router-led-lifecycle.md
// §9.3「切换 Workflow / Runflow」与 §12.1「统一 CAS 保护」）。
//
// A08 已有覆盖：新副本不继承旧副本的节点状态/输出/绑定
// （workflow_runflow_edit_attempt_test.go、workflow_runflow_contract_test.go）、
// 每任务至多一个活动 Runflow（task_store_workflow_runs_history_test.go）、
// supersede 冻结停在 waiting_user 的旧 Run（activity_service_test.go）。
// 缺的是 §9.3 里那句「旧 Runflow 保留历史可查，不再参与当前调度」：没有任何
// 测试断言切换之后调度只走新副本、旧副本原地不动、两份副本各自演化。
//
// A09 已有覆盖：顺序过期 revision 被拒（task_store_workflow_runs_test.go）、
// 图编辑 baseRevision 不符（workflow_test.go）、patch 过期 revision
// （workflow_agent_ops_test.go）、0 行更新按冲突处理
// （task_store_workflow_run_cas_test.go）、重排队失败整体回滚
// （runflow_edit_policy_regression_test.go）。缺的是真正的并发：多个写者钉住
// 同一个 revision 时只有一个能落库，且败者不留半截重排队。

// s7SwitchFixture 把任务推到「旧副本已结束」的切换前提：旧 Runflow 跑完一轮，
// 绑定仍指向它；调用方随后用另一份 Workflow 开新副本。
func s7SwitchFixture(t *testing.T) (*TaskStore, *Service, *WorkflowRun) {
	t.Helper()
	ctx := context.Background()
	store, svc, old, _ := newWorkflowAttemptFixture(t, "s7-switch-task", "s7-switch-old")
	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{
		outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "旧副本已完成"}}},
	})
	must(t, svc.AdvanceWorkflowRun(ctx, store, old.TaskID), "drive the old copy to a finished turn")
	finished, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "reload the old copy")
	if !isTerminalStatus(ProjectStatusFromRun(finished)) {
		t.Fatalf("old copy projects %q, want a terminal status so the switch is allowed", ProjectStatusFromRun(finished))
	}
	return store, svc, old
}

// s7NextCopyWorkflow 是切换时改用的一份新 Workflow 定义。
func s7NextCopyWorkflow() Workflow {
	return Workflow{ID: "wf-s7-next", Graph: WorkflowDefinition{
		Defaults: &WorkflowDefaults{Model: "sonnet"},
		Nodes:    []WorkflowNode{{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "复审"}}},
	}}
}

// A08：切换之后调度只认新副本，旧副本冻结成可查历史。
func TestRunflowSwitchLeavesTheOldCopyOutOfScheduling(t *testing.T) {
	ctx := context.Background()
	store, svc, old := s7SwitchFixture(t)

	before, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "snapshot the old copy")
	beforeRows, err := store.ListWorkflowNodeRuns(ctx, old.ID)
	must(t, err, "old copy node rows")
	if len(beforeRows) == 0 {
		t.Fatal("the old copy never ran a node; the fixture is wrong")
	}

	fresh, err := store.CreateWorkflowRunFromWorkflow(ctx, old.TaskID, s7NextCopyWorkflow())
	must(t, err, "create the new copy from another workflow")
	if bound, err := store.BoundWorkflowRunID(ctx, old.TaskID); err != nil || bound != fresh.ID {
		t.Fatalf("engine bound to %q (err=%v), want the new copy %q", bound, err, fresh.ID)
	}
	if served, err := store.WorkflowRunForTask(ctx, old.TaskID); err != nil || served.ID != fresh.ID {
		t.Fatalf("WorkflowRunForTask = %q (err=%v), want the new copy %q", served.ID, err, fresh.ID)
	}

	svc.SetWorkflowNodeRunner(&scriptedWorkflowNodeRunner{
		outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "新副本已完成"}}},
	})
	must(t, svc.AdvanceWorkflowRun(ctx, store, old.TaskID), "drive after the switch")

	after, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "reload the old copy after the switch")
	if after.Revision != before.Revision || after.GraphHash != before.GraphHash {
		t.Fatalf("the stopped copy moved: revision %d -> %d, graph %s -> %s",
			before.Revision, after.Revision, before.GraphHash, after.GraphHash)
	}
	if !maps.Equal(before.NodeStates, after.NodeStates) {
		t.Fatalf("the stopped copy changed states: %v -> %v", before.NodeStates, after.NodeStates)
	}
	afterRows, err := store.ListWorkflowNodeRuns(ctx, old.ID)
	must(t, err, "old copy node rows after the switch")
	if len(afterRows) != len(beforeRows) {
		t.Fatalf("the stopped copy gained node rows: %d -> %d", len(beforeRows), len(afterRows))
	}
	for _, row := range afterRows {
		if row.Status == NodeRunQueued || row.Status == NodeRunRunning {
			t.Fatalf("the stopped copy still holds a schedulable row: %+v", row)
		}
	}

	newRows, err := store.ListWorkflowNodeRuns(ctx, fresh.ID)
	must(t, err, "new copy node rows")
	if len(newRows) == 0 {
		t.Fatal("the new copy was never scheduled after the switch")
	}
	for _, row := range newRows {
		if row.RunID != fresh.ID {
			t.Fatalf("node row %q belongs to run %q, want %q", row.ID, row.RunID, fresh.ID)
		}
	}

	history, err := store.ListWorkflowRunsForTask(ctx, old.TaskID)
	must(t, err, "run history")
	if len(history) != 2 {
		t.Fatalf("history = %d runs, want both copies", len(history))
	}
	reloaded, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "the old copy must stay readable as history")
	if len(reloaded.NodeOutputs) == 0 {
		t.Fatal("the old copy lost its outputs from history")
	}
}

// A08：两份副本各自演化。编辑新副本不动旧副本，回写旧副本也不动新副本，
// 绑定始终留在新副本上。
func TestRunflowSwitchCopiesEvolveOnIndependentRevisions(t *testing.T) {
	ctx := context.Background()
	store, _, old := s7SwitchFixture(t)
	fresh, err := store.CreateWorkflowRunFromWorkflow(ctx, old.TaskID, s7NextCopyWorkflow())
	must(t, err, "create the new copy")

	oldBefore, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "snapshot the old copy")
	oldRows, err := store.ListWorkflowNodeRuns(ctx, old.ID)
	must(t, err, "old copy node rows")

	edited := runflowEditedGraph(t, WorkflowNode{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "复审两轮"}})
	// 走 store 层：Service 层编辑成功后会 Wake 一个异步 driver，那条 goroutine
	// 会和这里的顺序回写抢 WAL 写锁，测到的就不是 CAS 了。
	if err := store.EditWorkflowRunGraph(ctx, fresh.ID, fresh.Revision, edited); err != nil {
		t.Fatalf("edit the new copy: %v", err)
	}
	rev := fresh.Revision + 1

	oldAfter, err := store.WorkflowRunByID(ctx, old.ID)
	must(t, err, "reload the old copy")
	if oldAfter.Revision != oldBefore.Revision || oldAfter.GraphHash != oldBefore.GraphHash {
		t.Fatalf("editing the new copy moved the old copy: revision %d -> %d, graph %s -> %s",
			oldBefore.Revision, oldAfter.Revision, oldBefore.GraphHash, oldAfter.GraphHash)
	}
	oldRowsAfter, err := store.ListWorkflowNodeRuns(ctx, old.ID)
	must(t, err, "old copy node rows after the edit")
	if len(oldRowsAfter) != len(oldRows) {
		t.Fatalf("editing the new copy changed the old copy's node rows: %d -> %d", len(oldRows), len(oldRowsAfter))
	}

	// 旧副本按自己的 revision 链回写，不影响新副本，也不抢回绑定。
	stale := *oldAfter
	stale.NodeStates["build"] = NodeRunSuccess
	must(t, store.SaveWorkflowRun(ctx, &stale), "write the old copy on its own revision")
	freshAfter, err := store.WorkflowRunByID(ctx, fresh.ID)
	must(t, err, "reload the new copy")
	if freshAfter.Revision != rev || freshAfter.GraphHash != WorkflowGraphHash(edited) {
		t.Fatalf("writing the old copy moved the new copy: revision %d -> %d", rev, freshAfter.Revision)
	}
	if bound, err := store.BoundWorkflowRunID(ctx, old.TaskID); err != nil || bound != fresh.ID {
		t.Fatalf("engine rebound to %q (err=%v), want %q", bound, err, fresh.ID)
	}
}

// s7EditFixture 给编辑路径准备一个可重开一轮的失败节点：编辑会原地重排队它，
// 所以败者的半截重排队是可观测的。
//
// 图里放两个节点：两个编辑者各改一个，胜者重排队自己那个不会把另一个冻住，
// 于是败者只能被 revision CAS 拦下 —— 这才测到 CAS 本身。若两人都改同一个
// 节点，败者的读一旦落在胜者提交之后，会先撞 frozen-node 守卫（见
// TestConcurrentRunflowEditsKeepOneRevisionWinner 的说明）。
func s7EditFixture(t *testing.T) (*TaskStore, *Service, *WorkflowRun) {
	t.Helper()
	ctx := context.Background()
	svc, store, run, _ := newRunflowEditFixture(t)
	run.Graph.Nodes = append(run.Graph.Nodes, WorkflowNode{ID: "review", Kind: NodeKindAgent, Params: map[string]any{"prompt": "review-base"}})
	run.NodeStates["review"] = NodeRunPending
	row := NodeRun{ID: run.ID + ":build::1:1", RunID: run.ID, NodeID: "build", Attempt: 1, Status: NodeRunFail}
	must(t, store.UpsertWorkflowNodeRun(ctx, row), "seed a failed node run")
	run.NodeStates["build"] = NodeRunFail
	must(t, store.SaveWorkflowRun(ctx, run), "park the run on the failed node")
	return store, svc, run
}

// s7WithPrompt 在已存图上改一个节点的 prompt，其余节点保持字节相同：frozen
// 守卫按 JSON 逐节点比对，改了旁边节点就会误判成结构改动。
func s7WithPrompt(t *testing.T, graph WorkflowDefinition, nodeID, prompt string) WorkflowDefinition {
	t.Helper()
	out := cloneGraph(graph)
	for i := range out.Nodes {
		if out.Nodes[i].ID != nodeID {
			continue
		}
		params := maps.Clone(out.Nodes[i].Params)
		params["prompt"] = prompt
		out.Nodes[i].Params = params
		return out
	}
	t.Fatalf("graph has no node %q", nodeID)
	return WorkflowDefinition{}
}

func s7CountRequeueEvents(t *testing.T, ctx context.Context, store *TaskStore, runID string) int {
	t.Helper()
	events, err := store.ListWorkflowRunEvents(ctx, runID)
	must(t, err, "list run events")
	count := 0
	for _, ev := range events {
		if ev.Type == WorkflowEventNodeRequeued {
			count++
		}
	}
	return count
}

// A09：两个编辑者钉住同一个 revision 并发提交，只有一个能落库。
// §12.1 要求数据库条件更新是最终保护，不能只靠进程内 mutex。
func TestConcurrentRunflowEditsKeepOneRevisionWinner(t *testing.T) {
	ctx := context.Background()
	store, _, run := s7EditFixture(t)
	base := run.Revision
	requeuesBefore := s7CountRequeueEvents(t, ctx, store, run.ID)

	stored, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "read the stored graph")
	// 编辑者 A 改 build（那条失败行会被原地重排队），编辑者 B 改 review。
	graphs := []WorkflowDefinition{
		s7WithPrompt(t, stored.Graph, "build", "writer-A"),
		s7WithPrompt(t, stored.Graph, "review", "writer-B"),
	}
	errs := make([]error, len(graphs))
	var wg sync.WaitGroup
	for i, graph := range graphs {
		wg.Add(1)
		go func(i int, graph WorkflowDefinition) {
			defer wg.Done()
			// store 层：Service 层的 Wake 会拉起异步 driver，抢的是 WAL 写锁，
			// 那不是 CAS 要判的东西。
			errs[i] = store.EditWorkflowRunGraph(ctx, run.ID, base, graph)
		}(i, graph)
	}
	wg.Wait()

	winner := -1
	for i, err := range errs {
		switch {
		case err == nil:
			if winner >= 0 {
				t.Fatalf("two editors both won: errs=%v", errs)
			}
			winner = i
		case !errors.Is(err, ErrRunConflict):
			t.Fatalf("loser %d err = %v, want ErrRunConflict", i, err)
		}
	}
	if winner < 0 {
		t.Fatalf("no editor won: errs=%v", errs)
	}

	after, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "reload after the race")
	if after.Revision != base+1 {
		t.Fatalf("revision = %d, want exactly one winner's bump to %d", after.Revision, base+1)
	}
	for i := range graphs {
		nodeID := "review"
		want := "writer-B"
		if i == 0 {
			nodeID, want = "build", "writer-A"
		}
		node, ok := after.Graph.node(nodeID)
		if !ok {
			t.Fatalf("the stored graph lost node %q", nodeID)
		}
		got := fmt.Sprint(node.Params["prompt"])
		if i == winner {
			if got != want {
				t.Fatalf("winner's %q prompt = %q, want %q", nodeID, got, want)
			}
			continue
		}
		untouched, _ := stored.Graph.node(nodeID)
		if untouched.Params["prompt"] != node.Params["prompt"] {
			t.Fatalf("loser's edit of %q landed: %v -> %v", nodeID, untouched.Params["prompt"], node.Params["prompt"])
		}
	}
	// 只有胜者那次重排队留下事件；败者事务里的重排队必须随回滚消失。
	want := requeuesBefore
	if winner == 0 {
		want = requeuesBefore + 1
	}
	if got := s7CountRequeueEvents(t, ctx, store, run.ID); got != want {
		t.Fatalf("requeue events = %d, want %d (loser %d must leave none)", got, want, 1-winner)
	}
}

// A09：revision 在「读到的那一刻」之后被一次无关保存推走 —— 编辑必须按冲突
// 拒绝，并且不留半截重排队。这是并发竞态的确定性版本。
func TestRunflowEditRejectsRevisionLostToAnInterveningSave(t *testing.T) {
	ctx := context.Background()
	store, svc, run := s7EditFixture(t)
	base := run.Revision
	requeuesBefore := s7CountRequeueEvents(t, ctx, store, run.ID)

	racing := *run
	racing.NodeStates = maps.Clone(run.NodeStates)
	racing.NodeStates["build"] = NodeRunPending
	must(t, store.SaveWorkflowRun(ctx, &racing), "advance the revision out from under the editor")

	graph := s7WithPrompt(t, racing.Graph, "build", "太晚了")
	if _, err := svc.EditRunflowGraph(ctx, "root", run.TaskID, base, graph); !errors.Is(err, ErrRunConflict) {
		t.Fatalf("stale edit err = %v, want ErrRunConflict", err)
	}

	after, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "reload after the rejected edit")
	if after.Revision != base+1 {
		t.Fatalf("revision = %d, want the intervening save's %d", after.Revision, base+1)
	}
	if node, ok := after.Graph.node("build"); ok {
		if got := fmt.Sprint(node.Params["prompt"]); got == "太晚了" {
			t.Fatal("the rejected edit landed anyway")
		}
	}
	if after.NodeStates["build"] != NodeRunPending {
		t.Fatalf("node state = %q, want the intervening save's pending (no partial requeue)", after.NodeStates["build"])
	}
	if got := s7CountRequeueEvents(t, ctx, store, run.ID); got != requeuesBefore {
		t.Fatalf("the rejected edit left %d requeue events, want %d", got, requeuesBefore)
	}
}

// A09：多个写者持有同一 revision 直接回写 Runflow（driver 一拍 / 恢复 / 编辑
// 都汇到这里），CAS 只放行一个。
func TestConcurrentRunflowSavesLandOneRevision(t *testing.T) {
	ctx := context.Background()
	store, _, run := s7EditFixture(t)
	base := run.Revision

	const writers = 4
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			claim := *run
			claim.NodeStates = maps.Clone(run.NodeStates)
			claim.NodeStates["build"] = fmt.Sprintf("writer-%d", i)
			errs[i] = store.SaveWorkflowRun(ctx, &claim)
		}(i)
	}
	wg.Wait()

	wins := 0
	for i, err := range errs {
		if err == nil {
			wins++
			continue
		}
		if !errors.Is(err, ErrRunConflict) {
			t.Fatalf("writer %d err = %v, want ErrRunConflict", i, err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d writers landed, want exactly 1: errs=%v", wins, errs)
	}
	after, err := store.WorkflowRunByID(ctx, run.ID)
	must(t, err, "reload after the race")
	if after.Revision != base+1 {
		t.Fatalf("revision = %d, want %d", after.Revision, base+1)
	}
}
