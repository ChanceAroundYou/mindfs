package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// A verified read grant and a task registration are separate facts. These
// sources model changes while the original project's tool is still bound.
func TestProjectOwnerEvidenceReadBinding(t *testing.T) {
	for _, mode := range []string{
		"workspace", "wrong_account", "wrong_owner", "no_owner_proof", "static_claim",
		"timed_registration", "delegated", "delegated_mismatch", "expired", "revoked", "unavailable",
		"reissued", "decision_changed", "root_rebound", "capability_lost",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := ownerFixture(t, "context deadline exceeded")
			id := f.tasks["task-a"]
			switch mode {
			case "timed_registration", "delegated", "delegated_mismatch", "expired", "decision_changed":
			default:
				must(t, f.svc.SetProjectDialogActionPilot(nil), "remove injected fixture")
				_, err := f.svc.BindProjectTask(ctx, f.rootID, id, 2, f.svc.ApprovalUser())
				must(t, err, "bind fixture")
			}
			source := &ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{
				WorkspaceOwner: true, ActorID: ProjectMainContextKey, ProjectID: f.ref.ProjectID,
				RootID: f.rootID, RootInstance: f.ref.RootInstance, Revision: f.ref.Revision,
				RootPath: f.store.root.RootPath, Capability: lcVerifiedReadCap(),
			}}
			g := &source.grant
			switch mode {
			case "wrong_owner":
				g.ActorID = "unrelated"
			case "no_owner_proof":
				g.WorkspaceOwner = false
			case "delegated", "delegated_mismatch", "decision_changed", "expired":
				g.WorkspaceOwner = false
				g.ExpiresAt = time.Now().Add(time.Hour)
				g.MandateGeneration = 1
				if mode != "delegated_mismatch" {
					g.ActorID = f.svc.ApprovalUser()
				}
			}
			if mode == "static_claim" {
				f.svc.SetProjectDialogReadGrant(g)
			} else {
				f.svc.SetProjectDialogReadGrantSource(source)
			}
			var called bool
			f.next = func(ctx context.Context, req RouterAgentRequest) error {
				for _, tool := range req.Tools {
					if tool.Name != "project_inspect" {
						continue
					}
					called = true
					want := ErrRouterReadUnauthorized
					switch mode {
					case "wrong_account":
						f.svc.SetApprovalUserProvider(func() string { return "other-account" })
					case "expired":
						g.ExpiresAt = time.Now().Add(-time.Hour)
					case "revoked":
						source.allowed = false
					case "unavailable":
						f.svc.SetProjectDialogReadGrantSource(nil)
					case "reissued":
						g.MandateGeneration++
					case "decision_changed":
						g.DecisionVersion++
					case "root_rebound":
						g.RootInstance = "different"
					case "capability_lost":
						g.Capability.VerifiedAt = time.Time{}
						want = ErrRouterReadCapabilityUnverified
					}
					raw, _ := json.Marshal(map[string]any{"task": id, "run_id": f.runID, "view": "owner_evidence"})
					out, err := tool.Handler(ctx, raw)
					if mode == "workspace" || mode == "delegated" {
						if err != nil || !strings.Contains(out, `"snapshot":`) {
							t.Errorf("verified owner: %v", err)
						}
					} else if out != "" || !errors.Is(err, want) {
						t.Errorf("got %d bytes, err=%v, want %v", len(out), err, want)
					}
					break
				}
				return nil
			}
			msg := f.postMessage(t, "inspect", "read evidence")
			_, err := f.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
			must(t, err, "run dialog")
			if !called {
				t.Fatal("missing project_inspect")
			}
		})
	}
}
