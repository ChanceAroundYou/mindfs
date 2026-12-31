package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

type localTurnRefs map[string]controlsync.ProjectRef

func (m localTurnRefs) ResolveProjectRef(node, root string) (controlsync.ProjectRef, error) {
	r, ok := m[root]
	if !ok || r.NodeID != node {
		return r, fmt.Errorf("unknown project")
	}
	return r, nil
}

func TestLocalProjectPeerFromLiveOwnerTurn(t *testing.T) {
	ctx := t.Context()
	source := fs.NewRootInfo("source", "source", t.TempDir())
	target := fs.NewRootInfo("target", "target", t.TempDir())
	svc := mindfs.NewService(lcTwoRootProviderT{roots: []fs.RootInfo{source, target}})
	svc.SetWriterGate(mindfs.NewWriterGate())
	auth, _ := gatewayOperatorStore(t)
	account := auth.PrimaryUserID()
	ref := controlsync.ProjectRef{NodeID: "home", RootID: source.ID, RootInstance: "src-instance", ProjectID: "src-project", Revision: 1}
	dst := controlsync.ProjectRef{NodeID: "home", RootID: target.ID, RootInstance: "dst-instance", ProjectID: "dst-project", Revision: 1}
	main, err := svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: target.ID, Ref: dst, ContextKey: mindfs.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{NodeID: "home", NodeName: "home", AppContext: &AppContext{Kanban: svc, Auth: auth}, ProjectRefs: localTurnRefs{source.ID: ref, target.ID: dst}}
	h.AppContext.runtimeUserID = account
	svc.SetApprovalUserProvider(func() string { return account })
	svc.SetApprovalCreator(&recordingApprovalCreator{})
	c := &PilotControl{}
	workspaceCalls, observeCalls := 0, 0
	c.Workspace = func(context.Context, string) (ProjectWorkspace, error) {
		workspaceCalls++
		return ProjectWorkspace{RootID: target.ID, Main: main, Ready: true, Active: true, Enabled: true}, nil
	}
	c.Observe = func(context.Context, string) (ProjectWorkspace, error) {
		observeCalls++
		return ProjectWorkspace{RootID: target.ID, Main: main, Ready: true, Active: true, Enabled: true}, nil
	}
	proposals := 0
	c.Snapshot = func(context.Context, mindfs.ProjectTaskRoute) (PilotSnapshot, error) {
		return PilotSnapshot{Propose: func(context.Context, string) error { proposals++; return nil }}, nil
	}
	h.AppContext.ProjectPilotControl = c
	h.ProjectPeerStatusRecheck = func(_ context.Context, r controlsync.ProjectRef) error {
		if r != ref && r != dst {
			return fmt.Errorf("changed")
		}
		return nil
	}
	svc.SetProjectPeerWriter(h.WriteProjectPeerForTurn)
	svc.SetProjectPeerStatusReader(h.ReadProjectPeerForTurn)
	if err := os.WriteFile(filepath.Join(target.RootPath, "notes.md"), []byte("target note\npassword=samplepassword12345"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.RootPath, "big.md"), []byte(strings.Repeat("x", 16385)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.RootPath, "plain.md"), []byte("ordinary text"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(target.RootPath, "nested", ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.RootPath, "nested", "notes.md"), []byte("nested"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("notes.md", filepath.Join(target.RootPath, "link.md")); err != nil {
		t.Fatal(err)
	}
	svc.ProjectTaskIntake = c.DialogTaskIntake(h.AppContext)
	svc.SetRouterConfig(mindfs.RouterConfig{Agent: "codex", Mode: mindfs.RouterModeRoute})
	grant := &mindfs.ProjectDialogReadGrant{ActorID: mindfs.ProjectMainContextKey, WorkspaceOwner: true, ProjectID: ref.ProjectID, RootID: source.ID, Revision: 1, RootInstance: ref.RootInstance, RootPath: source.RootPath, Capability: mindfs.RouterReadCapability{Adapter: "codex", Verified: true, VerifiedAt: time.Now(), ToolPolicyEnforced: true, WorkingDirectoryIsolated: true, BuiltinToolsDisabled: true, ExternalToolsDisabled: true}}
	svc.SetProjectDialogReadGrantSource(workspaceOwnerGrant{grant})
	svc.SetRouterAgent(fullProjectModel{projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_peer_status" {
				before := workspaceCalls
				content, err := tool.Handler(ctx, []byte(`{"node":"home","root":"target","path":"notes.md"}`))
				if workspaceCalls != before || observeCalls == 0 {
					return mindfs.RouterAgentResult{}, fmt.Errorf("read mutated workspace")
				}
				if err != nil || !strings.Contains(content, "target note") || !strings.Contains(content, "[REDACTED]") || strings.Contains(content, "samplepassword12345") || strings.Contains(content, `"version"`) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("read %s %v", content, err)
				}
				plain, err := tool.Handler(ctx, []byte(`{"node":"home","root":"target","path":"plain.md"}`))
				wantVersion := fmt.Sprintf(`"version":"%x"`, sha256.Sum256([]byte("ordinary text")))
				if err != nil || !strings.Contains(plain, wantVersion) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("versioned read %s %v", plain, err)
				}
				for _, path := range []string{".env", "../source", "missing.md", "big.md", "nested/notes.md", "link.md"} {
					raw := []byte(fmt.Sprintf(`{"node":"home","root":"target","path":%q}`, path))
					if _, err = tool.Handler(ctx, raw); err == nil {
						return mindfs.RouterAgentResult{}, fmt.Errorf("unsafe path %s accepted", path)
					}
				}
				if _, err = tool.Handler(ctx, []byte(`{"node":"remote","root":"target","path":"notes.md"}`)); err == nil {
					return mindfs.RouterAgentResult{}, fmt.Errorf("remote file read accepted")
				}
			}
			if tool.Name == "project_peer_create_task" {
				var edit mindfs.RouterToolSpec
				for _, candidate := range req.Tools {
					if candidate.Name == "project_peer_edit_document" {
						edit = candidate
					}
				}
				if edit.Handler == nil {
					return mindfs.RouterAgentResult{}, fmt.Errorf("peer document tool missing")
				}
				editArgs := []byte(fmt.Sprintf(`{"node":"home","root":"target","path":"plain.md","version":"%x","old_text":"ordinary text","new_text":"changed text"}`, sha256.Sum256([]byte("ordinary text"))))
				first, err := edit.Handler(ctx, editArgs)
				if err != nil || !strings.Contains(first, `"state":"verified"`) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("peer edit %s %v", first, err)
				}
				second, err := edit.Handler(ctx, editArgs)
				if err != nil || first != second {
					return mindfs.RouterAgentResult{}, fmt.Errorf("peer edit receipt %s %v", second, err)
				}
				raw := []byte(`{"node":"home","root":"target","name":"task","goal":"subset","task_seq":0}`)
				one, err := tool.Handler(ctx, raw)
				if err != nil {
					return mindfs.RouterAgentResult{}, err
				}
				two, err := tool.Handler(ctx, raw)
				if err != nil || one != two {
					return mindfs.RouterAgentResult{}, fmt.Errorf("replay %q %q %v", one, two, err)
				}
				if !strings.Contains(one, `"id"`) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("missing card %s", one)
				}
				return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
			}
		}
		return mindfs.RouterAgentResult{}, fmt.Errorf("tool missing")
	})})
	msg, _, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: source.ID, Ref: ref, Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "user-1", Body: "original request"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if result.Result.FinalText != "ok" {
		t.Fatalf("turn result=%+v", result.Result)
	}
	tasks, err := svc.ListTasks(ctx, target.ID, mindfs.ListTasksOptions{})
	if err != nil || len(tasks) != 1 || proposals != 0 {
		t.Fatalf("tasks=%d proposals=%d err=%v", len(tasks), proposals, err)
	}
	requestID := msg.ID
	var receiptResult string
	svc.SetRouterAgent(fullProjectModel{projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_peer_status" {
				var err error
				receiptResult, err = tool.Handler(ctx, []byte(fmt.Sprintf(`{"node":"home","root":"target","path":"plain.md","document_request_id":%q}`, requestID)))
				if err != nil || !strings.Contains(receiptResult, `"state":"verified"`) || !strings.Contains(receiptResult, `"path":"plain.md"`) {
					return mindfs.RouterAgentResult{}, fmt.Errorf("cross-turn receipt %s %v", receiptResult, err)
				}
				return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "receipt checked"}, nil
			}
		}
		return mindfs.RouterAgentResult{}, fmt.Errorf("peer status tool missing")
	})})
	query, _, err := svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: source.ID, Ref: ref, Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "user-2", Body: "check prior document receipt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunProjectDialogTurn(ctx, query, 5*time.Second); err != nil || !strings.Contains(receiptResult, `"state":"verified"`) {
		t.Fatalf("cross-turn receipt result=%s err=%v", receiptResult, err)
	}
	if raw, err := os.ReadFile(filepath.Join(target.RootPath, "plain.md")); err != nil || string(raw) != "changed text" {
		t.Fatalf("receipt lookup replayed write: %q %v", raw, err)
	}
	grant.WorkspaceOwner = false
	grant.ActorID = "reader"
	svc.SetProjectDialogReadGrantSource(nil)
	svc.SetProjectDialogReadGrant(grant)
	invoked := false
	svc.SetRouterAgent(fullProjectModel{projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
		for _, tool := range req.Tools {
			if tool.Name == "project_peer_status" {
				invoked = true
				if _, err := tool.Handler(ctx, []byte(`{"node":"home","root":"target","path":"notes.md"}`)); err == nil {
					return mindfs.RouterAgentResult{}, fmt.Errorf("non-owner read accepted")
				}
			}
			if tool.Name == "project_peer_create_task" {
				if _, err := tool.Handler(ctx, []byte(`{"node":"home","root":"target","name":"other","task_seq":0}`)); err == nil {
					return mindfs.RouterAgentResult{}, fmt.Errorf("non-owner local write accepted")
				}
			}
			if tool.Name == "project_peer_edit_document" {
				if _, err := tool.Handler(ctx, []byte(`{"node":"home","root":"target","path":"plain.md","version":"1234567890123456789012345678901234567890123456789012345678901234","old_text":"a","new_text":"b"}`)); err == nil {
					return mindfs.RouterAgentResult{}, fmt.Errorf("non-owner document write accepted")
				}
			}
		}
		return mindfs.RouterAgentResult{SessionKey: req.SessionKey, FinalText: "checked"}, nil
	})})
	msg, _, err = svc.PostProjectDialogMessage(ctx, mindfs.ProjectDialogMessageInput{RootID: source.ID, Ref: ref, Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "user-3", Body: "read"})
	if err != nil {
		t.Fatal(err)
	}
	next, err := svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
	if err != nil || next.Result.FinalText != "checked" || !invoked {
		t.Fatalf("non-owner result=%+v err=%v invoked=%v", next.Result, err, invoked)
	}
}

