package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

// reviewRefResolver answers every project-ref lookup with one fixed binding.
type reviewRefResolver struct{ ref controlsync.ProjectRef }

func (r reviewRefResolver) ResolveProjectRef(nodeID, rootID string) (controlsync.ProjectRef, error) {
	return r.ref, nil
}

// projectSessionReviewWriteFixture drives the real write entry point
// (WriteProjectSessionReviewForTurn) with an active project main-dialog turn,
// a real target session, and counting recheck/deliver/probe seams so delivery
// counts and persistence can be asserted directly.
type projectSessionReviewWriteFixture struct {
	t          *testing.T
	h          *HTTPHandler
	svc        *kanban.Service
	turn       *kanban.ProjectContextTurn
	ctx        context.Context
	account    string
	root       fs.RootInfo
	sessionKey string
	requestID  string

	deliverCalls int
	probeCalls   int
	recheckCalls int

	deliver func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error)
	probe   func(context.Context, string, string, string) (string, bool, error)
}

func newProjectSessionReviewWriteFixture(t *testing.T) *projectSessionReviewWriteFixture {
	t.Helper()
	parent := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(parent, "registry.json"))
	projectPath := filepath.Join(parent, "project")
	if err := os.MkdirAll(projectPath, 0755); err != nil {
		t.Fatal(err)
	}
	root, err := registry.Upsert(projectPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := kanban.NewService(singleRootProviderT{root: root})
	store, err := auth.EnsureStoreAt(filepath.Join(parent, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	reg := agentgw.NewCallerRegistry()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{Nodes: func() []agentgw.Node {
		return []agentgw.Node{{ID: "home", Name: "home", Role: "controller"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	ref := controlsync.ProjectRef{ProjectID: "project-1", NodeID: "home", RootID: root.ID, RootInstance: "ri-review", Revision: 1}
	h := &HTTPHandler{
		AppContext:     &AppContext{Kanban: svc, Auth: store, Dirs: registry},
		NodeName:       "home",
		NodeID:         "home",
		NodeRole:       nodeinfo.RoleController,
		CallerRegistry: reg,
		AgentRouter:    router,
		ProjectRefs:    reviewRefResolver{ref: ref},
	}
	account := store.PrimaryUserID()
	h.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home", Registry: reg}, account)
	ctx := context.Background()
	main, err := svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{
		RootID: root.ID, Ref: ref, ContextKey: kanban.ProjectMainContextKey,
	})
	if err != nil {
		t.Fatalf("ensure project context: %v", err)
	}
	rs := svc.RouterServiceForRoot(root.ID)
	if rs == nil {
		t.Fatal("router service unavailable")
	}
	turn, err := rs.BeginProjectContextTurn(ctx, main, "turn-review-1")
	if err != nil {
		t.Fatalf("begin turn: %v", err)
	}
	t.Cleanup(func() { _ = rs.FinishProjectContextTurn(context.Background(), turn) })
	ctx = kanban.WithProjectContextTurn(ctx, turn)
	manager, err := h.AppContext.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	target, err := manager.Create(ctx, session.CreateInput{Key: "sess-target", Type: session.TypeChat, Name: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	f := &projectSessionReviewWriteFixture{
		t: t, h: h, svc: svc, turn: turn, ctx: ctx, account: account, root: root, sessionKey: target.Key,
		requestID: projectSessionReviewRequestID("home", "project-1", "msg-1"),
	}
	h.ProjectSessionReviewRecheck = func(_ context.Context, _ actionclass.Request) error {
		f.recheckCalls++
		return nil
	}
	h.ProjectSessionReviewDeliver = func(ctx context.Context, rootID, sessionKey, taskID string, worker kanban.RunflowNode, requestID, body string) (string, error) {
		f.deliverCalls++
		return f.deliver(ctx, rootID, sessionKey, taskID, worker, requestID, body)
	}
	h.ProjectSessionReviewReceiptFunc = func(ctx context.Context, rootID, sessionKey, requestID string) (string, bool, error) {
		f.probeCalls++
		return f.probe(ctx, rootID, sessionKey, requestID)
	}
	f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
		return "submitted", nil
	}
	f.probe = func(context.Context, string, string, string) (string, bool, error) { return "", false, nil }
	return f
}

func (f *projectSessionReviewWriteFixture) write(input string) projectSessionReviewReceipt {
	f.t.Helper()
	out, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, kanban.ProjectSessionReviewWrite{
		Node: "home", Root: f.root.ID, Session: f.sessionKey, Input: input,
	}, "msg-1", func(context.Context) error { return nil })
	if err != nil {
		f.t.Fatalf("write: %v", err)
	}
	var receipt projectSessionReviewReceipt
	if err := json.Unmarshal(out, &receipt); err != nil {
		f.t.Fatalf("decode receipt %q: %v", out, err)
	}
	return receipt
}

func (f *projectSessionReviewWriteFixture) status(state string) kanban.ProjectSessionReviewStatus {
	f.t.Helper()
	got, err := f.svc.ProjectSessionReviewStatus(context.Background(), f.root.ID, f.requestID)
	if err != nil {
		f.t.Fatalf("status %s: %v", state, err)
	}
	return got
}

// TestProjectSessionReviewWriteFirstSuccessAndReplay covers the first-success
// two states through the real write entry: the delivery field is present in
// the receipt (never omitted) and matches the persisted row; a same-number
// replay neither re-delivers nor re-probes injection, and a later confirmed
// receipt promotes submitted to delivered without a second injection.
func TestProjectSessionReviewWriteFirstSuccessAndReplay(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)

	// First success settles as submitted, never as delivered.
	first := f.write("review the candidate change")
	if first.Delivery != "submitted" || first.State != "submitted" || !first.Registered ||
		first.ReplyState != "none" || first.Execution != "unknown" || first.RequestID != f.requestID {
		t.Fatalf("first receipt=%+v", first)
	}
	if f.deliverCalls != 1 || f.probeCalls != 0 || f.recheckCalls < 1 {
		t.Fatalf("first counts deliver=%d probe=%d recheck=%d", f.deliverCalls, f.probeCalls, f.recheckCalls)
	}
	if st := f.status("first"); st.State != "submitted" || st.SessionKey != f.sessionKey || st.ReplyReceived {
		t.Fatalf("first persisted=%+v", st)
	}

	// Replay while the receipt still confirms a running turn: submitted holds,
	// nothing is re-injected, and the delivery field still reports it.
	f.probe = func(context.Context, string, string, string) (string, bool, error) { return "submitted", true, nil }
	replay := f.write("review the candidate change")
	if replay.Delivery != "submitted" || replay.State != "submitted" {
		t.Fatalf("replay receipt=%+v", replay)
	}
	if f.deliverCalls != 1 || f.probeCalls != 1 {
		t.Fatalf("replay counts deliver=%d probe=%d", f.deliverCalls, f.probeCalls)
	}

	// Replay with no durable receipt yet keeps submitted too — still never
	// re-delivered under the same request number.
	f.probe = func(context.Context, string, string, string) (string, bool, error) { return "", false, nil }
	replay = f.write("review the candidate change")
	if replay.Delivery != "submitted" || replay.State != "submitted" || f.deliverCalls != 1 {
		t.Fatalf("no-receipt replay=%+v deliver=%d", replay, f.deliverCalls)
	}

	// A confirmed receipt promotes to delivered; the delivery field and the
	// persisted row agree, and injection is never repeated.
	f.probe = func(context.Context, string, string, string) (string, bool, error) { return "delivered", true, nil }
	promoted := f.write("review the candidate change")
	if promoted.Delivery != "delivered" || promoted.State != "delivered" || f.deliverCalls != 1 {
		t.Fatalf("promoted=%+v deliver=%d", promoted, f.deliverCalls)
	}
	if st := f.status("promoted"); st.State != "delivered" || st.DeliveredAt == "" {
		t.Fatalf("promoted persisted=%+v", st)
	}
}

func TestProjectSessionReviewWriterBindsCurrentWorkerTarget(t *testing.T) {
	for _, mode := range []string{"inferred", "explicit", "files"} {
		t.Run(mode, func(t *testing.T) {
			f := newProjectSessionReviewWriteFixture(t)
			task := ""
			var params map[string]any
			if mode != "inferred" {
				task = "task-review-target"
			}
			if mode == "files" {
				params = map[string]any{"worker_files": []string{"note.md"}}
			}
			ctx := context.Background()
			tasks, err := f.svc.TaskStoreForRoot(f.root.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tasks.CreateTask(ctx, kanban.Task{ID: "task-review-target", RootID: f.root.ID, Status: kanban.StatusRunning},
				kanban.TaskEvent{ID: "event-review-target", TaskID: "task-review-target", Type: "created"}); err != nil {
				t.Fatal(err)
			}
			if err := tasks.CreateRunflowAndSetEngine(ctx, &kanban.Runflow{ID: "run-review-target", TaskID: "task-review-target", Revision: 1,
				Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "review", Kind: kanban.NodeKindAgent, Params: params}}}}); err != nil {
				t.Fatal(err)
			}
			node, _, err := tasks.ClaimRunflowNode(ctx, kanban.RunflowNode{
				ID: "node-review-target", RunID: "run-review-target", NodeID: "review", Status: kanban.RunflowNodePending,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := tasks.BeginRunflowNode(ctx, node, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if err := tasks.BindWorkflowNodeSession(ctx, node, "sess-worker-target"); err != nil {
				t.Fatal(err)
			}
			manager, err := f.h.AppContext.GetSessionManager(f.root.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manager.Create(ctx, session.CreateInput{Key: "sess-worker-target", Type: session.TypeChat, Name: "Worker", TaskID: task}); err != nil {
				t.Fatal(err)
			}
			f.sessionKey = "sess-worker-target"
			if mode == "files" {
				_, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, kanban.ProjectSessionReviewWrite{Node: "home", Root: f.root.ID, Session: f.sessionKey, Input: "verify"}, "msg-1", func(context.Context) error { return nil })
				if err == nil || !strings.Contains(err.Error(), "no managed reply") || f.deliverCalls != 0 {
					t.Fatalf("restricted session delivery %v calls=%d", err, f.deliverCalls)
				}
				return
			}
			out := f.write("review the worker change")
			if row := f.status(out.State); row.TaskID != "task-review-target" {
				t.Fatalf("review row task=%q, want task-review-target", row.TaskID)
			}
			if f.deliverCalls != 1 {
				t.Fatalf("delivery calls=%d, want 1", f.deliverCalls)
			}
			replay := f.write("review the worker change")
			if replay.RequestID != out.RequestID || replay.State != "submitted" || f.deliverCalls != 1 {
				t.Fatalf("same request replay=%+v deliveries=%d", replay, f.deliverCalls)
			}
		})
	}
}

// TestProjectSessionReviewWriteFirstSuccessDelivered pins the second first-state:
// a synchronous confirmed delivery reports delivered in both receipt and row.
func TestProjectSessionReviewWriteFirstSuccessDelivered(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)
	f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
		return "delivered", nil
	}
	got := f.write("review the candidate change")
	if got.Delivery != "delivered" || got.State != "delivered" || f.deliverCalls != 1 {
		t.Fatalf("delivered receipt=%+v deliver=%d", got, f.deliverCalls)
	}
	if st := f.status("delivered"); st.State != "delivered" {
		t.Fatalf("delivered persisted=%+v", st)
	}
}

// TestProjectSessionReviewWriteUnknownAndConcurrentReply covers the unknown
// outcome and concurrent reply: an uncertain first attempt settles unknown and
// a later replay never re-injects; a submitted row that a concurrent reply has
// already answered reports replied without touching delivery again.
func TestProjectSessionReviewWriteUnknownAndConcurrentReply(t *testing.T) {
	t.Run("unknown-outcome-no-replay", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
			return "", session.ErrDeliveryOutcomeUnknown
		}
		got := f.write("review the candidate change")
		if got.Delivery != "unknown" || got.State != "delivery_unknown" || got.LastError == "" {
			t.Fatalf("unknown receipt=%+v", got)
		}
		if st := f.status("unknown"); st.State != "delivery_unknown" || st.Execution != "unknown" {
			t.Fatalf("unknown persisted=%+v", st)
		}
		// Replay under the same number: the unknown row is never re-injected.
		replay := f.write("review the candidate change")
		if replay.Delivery != "unknown" || replay.State != "delivery_unknown" || f.deliverCalls != 1 || f.probeCalls != 0 {
			t.Fatalf("replay receipt=%+v deliver=%d probe=%d", replay, f.deliverCalls, f.probeCalls)
		}
	})

	t.Run("probe-unknown-then-replay", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		// First success settles submitted.
		if got := f.write("review the candidate change"); got.State != "submitted" || f.deliverCalls != 1 {
			t.Fatalf("setup receipt=%+v deliver=%d", got, f.deliverCalls)
		}
		// The promotion probe then reports an uncertain outcome: the row
		// settles unknown (sticks over submitted) and the receipt reports
		// unknown from the read-back.
		f.probe = func(context.Context, string, string, string) (string, bool, error) {
			return "", true, session.ErrDeliveryOutcomeUnknown
		}
		got := f.write("review the candidate change")
		if got.Delivery != "unknown" || got.State != "delivery_unknown" {
			t.Fatalf("probe-unknown receipt=%+v", got)
		}
		if st := f.status("probe-unknown"); st.State != "delivery_unknown" {
			t.Fatalf("probe-unknown persisted=%+v", st)
		}
		// A later replay of an unknown row neither re-injects nor re-probes.
		replay := f.write("review the candidate change")
		if replay.Delivery != "unknown" || replay.State != "delivery_unknown" || f.deliverCalls != 1 || f.probeCalls != 1 {
			t.Fatalf("replay receipt=%+v deliver=%d probe=%d", replay, f.deliverCalls, f.probeCalls)
		}
	})

	t.Run("concurrent-reply", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		if got := f.write("review the candidate change"); got.State != "submitted" || f.deliverCalls != 1 {
			t.Fatalf("setup receipt=%+v deliver=%d", got, f.deliverCalls)
		}
		// A concurrent reply lands while the request is submitted.
		if _, created, err := f.svc.RecordProjectSessionReviewReply(context.Background(), f.root.ID, kanban.ProjectSessionReviewReply{
			RequestID: f.requestID, AccountID: f.account, NodeID: "home", SessionKey: f.sessionKey, Body: "keep the change; tests pass",
		}); err != nil || !created {
			t.Fatalf("record reply: created=%v err=%v", created, err)
		}
		// Replay after the reply: replied is reported, delivery keeps its
		// submitted label, and nothing is injected or probed again.
		got := f.write("review the candidate change")
		if got.State != "replied" || got.ReplyState != "received" || got.Delivery != "submitted" {
			t.Fatalf("replied receipt=%+v", got)
		}
		if f.deliverCalls != 1 || f.probeCalls != 0 {
			t.Fatalf("replied counts deliver=%d probe=%d", f.deliverCalls, f.probeCalls)
		}
		if st := f.status("replied"); !st.ReplyReceived || st.Execution != "unknown" {
			t.Fatalf("replied persisted=%+v", st)
		}
	})
}

