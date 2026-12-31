package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type dispatchTestAgent struct {
	*lcDeltaAgent
	run func(context.Context) error
}

func (a *dispatchTestAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	return RouterAgentResult{}, a.run(ctx)
}

func TestProjectDispatchStatus(t *testing.T) {
	for _, tc := range []string{"rejected", "unknown", "stopped", "empty", "stopped_empty", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			f := newLCDeltaFixture(t, "pr_"+tc)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			in := lcDeltaUser("first", "original", "r1", "project-main")
			in.Source = "workspace"
			msg := f.post(t, in)
			c, ok, err := f.rs.ResolveProjectContext(ctx, f.ref.ProjectID, ProjectMainContextKey)
			if err != nil || !ok {
				t.Fatal(err)
			}
			page := func() WorkspacePage {
				p, err := f.svc.WorkspaceChatPage(ctx, c, 0)
				if err != nil || len(p.Messages) != 1 {
					t.Fatalf("page: %+v %v", p, err)
				}
				return p
			}
			if p := page(); p.Messages[0].Phase != "queued" || !p.ReplyPending {
				t.Fatal(p)
			}
			calls := 0
			failure := errors.New("private path outside project whitelist")
			f.svc.SetRouterAgent(&dispatchTestAgent{f.agent, func(call context.Context) error {
				calls++
				turn, ok := ProjectContextTurnFromContext(call)
				if !ok {
					t.Fatal("missing turn")
				}
				phases := []string{"preparing"}
				if tc == "unknown" {
					phases = append(phases, "waiting", "thinking", "tool")
				}
				for _, phase := range phases {
					switch phase {
					case "waiting":
						turn.MarkProjectSendStarted()
					case "thinking":
						turn.SetReplyActivity("thinking")
					case "tool":
						defer turn.BeginReplyTool()()
					}
					p := page()
					if p.Messages[0].Phase != phase || !p.ReplyPending || p.Messages[0].StartedAt == "" {
						t.Fatalf("expected %s: %+v", phase, p)
					}
				}
				if tc == "unknown" {
					return failure
				}
				if tc == "empty" || tc == "stopped_empty" || tc == "cancelled" {
					turn.MarkProjectSendStarted()
					if tc == "cancelled" {
						turn.cancel()
					}
					if tc == "stopped_empty" {
						return f.svc.StopProjectDialog(ctx, c, msg.ID)
					}
					return nil
				}
				if tc == "stopped" {
					if err := f.svc.StopProjectDialog(ctx, c, msg.ID); err != nil {
						t.Fatal(err)
					}
				}
				return ProjectSendRejected(failure, true)
			}})
			if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || (tc == "rejected" && !errors.Is(err, failure)) || (tc == "cancelled" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("dispatch: %v", err)
			}
			p := page()
			m := p.Messages[0]
			raw, _ := json.Marshal(p)
			if p.ReplyPending || m.Answer != "" || strings.Contains(string(raw), "private path") {
				t.Fatalf("orphan or private error: %s", raw)
			}
			if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || calls != 1 {
				t.Fatalf("duplicate %v, calls %d", err, calls)
			}
			if tc == "unknown" || tc == "cancelled" {
				if m.State != "consumed" || m.Phase != "unknown" || p.StopMessageID != msg.ID {
					t.Fatalf("unknown: %+v", p)
				}
				if m.FailureCode != "" {
					t.Fatal("matched unrelated message")
				}
				_, err = f.rs.taskStore().db.ExecContext(ctx, "UPDATE project_context_sessions SET last_error=? WHERE turn_id=?", ErrRouterReadCapabilityUnverified.Error()+`: tool "project_session_review_status" outside project whitelist`, "dialog:"+msg.ID)
				if err != nil {
					t.Fatal(err)
				}
				if entry := page().Messages[0]; entry.FailureCode != "tool_binding" || entry.Phase != "unknown" {
					t.Fatalf("legacy hint %+v", entry)
				}
				if err := f.svc.StopProjectDialog(ctx, c, msg.ID); err != nil {
					t.Fatal(err)
				}
				return
			}
			if p.StopMessageID != "" {
				t.Fatalf("stale stop: %+v", p)
			}
			if tc == "stopped" || tc == "stopped_empty" {
				if m.State != "stopped" {
					t.Fatal(m)
				}
				return
			}
			want := "tool_binding"
			if tc == "empty" {
				want = "empty_reply"
				receipt := map[string]any{}
				if err := projectMessageReceipt(ctx, f.svc, f.rs.taskStore(), c, msg.ID, receipt); err != nil || receipt["failure_code"] != want || receipt["reply_recorded"] != false {
					t.Fatalf("empty reply receipt: %v %v", receipt, err)
				}
			}
			if m.State != "failed" || m.Phase != "failed" || m.FailureCode != want {
				t.Fatal(m)
			}
			if err := commitProjectDialogAnswer(ctx, f.rs.taskStore(), msg, "late"); !errors.Is(err, ErrProjectInboxRevoked) {
				t.Fatalf("late result: %v", err)
			}
			var outstanding int
			if err := f.rs.taskStore().db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM router_pending_user_inputs WHERE message_id=? AND state='pending')+(SELECT count(*) FROM project_dialog_process WHERE request_id=?)`, msg.ID, "dialog:"+msg.ID).Scan(&outstanding); err != nil || outstanding != 0 {
				t.Fatal(outstanding, err)
			}
			f.svc.SetRouterAgent(f.agent)
			next := f.post(t, lcDeltaUser("new request", "fresh", "r2", "project-main"))
			if _, found := lcDeltaBackground(f.prompt(t, next).Backgrounds, msg.ID); found {
				t.Fatal("failed input replayed as background")
			}
			f.run(t, next)
		})
	}
}
