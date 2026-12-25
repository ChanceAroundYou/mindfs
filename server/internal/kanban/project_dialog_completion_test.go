package kanban

import (
	"context"
	"errors"
	"testing"
)

func TestLCProjectDialogCompletion(t *testing.T) {
	for _, tc := range []string{"success", "revoked_during_turn", "commit_failed"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			f := newLCConsumeFixture(t, "proj_complete", false)
			msg := f.post(t, lcDeltaUser("继续核实", "m1", "r1", "main"))
			store := f.store(t)
			scope := projectDialogScopeKey(msg.ProjectID, msg.ContextKey)
			f.agent.inspect = func(c context.Context, _ RouterAgentRequest) {
				switch tc {
				case "revoked_during_turn":
					n, err := store.ProjectInbox().RevokeScope(c, ProjectInboxScope{RootID: f.root, ProjectID: msg.ProjectID, SessionKey: RouterSessionKeyForProjectContext(msg.ProjectID, msg.ContextKey)}, "withdraw")
					if err != nil || n != 1 {
						t.Fatalf("revoke=%d err=%v", n, err)
					}
				case "commit_failed":
					_, err := store.db.ExecContext(c, `CREATE TRIGGER reject_processed BEFORE UPDATE OF state ON project_inbox_messages WHEN NEW.state='processed' BEGIN SELECT RAISE(ABORT,'reject evidence'); END`)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			out, err := f.svc.RunProjectDialogTurn(ctx, msg, 0)
			receipt := f.getReceipt(t, ctx, msg.ID)
			reply, found, readErr := routerReplyLedgerForDB(store.db).FindReply(ctx, f.root, scope, "answer:"+msg.ID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			pending := lcConsumePending(t, f, ctx)
			if tc == "success" {
				if err != nil || !found || reply.Body != out.Result.FinalText || reply.Body == "" || receipt.State != ProjectInboxProcessed || receipt.ProcessEvidence != reply.ReplyID || len(pending) != 0 {
					t.Fatalf("answer=%t receipt=%s pending=%d err=%v", found, receipt.State, len(pending), err)
				}
			} else {
				if err == nil || found || len(pending) != 1 || receipt.ProcessEvidence != "" || out.Result.FinalText != "" {
					t.Fatalf("unexpected answer=%t receipt=%s pending=%d err=%v", found, receipt.State, len(pending), err)
				}
				if tc == "revoked_during_turn" && (!errors.Is(err, ErrProjectInboxRevoked) || receipt.State != ProjectInboxRevoked) {
					t.Fatalf("revoked=%s err=%v", receipt.State, err)
				}
				if tc == "commit_failed" && receipt.State != ProjectInboxConsumed {
					t.Fatal(receipt.State)
				}
			}
			if _, err := f.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || f.agent.calls.Load() != 1 {
				t.Fatalf("replay err=%v calls=%d", err, f.agent.calls.Load())
			}
		})
	}
}
