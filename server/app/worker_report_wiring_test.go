package app

import (
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
)

// Exercise both production gates. Owner discovery does not itself authorize a write.
func TestWorkerReportProjectRecheck(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	id := agentgw.CallerIdentity{UserID: "acct-1", NodeName: "home", RootID: f.rootB.ID, SessionKey: "exec", Role: agentgw.RoleWorker}
	token := f.reg.Issue(id)
	if r := f.messageB("", token); r.Code != http.StatusOK {
		t.Fatalf("same project report without original task or execution: %d %s", r.Code, r.Body)
	}
	if _, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{ActorID: id.UserID, Role: string(id.Role), SessionKey: id.SessionKey, TaskID: id.TaskID, Generation: 1, DecisionVersion: 1, Scopes: []string{"manage"}, ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r := f.messageB("", token)
	if r.Code != http.StatusOK {
		t.Fatalf("post %d %s", r.Code, r.Body)
	}
	msg, _ := decodeLifecycleBody(t, r)["message"].(map[string]any)
	if msg["origin"] != "worker" || msg["task_id"] != f.taskB {
		t.Fatalf("receipt: %v", msg)
	}
	if _, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, id.UserID, string(id.Role), id.TaskID, id.SessionKey); err != nil {
		t.Fatal(err)
	}
	if r := f.messageB("", token); r.Code != http.StatusForbidden {
		t.Fatalf("revoked: %d %s", r.Code, r.Body)
	}
}

func TestWorkerReportPreservesProjectStop(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	id := agentgw.CallerIdentity{UserID: "acct-1", NodeName: "home", RootID: f.rootB.ID, TaskID: "another", SessionKey: "reporter", Role: agentgw.RoleWorker}
	token := f.reg.Issue(id)
	if r := f.messageB("", token); r.Code != http.StatusOK {
		t.Fatalf("same project cross-task report: %s", r.Body)
	}
	id.RootID = f.rootA.ID
	if r := f.messageB("", f.reg.Issue(id)); r.Code != http.StatusForbidden {
		t.Fatal("cross-project report")
	}
	if _, err := f.ownB.RequestProjectStop(f.ctx, f.refB, mindfs.ProjectStopRequest{RequestID: "stop-report", ActionID: "report", TargetNodeID: "home", TargetRootID: f.rootB.ID, Reachable: true}); err != nil {
		t.Fatal(err)
	}
	if r := f.messageBWithQuery("action_id=report", token); r.Code != http.StatusForbidden {
		t.Fatalf("stopped report: %d %s", r.Code, r.Body)
	}
}
