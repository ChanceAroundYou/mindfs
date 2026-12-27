package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectPeerStatusToolRequiresActiveTurn(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_peer", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	calls := 0
	f.svc.SetProjectPeerStatusReader(func(ctx context.Context, turn *ProjectContextTurn, node, root string, sourceReadCheck func(context.Context) error) ([]byte, error) {
		calls++
		if err := sourceReadCheck(ctx); err != nil {
			t.Fatal(err)
		}
		if node != "worker" || root != "remote" {
			t.Fatalf("destination %q %q", node, root)
		}
		if err := f.svc.ValidateProjectPeerSource(ctx, turn); err != nil {
			t.Fatal(err)
		}
		return []byte(`{"ready":true}`), nil
	})
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "peer-status", Body: "status"})
	if err != nil {
		t.Fatal(err)
	}
	var late RouterToolSpec
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, spec := range req.Tools {
			if spec.Name == "project_peer_status" {
				late = spec
			}
		}
		if late.Handler == nil {
			t.Fatal("tool missing")
		}
		out, err := late.Handler(ctx, []byte(`{"node":"worker","root":"remote"}`))
		if err != nil || !strings.Contains(out, `"ready":true`) {
			t.Fatalf("tool: %s %v", out, err)
		}
		if _, err := late.Handler(context.Background(), []byte(`{"node":"worker","root":"remote"}`)); !errors.Is(err, ErrProjectContextTurnInactive) {
			t.Fatalf("unbound context: %v", err)
		}
		f.svc.SetProjectDialogReadGrant(nil)
		if _, err := late.Handler(ctx, []byte(`{"node":"worker","root":"remote"}`)); err == nil {
			t.Fatal("revoked source read permission accepted")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	result, err := f.svc.RunProjectDialogTurn(t.Context(), msg, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := late.Handler(WithProjectContextTurn(t.Context(), result.Turn), []byte(`{"node":"worker","root":"remote"}`)); !errors.Is(err, ErrProjectContextTurnInactive) {
		t.Fatalf("completed turn: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls %d", calls)
	}
}
