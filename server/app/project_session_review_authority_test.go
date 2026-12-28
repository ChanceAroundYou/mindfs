package app

import (
	"errors"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/controlsync"
)

func TestControllerProjectSessionReviewAuthority(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	req := actionclass.Request{
		Actor: actionclass.ManagedActor{
			UserID: "acct-1", Role: actionclass.RoleRouter, Source: actionclass.SourceManagedToken, Resolved: true,
			NodeID: "home", RootID: f.rootB.ID, SessionKey: "router-session",
		},
		Target: actionclass.Target{
			ProjectRef: f.refB, NodeID: "home", RootID: f.rootB.ID, SessionKey: "exact-chat", State: actionclass.TargetActive,
		},
		Action: actionclass.ActionSessionSend,
	}
	check := func(want bool) {
		t.Helper()
		err := f.handler.ProjectSessionReviewRecheck(t.Context(), req)
		if (err == nil) != want || (!want && !errors.Is(err, actionclass.ErrMandateMissing) && !errors.Is(err, actionclass.ErrMandateStale)) {
			t.Fatalf("review target %s allowed=%t want=%t err=%v", req.Target.SessionKey, err == nil, want, err)
		}
	}
	grant := func(gen int64, scope string) {
		t.Helper()
		_, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{
			ActorID: "acct-1", Role: string(actionclass.RoleRouter), SessionKey: "router-session", Generation: gen,
			DecisionVersion: 1, Scopes: []string{scope}, ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	grant(1, actionclass.ScopeRead)
	check(false)
	grant(2, actionclass.ScopeManage)
	check(false)
	grant(3, "session.send:exact-chat")
	check(true)
	ref := req.Target.ProjectRef
	req.Target.ProjectRef.ProjectID = ""
	check(false)
	req.Target.ProjectRef = ref
	req.Target.SessionKey = "different"
	check(false)
	req.Target.SessionKey = "exact-chat"
	req.Actor.SessionKey = "other-source"
	check(false)
	req.Actor.SessionKey = "router-session"
	if _, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleRouter), "", "router-session"); err != nil {
		t.Fatal(err)
	}
	check(false)
}
