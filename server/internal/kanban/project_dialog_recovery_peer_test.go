package kanban

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Both isolated databases contain the same root, project, and message ID.
// Only the original binding may use its recorded exited process as evidence.
func TestProjectDialogRecoveryPeerProcessIsolation(t *testing.T) {
	for _, dimension := range []string{"node", "instance"} {
		t.Run(dimension, func(t *testing.T) {
			ctx := t.Context()
			type scenario struct {
				fx      *lcDialogActionFixture
				msg     ProjectDialogMessage
				binding ProjectContext
				launch  lcActionToolReply
			}
			makeScenario := func(peer bool, sameID string) scenario {
				t.Helper()
				var fx *lcDialogActionFixture
				var launch lcActionToolReply
				fx = newLCDialogActionFixture(t, "peer-recovery", func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
					tool, err := lcFindActionTool(req)
					if err != nil {
						return RouterAgentResult{}, err
					}
					launch, err = lcInvokeActionTool(ctx, tool, lcNotifyActionArgs(0, fx.tasks["task-a"], "peer-graph"))
					if err != nil {
						return RouterAgentResult{}, err
					}
					return RouterAgentResult{}, errors.New("lost reply")
				})
				if peer {
					// Establish the peer identity before cutover or message admission.
					if dimension == "node" {
						fx.ref.NodeID = "node-peer"
					} else {
						fx.ref.RootInstance = "ri-peer"
					}
					if _, err := fx.store.db.ExecContext(ctx, `UPDATE project_contexts SET node_id=?,root_instance=? WHERE project_id=?`, fx.ref.NodeID, fx.ref.RootInstance, fx.ref.ProjectID); err != nil {
						t.Fatal(err)
					}
					if _, err := fx.store.db.ExecContext(ctx, `UPDATE project_owners SET node_id=?,root_instance=? WHERE project_id=?`, fx.ref.NodeID, fx.ref.RootInstance, fx.ref.ProjectID); err != nil {
						t.Fatal(err)
					}
					for label, key := range map[string]string{"main": ProjectMainContextKey, "task-a": ProjectTaskContextKey(fx.tasks["task-a"]), "task-b": ProjectTaskContextKey(fx.tasks["task-b"])} {
						c, ok, err := fx.svc.ResolveProjectContext(ctx, fx.rootID, fx.ref.ProjectID, key)
						if err != nil || !ok {
							t.Fatalf("resolve %s: %v", label, err)
						}
						fx.binds[label] = c
					}
				}
				fx.switchTaskToProject(t, "task-a")
				fx.registerPilot(t, "task-a", 2)
				msg := fx.postMessage(t, "same-client", "启动工作")
				if sameID != "" {
					oldReq, newReq := projectDialogInboxRequestID(msg.ID), projectDialogInboxRequestID(sameID)
					for _, q := range []struct {
						sql  string
						args []any
					}{
						{`UPDATE project_dialog_messages SET id=? WHERE id=?`, []any{sameID, msg.ID}},
						{`UPDATE router_pending_user_inputs SET message_id=? WHERE message_id=?`, []any{sameID, msg.ID}},
						{`UPDATE project_inbox_messages SET request_id=? WHERE request_id=?`, []any{newReq, oldReq}},
					} {
						if _, err := fx.store.db.ExecContext(ctx, q.sql, q.args...); err != nil {
							t.Fatal(err)
						}
					}
					msg.ID = sameID
				}
				fx.mustAuthorizeDialogAction(t, msg.ID, 0)
				binding := fx.mainBinding(t)
				if _, err := fx.svc.RunProjectDialogTurn(ctx, msg, 0); err == nil || launch.RunID == "" {
					t.Fatalf("launch=%+v err=%v", launch, err)
				}
				if _, err := fx.store.db.ExecContext(ctx, `DELETE FROM project_turn_usage WHERE json_extract(usage_json,'$.turn_id')=?`, projectDialogInboxRequestID(msg.ID)); err != nil {
					t.Fatal(err)
				}
				return scenario{fx, msg, binding, launch}
			}
			old := makeScenario(false, "")
			peer := makeScenario(true, old.msg.ID)
			if old.fx.rootID != peer.fx.rootID || old.msg.ID != peer.msg.ID {
				t.Fatal("fixture IDs differ")
			}
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			req := projectDialogInboxRequestID(old.msg.ID)
			// Peer has a valid launch of its own, but only the old node's exit record.
			for _, s := range []scenario{old, peer} {
				if _, err := s.fx.store.db.ExecContext(ctx, `UPDATE project_dialog_process SET pid=?,node_id=?,root_instance=? WHERE request_id=?`, pid, old.binding.NodeID, old.binding.RootInstance, req); err != nil {
					t.Fatal(err)
				}
			}
			if err := peer.fx.svc.recoverDialogReplies(ctx, peer.fx.store, peer.binding); err != nil {
				t.Fatal(err)
			}
			result, err := peer.fx.svc.ProjectDialogResult(ctx, peer.binding, peer.msg.ID)
			if err != nil || result.State != ProjectInboxConsumed || result.Body != "" {
				t.Fatalf("peer accepted old exit: %+v err=%v", result, err)
			}
			if err := old.fx.svc.recoverDialogReplies(ctx, old.fx.store, old.binding); err != nil {
				t.Fatal(err)
			}
			result, err = old.fx.svc.ProjectDialogResult(ctx, old.binding, old.msg.ID)
			if err != nil || result.State != ProjectInboxProcessed || !strings.Contains(result.Body, old.launch.RunID) {
				t.Fatalf("old recovery failed: %+v err=%v", result, err)
			}
			// Positive control: the peer's own exit evidence must unlock its receipt.
			if _, err := peer.fx.store.db.ExecContext(ctx, `UPDATE project_dialog_process SET node_id=?,root_instance=? WHERE request_id=?`, peer.binding.NodeID, peer.binding.RootInstance, req); err != nil {
				t.Fatal(err)
			}
			if err := peer.fx.svc.recoverDialogReplies(ctx, peer.fx.store, peer.binding); err != nil {
				t.Fatal(err)
			}
			result, err = peer.fx.svc.ProjectDialogResult(ctx, peer.binding, peer.msg.ID)
			if err != nil || result.State != ProjectInboxProcessed || !strings.Contains(result.Body, peer.launch.RunID) {
				t.Fatalf("peer recovery control: %+v err=%v", result, err)
			}
			for _, s := range []scenario{old, peer} {
				runs, err := s.fx.store.ListRunflowsForTask(ctx, s.fx.tasks["task-a"])
				if err != nil || len(runs) != 1 {
					t.Fatalf("runs=%+v err=%v", runs, err)
				}
			}
		})
	}
}
