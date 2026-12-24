package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
)

// TestLCContextIsolation 钉住 API 侧 2a：长期存活的 Router 工具句柄按上下文
// 会话键隔离；工具调用捕获本次 turn 与授权版本，旧 turn/旧版本回调被拒。
func TestLCContextIsolation(t *testing.T) {
	t.Run("same_turn_id_rebind_rejects_old_callback", func(t *testing.T) {
		ctx := context.Background()
		b := newRouterToolBindings()
		calls := 0
		specs := []kanban.RouterToolSpec{{
			Name: "router_lc_probe", Class: kanban.RouterToolWrite,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				calls++
				return "ok", nil
			},
		}}
		validate := func(context.Context, string) error { return nil }
		old, endOld := b.BeginTurn("recovered", specs, validate)
		current, endCurrent := b.BeginTurn("recovered", specs, validate)
		defer endCurrent()
		endOld()
		if _, err := old[0].Handler(ctx, nil); err == nil || calls != 0 {
			t.Fatalf("old callback after rebind: calls=%d err=%v", calls, err)
		}
		if _, err := current[0].Handler(ctx, nil); err != nil || calls != 1 {
			t.Fatalf("current callback after rebind: calls=%d err=%v", calls, err)
		}
	})
	t.Run("tool_bindings_bind_turn_and_authorization", func(t *testing.T) {
		ctx := context.Background()
		var stateMu sync.Mutex
		currentTurn, authVersion := "turn-1", int64(0)
		validate := func(wantTurn string, wantVersion int64) func(context.Context, string) error {
			return func(_ context.Context, toolName string) error {
				stateMu.Lock()
				defer stateMu.Unlock()
				if currentTurn != wantTurn {
					return errors.New("tool call rejected: stale turn for " + toolName)
				}
				if authVersion != wantVersion {
					return errors.New("tool call rejected: stale authorization version for " + toolName)
				}
				return nil
			}
		}
		bindings := newRouterToolBindings()
		var calls1, calls2, calls3 int
		specs1 := []kanban.RouterToolSpec{{
			Name: "router_lc_probe", Class: kanban.RouterToolWrite,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				calls1++
				return "turn-1", nil
			},
		}}
		direct1, end1 := bindings.BeginTurn("turn-1", specs1, validate("turn-1", 0))
		defer end1()
		registered := bindings.Specs()
		if len(registered) != 1 || len(direct1) != 1 {
			t.Fatalf("specs registered=%d direct=%d, want 1", len(registered), len(direct1))
		}
		if got, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "turn-1" || calls1 != 1 {
			t.Fatalf("active turn call = %q calls=%d err=%v", got, calls1, err)
		}
		// 授权版本推进后，旧版本上捕获的工具调用必须被拒，不能落到 handler。
		stateMu.Lock()
		authVersion = 1
		stateMu.Unlock()
		if _, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("stale authorization version tool call was accepted")
		}
		if _, err := direct1[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("stale direct callback was accepted")
		}
		if calls1 != 1 {
			t.Fatalf("rejected calls still reached handler: calls1=%d", calls1)
		}

		// 新一轮同上下文：注册句柄落到新 turn；旧 turn 的直接回调仍被拒。
		stateMu.Lock()
		currentTurn = "turn-2"
		stateMu.Unlock()
		specs2 := []kanban.RouterToolSpec{{
			Name: "router_lc_probe", Class: kanban.RouterToolWrite,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				calls2++
				return "turn-2", nil
			},
		}}
		direct2, end2 := bindings.BeginTurn("turn-2", specs2, validate("turn-2", 1))
		if got, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "turn-2" || calls2 != 1 {
			t.Fatalf("turn-2 call = %q calls2=%d err=%v", got, calls2, err)
		}
		if _, err := direct1[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("stale callback from turn-1 ran during turn-2")
		}
		// 结束 turn 后注册句柄与直接回调都拒绝。
		end2()
		if _, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("registered handle ran after turn end")
		}
		if _, err := direct2[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("ended turn callback ran after turn end")
		}

		// 旧 turn 的 EndTurn 不能清掉新 turn；新 turn 仍可调用。
		stateMu.Lock()
		currentTurn = "turn-3"
		stateMu.Unlock()
		specs3 := []kanban.RouterToolSpec{{
			Name: "router_lc_probe", Class: kanban.RouterToolWrite,
			Handler: func(context.Context, json.RawMessage) (string, error) {
				calls3++
				return "turn-3", nil
			},
		}}
		_, end3 := bindings.BeginTurn("turn-3", specs3, validate("turn-3", 1))
		end2()
		if got, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "turn-3" || calls3 != 1 {
			t.Fatalf("old EndTurn cleared new turn: got=%q calls3=%d err=%v", got, calls3, err)
		}
		end3()
		if _, err := registered[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("turn-3 handle ran after EndTurn")
		}
	})

	t.Run("context_session_keys_and_dirs_do_not_cross", func(t *testing.T) {
		ctx := context.Background()
		s := &AppContext{AccountDir: t.TempDir()}
		rootID := "root"
		keyA := kanban.RouterSessionKeyForProjectContext("proj_lc_a", kanban.ProjectMainContextKey)
		keyB := kanban.RouterSessionKeyForProjectContext("proj_lc_b", kanban.ProjectMainContextKey)
		if keyA == keyB || keyA == routerSessionKey("task-1") {
			t.Fatalf("session keys collide: A=%q B=%q task=%q", keyA, keyB, routerSessionKey("task-1"))
		}
		bindA := s.projectRouterToolBindings(rootID, keyA)
		bindB := s.projectRouterToolBindings(rootID, keyB)
		if bindA == bindB {
			t.Fatal("different project contexts share tool bindings")
		}
		bindA.Set([]kanban.RouterToolSpec{{
			Name: "router_lc_probe",
			Handler: func(context.Context, json.RawMessage) (string, error) {
				return "ctx-a", nil
			},
		}})
		bindB.Set([]kanban.RouterToolSpec{{
			Name: "router_lc_probe",
			Handler: func(context.Context, json.RawMessage) (string, error) {
				return "ctx-b", nil
			},
		}})
		handlesA := s.projectRouterToolHandles(rootID, keyA)
		handlesB := s.projectRouterToolHandles(rootID, keyB)
		if got, err := handlesA[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "ctx-a" {
			t.Fatalf("context A tool = %q err=%v", got, err)
		}
		if got, err := handlesB[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "ctx-b" {
			t.Fatalf("context B tool = %q err=%v", got, err)
		}
		s.dropRouterToolBindings(rootID, keyA)
		if _, err := handlesA[0].Handler(ctx, json.RawMessage(`{}`)); err == nil {
			t.Fatal("dropped context A handle still ran")
		}
		if got, err := handlesB[0].Handler(ctx, json.RawMessage(`{}`)); err != nil || got != "ctx-b" {
			t.Fatalf("dropping A affected B: %q err=%v", got, err)
		}

		dirA, workA, err := s.projectContextDirs("proj_lc_a", kanban.ProjectMainContextKey)
		if err != nil {
			t.Fatalf("projectContextDirs A: %v", err)
		}
		dirB, workB, err := s.projectContextDirs("proj_lc_b", kanban.ProjectMainContextKey)
		if err != nil {
			t.Fatalf("projectContextDirs B: %v", err)
		}
		if dirA == dirB || workA == workB {
			t.Fatalf("context dirs collide: A=(%q,%q) B=(%q,%q)", dirA, workA, dirB, workB)
		}
		if _, err := os.Stat(workA); err != nil {
			t.Fatalf("work dir A not created: %v", err)
		}
	})

	t.Run("owner_index_adapter_uses_controlsync", func(t *testing.T) {
		dir := t.TempDir()
		m, err := controlsync.NewProjectMapAt(dir)
		if err != nil {
			t.Fatalf("NewProjectMapAt: %v", err)
		}
		ref, err := m.RegisterRoot(controlsync.RootObservation{
			NodeID: "node-a", RootID: "mindfs", RootInstance: "ri-1", Name: "mindfs",
		})
		if err != nil {
			t.Fatalf("RegisterRoot: %v", err)
		}
		idx, err := controlsync.NewProjectOwnerIndexAt(dir)
		if err != nil {
			t.Fatalf("NewProjectOwnerIndexAt: %v", err)
		}
		adapter := &ProjectOwnerIndexAdapter{Map: m, Index: idx}
		if err := adapter.AssignProjectOwner(ref, kanban.ProjectMainContextKey); err != nil {
			t.Fatalf("AssignProjectOwner: %v", err)
		}
		if err := adapter.BindProjectContext(ref, kanban.ProjectMainContextKey); err != nil {
			t.Fatalf("BindProjectContext: %v", err)
		}
		owner, ok, err := idx.Owner(ref.ProjectID)
		if err != nil || !ok || owner.OwnerID != kanban.ProjectMainContextKey {
			t.Fatalf("Owner = %+v ok=%v err=%v", owner, ok, err)
		}
		contexts, err := idx.Contexts(ref.ProjectID)
		if err != nil || len(contexts) != 1 || contexts[0].ContextKey != kanban.ProjectMainContextKey {
			t.Fatalf("Contexts = %+v err=%v", contexts, err)
		}
		stale := ref
		stale.Revision++
		if err := adapter.BindProjectContext(stale, kanban.ProjectTaskContextKey("task-1")); !errors.Is(err, controlsync.ErrProjectRefStale) {
			t.Fatalf("stale BindProjectContext error = %v, want ErrProjectRefStale", err)
		}
	})
}
