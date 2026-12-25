package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestLCContextIsolation 复现并钉住 2a：同项目多上下文各自串行、跨上下文并行，
// 工具/回复/授权版本不串线，旧回调被拒，闲置回收与任务查找保持兼容。
func TestLCContextIsolation(t *testing.T) {
	t.Run("owner_and_stable_context_keys", func(t *testing.T) {
		ctx := context.Background()
		svc, rs, rootID := newLCService(t, newLCContextAgent(false))
		port := &lcOwnerIndex{owners: map[string]string{}}
		svc.SetProjectOwnerIndexPort(port)
		ref := lcRef(rootID, "proj_lc_owner", "ri-owner")

		main, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: ProjectMainContextKey,
		})
		if err != nil {
			t.Fatalf("EnsureProjectContext(main): %v", err)
		}
		if main.OwnerID != ProjectMainContextKey || main.ContextKey != ProjectMainContextKey {
			t.Fatalf("main context = %+v, want stable project owner/context", main)
		}
		taskKey := ProjectTaskContextKey("task-1")
		taskCtx, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1",
		})
		if err != nil {
			t.Fatalf("EnsureProjectContext(task): %v", err)
		}
		if taskCtx.OwnerID != main.OwnerID {
			t.Fatalf("task context owner = %q, want shared project owner %q", taskCtx.OwnerID, main.OwnerID)
		}
		// 不给每个 Task 新建负责人：第二负责人写入必须被拒绝。
		if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: ProjectTaskContextKey("task-2"), OwnerID: "task-task-2",
		}); !errors.Is(err, ErrProjectOwnerConflict) {
			t.Fatalf("second owner error = %v, want ErrProjectOwnerConflict", err)
		}
		store := rs.taskStore()
		owner, ok, err := NewProjectOwnership(store, ref.NodeID, nil).ProjectOwner(ctx, ref.ProjectID)
		if err != nil || !ok || owner.OwnerID != ProjectMainContextKey {
			t.Fatalf("local project owner = %+v ok=%v err=%v", owner, ok, err)
		}
		contexts, err := svc.ListProjectContexts(ctx, rootID, ref.ProjectID)
		if err != nil || len(contexts) != 2 {
			t.Fatalf("ListProjectContexts = %+v err=%v, want 2", contexts, err)
		}
		port.mu.Lock()
		assigned := append([]string(nil), port.assigned...)
		bound := append([]string(nil), port.contexts...)
		port.mu.Unlock()
		for _, id := range assigned {
			if id != ProjectMainContextKey {
				t.Fatalf("owner index assigned per-context owner %q, want %q", id, ProjectMainContextKey)
			}
		}
		if !strings.Contains(strings.Join(bound, ","), ref.ProjectID+":"+taskKey) ||
			!strings.Contains(strings.Join(bound, ","), ref.ProjectID+":"+ProjectMainContextKey) {
			t.Fatalf("owner index contexts = %v, want main and task bound under one owner", bound)
		}

		wantMainKey := RouterSessionKeyForProjectContext(ref.ProjectID, ProjectMainContextKey)
		if main.SessionKey != wantMainKey || taskCtx.SessionKey != RouterSessionKeyForProjectContext(ref.ProjectID, taskKey) {
			t.Fatalf("session keys main=%q task=%q, want stable derived keys", main.SessionKey, taskCtx.SessionKey)
		}
		if main.SessionKey == taskCtx.SessionKey {
			t.Fatal("two contexts of the same project share a session key")
		}
		if strings.ContainsAny(main.SessionKey, `/\`) || strings.Contains(main.SessionKey, "..") {
			t.Fatalf("session key %q is not path-safe", main.SessionKey)
		}
		again, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: ref, ContextKey: ProjectMainContextKey})
		if err != nil || again.SessionKey != main.SessionKey {
			t.Fatalf("re-ensure main key = %q err=%v, want %q", again.SessionKey, err, main.SessionKey)
		}
		otherProject := lcRef(rootID, "proj_lc_other", "ri-other")
		other, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: otherProject, ContextKey: ProjectMainContextKey,
		})
		if err != nil {
			t.Fatalf("EnsureProjectContext(other project): %v", err)
		}
		if other.SessionKey == main.SessionKey {
			t.Fatal("same context key in different projects shares a session key")
		}
		for _, badKey := range []string{"", "../escape", "a/b", `a\b`, "a..b"} {
			if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
				Ref: ref, ContextKey: badKey,
			}); !errors.Is(err, ErrProjectContextInvalidKey) {
				t.Fatalf("bad context key %q error = %v, want ErrProjectContextInvalidKey", badKey, err)
			}
		}
	})

	t.Run("same_context_serial_cross_context_parallel", func(t *testing.T) {
		ctx := context.Background()
		agent := newLCContextAgent(true)
		svc, rs, rootID := newLCService(t, agent)
		ref := lcRef(rootID, "proj_lc_parallel", "ri-parallel")
		if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: ref, ContextKey: ProjectMainContextKey}); err != nil {
			t.Fatalf("ensure main: %v", err)
		}
		taskKey := ProjectTaskContextKey("task-1")
		if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1",
		}); err != nil {
			t.Fatalf("ensure task: %v", err)
		}

		main1 := lcRunAsync(rs, ref, ProjectMainContextKey, "讨论甲")
		agent.waitStart(t, ProjectMainContextKey)
		taskTurn := lcRunAsync(rs, ref, taskKey, "验收乙")
		agent.waitStart(t, taskKey) // 不同上下文必须并行进入
		main2 := lcRunAsync(rs, ref, ProjectMainContextKey, "接收丙纠偏")
		select {
		case got := <-agent.starts:
			t.Fatalf("same context overlapped: %q started while its prior turn was still running", got)
		case <-time.After(150 * time.Millisecond):
		}
		agent.releaseChannel(ProjectMainContextKey) <- struct{}{}
		agent.waitStart(t, ProjectMainContextKey)
		agent.releaseChannel(taskKey) <- struct{}{}
		agent.releaseChannel(ProjectMainContextKey) <- struct{}{}

		outMain1 := lcAwait(t, main1)
		outTask := lcAwait(t, taskTurn)
		outMain2 := lcAwait(t, main2)
		for name, out := range map[string]lcRunOutcome{"main1": outMain1, "task": outTask, "main2": outMain2} {
			if out.err != nil {
				t.Fatalf("%s turn error: %v", name, out.err)
			}
		}
		if outMain1.res.Result.FinalText != "reply:"+ProjectMainContextKey ||
			outMain2.res.Result.FinalText != "reply:"+ProjectMainContextKey ||
			outTask.res.Result.FinalText != "reply:"+taskKey {
			t.Fatalf("replies cross-wired: main1=%q main2=%q task=%q",
				outMain1.res.Result.FinalText, outMain2.res.Result.FinalText, outTask.res.Result.FinalText)
		}
		mainRec, err := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
		if err != nil || mainRec == nil {
			t.Fatalf("main session = %+v err=%v", mainRec, err)
		}
		taskRec, err := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, taskKey)
		if err != nil || taskRec == nil {
			t.Fatalf("task session = %+v err=%v", taskRec, err)
		}
		if mainRec.Scope != RouterScopeProject || mainRec.OwnerID != ProjectMainContextKey ||
			mainRec.ProjectID != ref.ProjectID || mainRec.ContextKey != ProjectMainContextKey ||
			mainRec.SessionKey != RouterSessionKeyForProjectContext(ref.ProjectID, ProjectMainContextKey) ||
			mainRec.Cwd != "cwd:"+ProjectMainContextKey || mainRec.Status != RouterSessionActive {
			t.Fatalf("main project session = %+v", mainRec)
		}
		if taskRec.ContextKey != taskKey || taskRec.OwnerID != taskKey ||
			taskRec.SessionKey != RouterSessionKeyForProjectContext(ref.ProjectID, taskKey) ||
			taskRec.Cwd != "cwd:"+taskKey || taskRec.SessionKey == mainRec.SessionKey {
			t.Fatalf("task project session = %+v", taskRec)
		}
	})

	t.Run("turn_auth_version_and_stale_callbacks", func(t *testing.T) {
		ctx := context.Background()
		_, rs, rootID := newLCService(t, newLCContextAgent(false))
		ref := lcRef(rootID, "proj_lc_auth", "ri-auth")
		main, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: ref, ContextKey: ProjectMainContextKey})
		if err != nil {
			t.Fatalf("ensure main: %v", err)
		}
		taskKey := ProjectTaskContextKey("task-1")
		taskCtx, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1",
		})
		if err != nil {
			t.Fatalf("ensure task: %v", err)
		}
		turnA, err := rs.BeginProjectContextTurn(ctx, main, "turn-a")
		if err != nil {
			t.Fatalf("BeginProjectContextTurn(A): %v", err)
		}
		turnB, err := rs.BeginProjectContextTurn(ctx, taskCtx, "turn-b")
		if err != nil {
			_ = rs.FinishProjectContextTurn(ctx, turnA)
			t.Fatalf("BeginProjectContextTurn(B): %v", err)
		}
		if turnA.AuthorizationVersion() != 0 || turnB.AuthorizationVersion() != 0 {
			t.Fatalf("initial auth versions A=%d B=%d, want 0", turnA.AuthorizationVersion(), turnB.AuthorizationVersion())
		}
		boundCtx := WithProjectContextTurn(ctx, turnA)
		if got, ok := ProjectContextTurnFromContext(boundCtx); !ok || got != turnA {
			t.Fatalf("turn ctx roundtrip = %+v ok=%v", got, ok)
		}
		if err := turnA.ValidateToolCall(ctx, "router_message_user"); err != nil {
			t.Fatalf("active latest turn rejected: %v", err)
		}
		decA, err := rs.CommitProjectContextAction(ctx, turnA, ProjectContextAction{
			DecisionID: "dec-a1", Kind: "modify", PayloadJSON: `{"target":"甲","owner":"main"}`,
		})
		if err != nil || decA.Version != 1 || turnA.AuthorizationVersion() != 1 {
			t.Fatalf("A commit = %+v turnVersion=%d err=%v, want version 1", decA, turnA.AuthorizationVersion(), err)
		}
		// B 捕获的是版本 0；甲已被 A 改到版本 1，B 的工具调用/动作必须被拒。
		if err := turnB.ValidateToolCall(ctx, "router_message_user"); !errors.Is(err, ErrProjectContextAuthVersionStale) {
			t.Fatalf("stale context validation error = %v, want ErrProjectContextAuthVersionStale", err)
		}
		if _, err := rs.CommitProjectContextAction(ctx, turnB, ProjectContextAction{
			DecisionID: "dec-b1", Kind: "modify", PayloadJSON: `{"target":"甲","owner":"task"}`,
		}); !errors.Is(err, ErrProjectContextAuthVersionStale) && !errors.Is(err, ErrProjectDecisionVersionConflict) {
			t.Fatalf("stale context commit error = %v, want stale/version conflict", err)
		}
		// A 自己的下一次动作以最新版本 1 为基线可以继续。
		decA2, err := rs.CommitProjectContextAction(ctx, turnA, ProjectContextAction{
			DecisionID: "dec-a2", Kind: "modify", PayloadJSON: `{"target":"甲","owner":"main-2"}`,
		})
		if err != nil || decA2.Version != 2 || turnA.AuthorizationVersion() != 2 {
			t.Fatalf("A second commit = %+v turnVersion=%d err=%v, want version 2", decA2, turnA.AuthorizationVersion(), err)
		}
		if err := rs.FinishProjectContextTurn(ctx, turnA); err != nil {
			t.Fatalf("FinishProjectContextTurn(A): %v", err)
		}
		if err := turnA.ValidateToolCall(ctx, "router_message_user"); !errors.Is(err, ErrProjectContextTurnInactive) {
			t.Fatalf("finished turn callback error = %v, want ErrProjectContextTurnInactive", err)
		}
		turnA2, err := rs.BeginProjectContextTurn(ctx, main, "turn-a2")
		if err != nil {
			t.Fatalf("BeginProjectContextTurn(A2): %v", err)
		}
		if turnA2.AuthorizationVersion() != 2 {
			t.Fatalf("new turn auth version = %d, want 2", turnA2.AuthorizationVersion())
		}
		if err := turnA.ValidateToolCall(ctx, "router_message_user"); !errors.Is(err, ErrProjectContextTurnInactive) {
			t.Fatalf("old turn callback after new turn = %v, want inactive/stale", err)
		}
		if err := rs.FinishProjectContextTurn(ctx, turnA2); err != nil {
			t.Fatalf("finish A2: %v", err)
		}
		if err := rs.FinishProjectContextTurn(ctx, turnB); err != nil {
			t.Fatalf("finish B: %v", err)
		}
		store := rs.taskStore()
		version, err := NewProjectOwnership(store, ref.NodeID, nil).ProjectDecisionVersion(ctx, ref.ProjectID)
		if err != nil || version != 2 {
			t.Fatalf("project decision version = %d err=%v, want 2", version, err)
		}
	})

	t.Run("idle_reclaim_per_context", func(t *testing.T) {
		ctx := context.Background()
		agent := newLCContextAgent(false)
		svc, rs, rootID := newLCService(t, agent)
		ref := lcRef(rootID, "proj_lc_idle", "ri-idle")
		main, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{Ref: ref, ContextKey: ProjectMainContextKey})
		if err != nil {
			t.Fatalf("ensure main: %v", err)
		}
		taskKey := ProjectTaskContextKey("task-1")
		taskCtx, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1",
		})
		if err != nil {
			t.Fatalf("ensure task: %v", err)
		}
		for _, c := range []ProjectContext{main, taskCtx} {
			if _, err := rs.RunProjectContextTurn(ctx, ProjectContextRunInput{
				Ref: ref, ContextKey: c.ContextKey, Prompt: "hello", PromptHash: "ph", Timeout: 5 * time.Second,
			}); err != nil {
				t.Fatalf("run %s: %v", c.ContextKey, err)
			}
		}
		old := time.Now().UTC().Add(-2 * time.Hour)
		for _, c := range []ProjectContext{main, taskCtx} {
			rec, err := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, c.ContextKey)
			if err != nil || rec == nil {
				t.Fatalf("session %s = %+v err=%v", c.ContextKey, rec, err)
			}
			rec.LastTurnAt = old
			if err := rs.store.UpsertProjectContextSession(ctx, rec); err != nil {
				t.Fatalf("upsert old session %s: %v", c.ContextKey, err)
			}
		}
		gate := rs.projectGate(ProjectContextLaneKey(ref.ProjectID, ProjectMainContextKey))
		if err := gate.acquire(ctx, rs.closed); err != nil {
			t.Fatal(err)
		}
		rs.sweepIdleOnce(time.Hour)
		gate.release()

		mainRec, _ := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
		taskRec, _ := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, taskKey)
		if mainRec == nil || mainRec.Status != RouterSessionActive {
			t.Fatalf("running main context was reclaimed: %+v", mainRec)
		}
		if taskRec == nil || taskRec.Status != RouterSessionClosed || taskRec.LastError != "" {
			t.Fatalf("idle task context = %+v, want closed without error", taskRec)
		}
		agent.mu.Lock()
		closed := append([]string(nil), agent.closed...)
		agent.mu.Unlock()
		if len(closed) != 1 || closed[0] != RouterSessionKeyForProjectContext(ref.ProjectID, taskKey) {
			t.Fatalf("closed runtime keys = %v, want only task context key", closed)
		}
		rs.sweepIdleOnce(time.Hour)
		mainRec, _ = svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, ProjectMainContextKey)
		if mainRec == nil || mainRec.Status != RouterSessionClosed || mainRec.LastError != "" {
			t.Fatalf("idle main context = %+v, want closed without error", mainRec)
		}
	})

	t.Run("transcript_and_task_compatibility", func(t *testing.T) {
		ctx := context.Background()
		svc, rs, rootID := newLCService(t, newLCContextAgent(false))
		store := rs.taskStore()
		if _, err := store.CreateTask(ctx,
			Task{ID: "task-1", RootID: rootID, Status: StatusPending},
			TaskEvent{ID: "lc-ev-1", TaskID: "task-1", Type: "created"}); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		ref := lcRef(rootID, "proj_lc_task", "ri-task")
		taskKey := ProjectTaskContextKey("task-1")
		if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1",
		}); err != nil {
			t.Fatalf("ensure task context: %v", err)
		}
		if _, err := rs.RunProjectContextTurn(ctx, ProjectContextRunInput{
			Ref: ref, ContextKey: taskKey, TaskID: "task-1", Prompt: "验收乙", PromptHash: "ph", Timeout: 5 * time.Second,
		}); err != nil {
			t.Fatalf("run project task context: %v", err)
		}
		rec, err := svc.RouterSessionForProjectContext(ctx, rootID, ref.ProjectID, taskKey)
		if err != nil || rec == nil || rec.SessionKey != RouterSessionKeyForProjectContext(ref.ProjectID, taskKey) {
			t.Fatalf("project task session = %+v err=%v", rec, err)
		}
		foundCtx, ok, err := svc.ProjectContextForSessionKey(ctx, rootID, rec.SessionKey)
		if err != nil || !ok || foundCtx.ProjectID != ref.ProjectID || foundCtx.ContextKey != taskKey {
			t.Fatalf("transcript lookup by project session key = %+v ok=%v err=%v", foundCtx, ok, err)
		}
		if err := NewRouterStore(store.db).UpsertSession(ctx, &RouterSessionRecord{
			Scope: RouterScopeTask, OwnerID: "task-1", RootID: rootID,
			SessionKey: "router-task-1", Status: RouterSessionIdle, LastTurnAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("seed task router session: %v", err)
		}
		taskRec, err := svc.RouterSessionForTask(ctx, rootID, "task-1")
		if err != nil || taskRec == nil || taskRec.SessionKey != "router-task-1" {
			t.Fatalf("RouterSessionForTask = %+v err=%v", taskRec, err)
		}
		related, err := store.TaskRelatedSessionKeys(ctx, "task-1")
		if err != nil {
			t.Fatalf("TaskRelatedSessionKeys: %v", err)
		}
		joined := strings.Join(related, ",")
		if !strings.Contains(joined, "router-task-1") || strings.Contains(joined, rec.SessionKey) {
			t.Fatalf("task related keys = %v, want task router key only, no project context key %q", related, rec.SessionKey)
		}
		if got, err := store.TaskIDForSessionOrRouter(ctx, "router-task-1"); err != nil || got != "task-1" {
			t.Fatalf("TaskIDForSessionOrRouter(task) = %q err=%v", got, err)
		}
		if got, err := store.TaskIDForSessionOrRouter(ctx, rec.SessionKey); err != nil || got != "" {
			t.Fatalf("project context session leaked into task lookup: %q err=%v", got, err)
		}
	})
}
