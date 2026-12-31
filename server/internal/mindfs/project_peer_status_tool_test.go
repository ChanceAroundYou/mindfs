package mindfs

import (
	"context"
	"errors"
	"fmt"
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

func TestProjectPeerDocumentReceiptUsesOriginalProjectMessage(t *testing.T) {
	f := newLCDialogActionFixture(t, "peer-document-receipt", nil)
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	root, err := f.svc.Roots.GetRoot(f.rootID)
	must(t, err, "root")
	f.svc.SetProjectDialogReadGrantSource(&ownerTurnSource{legacyOwnerSource: legacyOwnerSource{allowed: true}, grant: ProjectDialogReadGrant{WorkspaceOwner: true, ActorID: f.svc.ApprovalUser(), RootPath: root.RootPath, RootInstance: f.ref.RootInstance, ProjectID: f.ref.ProjectID, Capability: lcVerifiedReadCap(), DecisionVersion: 1, MandateGeneration: 1}})
	var requestID, path string
	calls := 0
	f.svc.SetProjectPeerStatusReader(func(ctx context.Context, turn *ProjectContextTurn, _, _ string, check func(context.Context) error) ([]byte, error) {
		if err := check(context.Background()); err != nil {
			return nil, err
		}
		requestID = ProjectPeerDocumentRequestFromContext(ctx)
		path = ProjectPeerReadPathFromContext(ctx)
		calls++
		return []byte(`{"state":"verified"}`), nil
	})
	original, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "document-write-origin", Body: "edit notes.md"})
	must(t, err, "original")
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "recorded"}, nil
	}
	if _, err := f.svc.RunProjectDialogTurn(t.Context(), original, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	query, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "document-read-query", Body: "check earlier edit"})
	must(t, err, "query")
	called := false
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name != "project_peer_status" {
				continue
			}
			called = true
			args := []byte(`{"node":"worker","root":"remote","path":"notes.md","document_request_id":"` + original.ID + `"}`)
			out, err := tool.Handler(ctx, args)
			if err != nil || !strings.Contains(out, `"state":"verified"`) {
				return RouterAgentResult{}, fmt.Errorf("receipt lookup: %s %v", out, err)
			}
			bad := []byte(`{"node":"worker","root":"remote","path":"notes.md","document_request_id":"missing-source-message"}`)
			if _, err := tool.Handler(ctx, bad); err == nil {
				return RouterAgentResult{}, fmt.Errorf("foreign source message accepted")
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "checked"}, nil
	}
	if _, err := f.svc.RunProjectDialogTurn(t.Context(), query, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if !called || calls != 1 || requestID != original.ID || path != "notes.md" {
		t.Fatalf("lookup called=%v reader_calls=%d request=%q path=%q", called, calls, requestID, path)
	}
}

func TestProjectPeerWritesBoundToUserTurn(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_peer_writes", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	must(t, err, "root")
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: lcVerifiedReadCap()})
	f.svc.SetApprovalCreator(&recordingMindfsApprovalCreator{})
	f.svc.SetApprovalUserProvider(func() string { return "owner" })
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("wrong destination")
	}
	f.svc.SetProjectPeerStatusReader(func(context.Context, *ProjectContextTurn, string, string, func(context.Context) error) ([]byte, error) {
		return nil, nil
	})
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "peer-write", Body: "original request"})
	must(t, err, "post")
	calls := 0
	f.svc.SetProjectPeerWriter(func(ctx context.Context, turn *ProjectContextTurn, node, root string, w ProjectPeerWrite, check func(context.Context) error) ([]byte, error) {
		if err := check(ctx); err != nil {
			return nil, err
		}
		if node != "worker" || root != "dst" || w.Action() == "" {
			t.Error("invalid destination")
		}
		if w.Name != "" && (w.Input != msg.Body || w.RequestID != msg.ID || w.Sequence != 1 || !w.Worktree) {
			t.Error("original request not preserved")
		}
		calls++
		return []byte(`{"ok":true}`), nil
	})
	var late RouterToolSpec
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		for _, tool := range req.Tools {
			switch tool.Name {
			case "project_peer_create_task":
				late = tool
				if _, err := tool.Handler(ctx, []byte(`{"node":"worker","root":"dst","task_seq":1,"name":"title","input":"forged"}`)); err == nil {
					t.Error("allowed caller-supplied request")
				}
				_, err := tool.Handler(ctx, []byte(`{"node":"worker","root":"dst","task_seq":1,"name":"title","create_worktree":true}`))
				must(t, err, "create")
			case "project_peer_select":
				_, err := tool.Handler(ctx, []byte(`{"node":"worker","root":"dst","agent":"codex","model":"test"}`))
				must(t, err, "select")
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "done"}, nil
	}
	_, err = f.svc.RunProjectDialogTurn(t.Context(), msg, 3*time.Second)
	if err != nil || calls != 2 || late.Handler == nil {
		t.Fatalf("peer writes calls=%d err=%v", calls, err)
	}
	if _, err = late.Handler(t.Context(), []byte(`{}`)); err == nil {
		t.Fatal("inactive turn")
	}
}