// TestProjectSessionReviewWriteBusyClosedAndRetry pins busy/closed semantics:
// the request stays registered, is retryable under the same request number,
// and only the successful attempt counts as a delivery.
func TestProjectSessionReviewWriteBusyClosedAndRetry(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)
	f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
		return "busy", nil
	}
	busy := f.write("review the candidate change")
	if busy.Delivery != "busy" || busy.State != "registered" || !busy.Registered {
		t.Fatalf("busy receipt=%+v", busy)
	}
	if st := f.status("busy"); st.State != "registered" {
		t.Fatalf("busy persisted=%+v", st)
	}
	// Retry under the same request number delivers; the second attempt settles.
	f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
		return "submitted", nil
	}
	retry := f.write("review the candidate change")
	if retry.Delivery != "submitted" || retry.State != "submitted" || f.deliverCalls != 2 {
		t.Fatalf("retry receipt=%+v deliver=%d", retry, f.deliverCalls)
	}

	t.Run("closed", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
			return "closed", nil
		}
		got := f.write("review the candidate change")
		if got.Delivery != "closed" || got.State != "registered" || f.deliverCalls != 1 {
			t.Fatalf("closed receipt=%+v deliver=%d", got, f.deliverCalls)
		}
	})

	t.Run("unexpected-state-is-an-error", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
			return "weird", nil
		}
		if _, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, kanban.ProjectSessionReviewWrite{
			Node: "home", Root: f.root.ID, Session: f.sessionKey, Input: "review",
		}, "msg-1", func(context.Context) error { return nil }); err == nil {
			t.Fatal("unexpected delivery state accepted")
		}
		if st := f.status("unexpected"); st.State != "registered" {
			t.Fatalf("unexpected left row=%+v", st)
		}
	})

	t.Run("known-error-stays-registered", func(t *testing.T) {
		f := newProjectSessionReviewWriteFixture(t)
		f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
			return "", errors.New("injection failed before side effect")
		}
		if _, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, kanban.ProjectSessionReviewWrite{
			Node: "home", Root: f.root.ID, Session: f.sessionKey, Input: "review",
		}, "msg-1", func(context.Context) error { return nil }); err == nil {
			t.Fatal("known delivery error masked")
		}
		if st := f.status("known-error"); st.State != "registered" {
			t.Fatalf("known error left row=%+v", st)
		}
		// Retry after a known failure reuses the same request number.
		f.deliver = func(context.Context, string, string, string, kanban.RunflowNode, string, string) (string, error) {
			return "submitted", nil
		}
		if got := f.write("review"); got.State != "submitted" || f.deliverCalls != 2 {
			t.Fatalf("retry after known error=%+v deliver=%d", got, f.deliverCalls)
		}
	})
}

// TestProjectSessionReviewWriteRequestBodyCarriesReplyCommand pins that the
// injected body carries the exact request number and the restricted CLI reply
// usage, so an ordinary chat session can discover the correct command.
func TestProjectSessionReviewWriteRequestBodyCarriesReplyCommand(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)
	var body string
	f.deliver = func(_ context.Context, _, _, _ string, _ kanban.RunflowNode, _, b string) (string, error) {
		body = b
		return "submitted", nil
	}
	if got := f.write("review the candidate change"); got.Delivery != "submitted" {
		t.Fatalf("receipt=%+v", got)
	}
	for _, want := range []string{f.requestID, "mindfs project review-reply --request " + f.requestID,
		"不构成审批或执行证明", "review the candidate change"} {
		if !strings.Contains(body, want) {
			t.Fatalf("injected body missing %q: %q", want, body)
		}
	}
}