func TestLocalPeerStatusUsesObservationAndRejectsRevocation(t *testing.T) {
	f := newGovernanceFixture(t)
	ref := controlsync.ProjectRef{NodeID: "home", RootID: f.root.ID, RootInstance: "instance", ProjectID: "project", Revision: 1}
	state := ProjectWorkspace{RootID: f.root.ID, ProjectID: ref.ProjectID, Main: mindfs.ProjectContext{Ref: ref}, Enabled: true, Ready: true, Active: true}
	workspaces, observations := 0, 0
	c := &PilotControl{Workspace: func(context.Context, string) (ProjectWorkspace, error) { workspaces++; return state, nil }, Observe: func(context.Context, string) (ProjectWorkspace, error) { observations++; return state, nil }}
	stopped := false
	f.handler.ProjectPeerStatusRecheck = func(context.Context, controlsync.ProjectRef) error {
		if stopped {
			return fmt.Errorf("stopped")
		}
		return nil
	}
	cmd := projectPeerCommand{Root: f.root.ID, Ref: ref}
	check := func(context.Context) error { return nil }
	if _, err := f.handler.executeLocalProjectPeer(t.Context(), c, cmd, check); err != nil || workspaces != 0 || observations != 2 {
		t.Fatalf("status err=%v workspace=%d observations=%d", err, workspaces, observations)
	}
	stopped = true
	if _, err := f.handler.executeLocalProjectPeer(t.Context(), c, cmd, check); err == nil || workspaces != 0 || observations != 2 {
		t.Fatalf("stopped status err=%v workspace=%d observations=%d", err, workspaces, observations)
	}
	stopped = false
	state.Active = false
	if _, err := f.handler.executeLocalProjectPeer(t.Context(), c, cmd, check); err == nil {
		t.Fatal("inactive target accepted")
	}
	state.Active = true
	state.Main.Ref.Revision++
	if _, err := f.handler.executeLocalProjectPeer(t.Context(), c, cmd, check); err == nil {
		t.Fatal("changed binding accepted")
	}
	c.Observe = nil
	if _, err := f.handler.executeLocalProjectPeer(t.Context(), c, cmd, check); err == nil || workspaces != 0 {
		t.Fatal("missing observation used workspace")
	}
}
