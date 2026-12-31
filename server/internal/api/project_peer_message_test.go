package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

func checkChatPeerMessage(t *testing.T, source, target *governanceFixture, ref controlsync.ProjectRef) {
	t.Helper()
	s, h := source.handler, target.handler
	oldSource, oldTarget := s.ProjectRefs, h.ProjectRefs
	s.ProjectRefs = nil
	h.ProjectRefs = projectPeerRefStub{ref: ref}
	c := h.AppContext.ProjectPilotControl
	defer func() { s.ProjectRefs, h.ProjectRefs = oldSource, oldTarget; c.Observe = nil }()
	v := ProjectWorkspace{RootID: "root", Ready: true, Active: true, Enabled: true, ManagedTasks: []ProjectTaskSummary{{TaskID: target.taskID}}}
	store, err := target.svc.TaskStoreForRoot("root")
	if err != nil {
		t.Fatal(err)
	}
	v.Store = store
	v.Main = mindfs.ProjectContext{Ref: ref, ProjectID: ref.ProjectID, ContextKey: mindfs.ProjectMainContextKey}
	c.Observe = func(context.Context, string) (ProjectWorkspace, error) { return v, nil }
	id := agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: "from", SessionKey: "ordinary", Role: agentgw.RoleChat}
	send := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/local/api/agent/tasks/"+path, strings.NewReader(body))
		r.Host = "127.0.0.1:7433"
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set(localHeaderName, localHeaderValue)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(requestIDHeader, "repair-298")
		w := httptest.NewRecorder()
		source.router.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionCallerKey{}, id)))
		return w
	}
	path := target.taskID + "/messages?node=worker"
	const body = `{"root_id":"root","body":"修正报告，不重跑"}`
	checks := 0
	revoked := false
	receiverRevoked := false
	s.ChatProjectMessage = func(_ context.Context, req actionclass.Request) (controlsync.ProjectRef, bool) {
		checks++
		return controlsync.ProjectRef{}, (!revoked || checks == 1) && req.Action == actionclass.ActionTaskMessage && req.Actor.Source == actionclass.SourceSessionChannel && req.Actor.SessionKey == "ordinary" && req.Target.RootID == "root" && req.Target.NodeID == "worker" && req.Target.TaskID == target.taskID
	}
	h.ChatNotRevoked = func(r controlsync.ProjectRef, user, session, task string) bool {
		return !receiverRevoked && r == ref && user == "u1" && session == "ordinary" && task == target.taskID
	}
	defer func() { s.ChatProjectMessage = nil; h.ChatNotRevoked = nil }()
	deny := func(method, path, body string) {
		t.Helper()
		if rec := send(method, path, body); rec.Code < 400 {
			t.Fatalf("accepted %s %s %s: %d", method, path, body, rec.Code)
		}
	}
	deny("POST", path+"&node=other", body)
	deny("POST", path, `{"root_id":"root","body":"text","origin":"worker"}`)
	deny("POST", path, `{"root_id":"root","body":"text","workflow_choice":"specified"}`)
	deny("POST", "project:other/messages?node=worker", body)
	deny("DELETE", target.taskID+"/messages/m1?node=worker&root=root", "")
	revoked = true
	checks = 0
	deny("POST", path, body)
	if checks != 2 {
		t.Fatalf("revocation checks %d", checks)
	}
	revoked = false
	receiverRevoked = true
	deny("POST", path, body)
	receiverRevoked = false
	v.Active = false
	deny("POST", path, body)
	v.Active = true
	v.ManagedTasks[0].TaskID = "other"
	deny("POST", path, body)
	v.ManagedTasks[0].TaskID = target.taskID
	v.Main.Ref.Revision++
	deny("POST", path, body)
	v.Main.Ref = ref
	id.UserID = "other"
	deny("POST", path, body)
	id.UserID = "u1"
	checks = 0
	got := send(http.MethodPost, path, body)
	if checks != 2 || got.Code != 200 || !strings.Contains(got.Body.String(), `"queued":true`) {
		t.Fatalf("cross-project message: %d %s", got.Code, got.Body)
	}

	got = send("POST", path, body)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"queued":false`) {
		t.Fatalf("duplicate: %d %s", got.Code, got.Body)
	}
	activity, err := target.svc.ActivityServiceForRoot("root")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := activity.TaskMessages(t.Context(), target.taskID, "root", "")
	if err != nil || len(rows) != 1 || rows[0].Body != "修正报告，不重跑" || rows[0].Source != "managed-chat" {
		t.Fatalf("target queue %+v err=%v", rows, err)
	}
}

func TestManagedChatLocalCrossProjectMessage(t *testing.T) {
	f := newGovernanceFixture(t)
	h := f.handler
	h.AppContext.runtimeUserID = "u1"
	ref := controlsync.ProjectRef{ProjectID: "target", RootID: "root", RootInstance: "inst", NodeID: h.NodeID, Revision: 1}
	store, err := f.svc.TaskStoreForRoot("root")
	if err != nil {
		t.Fatal(err)
	}
	h.ChatProjectMessage = func(_ context.Context, r actionclass.Request) (controlsync.ProjectRef, bool) {
		return ref, r.Actor.RootID == "from" && r.Target.RootID == "root" && r.Target.NodeID == ref.NodeID && r.Target.TaskID == f.taskID
	}
	h.ProjectPeerStatusRecheck = func(context.Context, controlsync.ProjectRef) error { return nil }
	h.ChatNotRevoked = func(controlsync.ProjectRef, string, string, string) bool { return true }
	h.AppContext.ProjectPilotControl = &PilotControl{Observe: func(context.Context, string) (ProjectWorkspace, error) {
		return ProjectWorkspace{RootID: "root", Store: store, Ready: true, Active: true, Enabled: true, Main: mindfs.ProjectContext{ProjectID: ref.ProjectID, Ref: ref, ContextKey: mindfs.ProjectMainContextKey}, ManagedTasks: []ProjectTaskSummary{{TaskID: f.taskID}}}, nil
	}}
	receipts, err := agentgw.OpenReceipts(t.TempDir() + "/receipts.db")
	if err != nil {
		t.Fatal(err)
	}
	defer receipts.Close()
	id := agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: "from", SessionKey: "ordinary", Role: agentgw.RoleChat}
	for _, want := range []int{200, 409} {
		r := httptest.NewRequest("POST", "/local/api/agent/tasks/"+f.taskID+"/messages?user=u1", strings.NewReader(`{"root_id":"root","body":"继续修正报告"}`))
		r.Host = "127.0.0.1:7433"
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set(localHeaderName, localHeaderValue)
		r.Header.Set(requestIDHeader, "original-id")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		serveSessionRequest(w, r.WithContext(context.WithValue(r.Context(), sessionCallerKey{}, id)), id, receipts, f.router)
		if w.Code != want {
			t.Fatalf("same-node message: %d %s", w.Code, w.Body)
		}
	}
}
