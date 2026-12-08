package agentgw

import (
	"sync"
	"testing"
)

func TestCallerRegistryConcurrentIsolation(t *testing.T) {
	reg := NewCallerRegistry()
	chatID := CallerIdentity{UserID: "u1", RootID: "mindfs", SessionKey: "sess-a", Role: RoleChat}
	workerID := CallerIdentity{UserID: "u1", RootID: "mindfs", SessionKey: "sess-b", TaskID: "task_1", Role: RoleWorker}

	chatToken := reg.Issue(chatID)
	workerToken := reg.Issue(workerID)
	if chatToken == "" || workerToken == "" {
		t.Fatal("issued tokens must not be empty")
	}
	if chatToken == workerToken {
		t.Fatal("distinct identities must get distinct tokens")
	}

	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			got, ok := reg.Resolve(chatToken)
			if !ok || got != chatID {
				errs <- "chat identity bleed"
			}
		}()
		go func() {
			defer wg.Done()
			got, ok := reg.Resolve(workerToken)
			if !ok || got != workerID {
				errs <- "worker identity bleed"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

func TestCallerRegistryExpiredAfterRestart(t *testing.T) {
	old := NewCallerRegistry()
	token := old.Issue(CallerIdentity{UserID: "u1", SessionKey: "sess-a", Role: RoleChat})

	// A fresh registry models a daemon restart: no token survives in memory.
	fresh := NewCallerRegistry()
	if _, ok := fresh.Resolve(token); ok {
		t.Fatal("fresh registry must reject a token issued by an earlier instance")
	}
}

func TestDeriveRoleDirectTaskIsWorker(t *testing.T) {
	reg := NewCallerRegistry()
	cases := []struct {
		name      string
		taskID    string
		scheduled bool
		want      CallerRole
	}{
		{name: "direct task", taskID: "task_123", scheduled: false, want: RoleWorker},
		{name: "interactive chat", taskID: "", scheduled: false, want: RoleChat},
		{name: "scheduled job", taskID: "", scheduled: true, want: RoleSchedule},
		{name: "scheduled task", taskID: "task_456", scheduled: true, want: RoleWorker},
	}
	for _, tc := range cases {
		if got := reg.DeriveRole(tc.taskID, tc.scheduled); got != tc.want {
			t.Errorf("%s: DeriveRole(%q, %v) = %q, want %q", tc.name, tc.taskID, tc.scheduled, got, tc.want)
		}
	}
}

func TestCallerRegistryRevokeSession(t *testing.T) {
	reg := NewCallerRegistry()
	token := reg.Issue(CallerIdentity{UserID: "u1", SessionKey: "sess-a", Role: RoleChat})
	if _, ok := reg.Resolve(token); !ok {
		t.Fatal("token should resolve before revoke")
	}
	reg.RevokeSession("sess-a")
	if _, ok := reg.Resolve(token); ok {
		t.Fatal("token should be gone after RevokeSession")
	}
}

func TestCallerRegistryReplaceSessionTokenPreservesInboundHop(t *testing.T) {
	reg := NewCallerRegistry()
	oldTok := reg.Issue(CallerIdentity{UserID: "u1", SessionKey: "sess-a", Role: RoleChat, Agent: "claude"})
	reg.SetSessionInboundHop("sess-a", 3)

	newTok := reg.ReplaceSessionToken(CallerIdentity{UserID: "u1", SessionKey: "sess-a", Role: RoleChat, Agent: "antigravity"})
	if newTok == "" || newTok == oldTok {
		t.Fatalf("ReplaceSessionToken = %q, want fresh token != %q", newTok, oldTok)
	}
	if _, ok := reg.Resolve(oldTok); ok {
		t.Fatal("old token must be revoked after ReplaceSessionToken")
	}
	gotTok, gotID, ok := reg.TokenForSession("sess-a")
	if !ok || gotTok != newTok || gotID.Agent != "antigravity" {
		t.Fatalf("TokenForSession = (%q, %+v, %v), want (%q, agent=antigravity, true)", gotTok, gotID, ok, newTok)
	}
	if hop := reg.SessionInboundHop("sess-a"); hop != 3 {
		t.Fatalf("SessionInboundHop = %d, want 3 preserved across token replace", hop)
	}
}
