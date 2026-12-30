package agentgw

import "testing"

func TestActiveSessionBinding(t *testing.T) {
	c := NewSessionChannels("test")
	id := CallerIdentity{UserID: "u", NodeName: "n", RootID: "r", SessionKey: "a", Role: RoleChat}
	pid := func() int { return 101 }
	done := c.Bind(id, pid)
	if got, ok := c.Resolve(101); !ok || got != id {
		t.Fatal("missing active caller")
	}
	if _, ok := c.Resolve(102); ok {
		t.Fatal("unrelated process")
	}
	other := id
	other.SessionKey = "b"
	cleanup := c.Bind(other, pid)
	if _, ok := c.Resolve(101); ok {
		t.Fatal("ambiguous shared process")
	}
	cleanup()
	newer := c.Bind(id, func() int { return 102 })
	done()
	if _, ok := c.Resolve(101); ok {
		t.Fatal("old execution survived")
	}
	if got, ok := c.Resolve(102); !ok || got != id {
		t.Fatal("old cleanup revoked replacement")
	}
	newer()
	if _, ok := c.Resolve(102); ok {
		t.Fatal("binding survived completion")
	}
	for _, role := range []CallerRole{RoleWorker, RoleSchedule, RoleOperator, RoleLocalCLI} {
		id.Role = role
		end := c.Bind(id, pid)
		if _, ok := c.Resolve(101); ok {
			t.Fatalf("unexpected role %s", role)
		}
		end()
	}
}

func TestSessionChannelRegistryRevocation(t *testing.T) {
	r := NewCallerRegistry()
	r.Channels = NewSessionChannels("test")
	id := CallerIdentity{Role: RoleChat, UserID: "u", SessionKey: "a", RootID: "r"}
	defer r.Channels.Bind(id, func() int { return 10 })()
	r.RevokeSession("a")
	if _, ok := r.Channels.Resolve(10); ok {
		t.Fatal("active binding survived revocation")
	}
}

func TestWorkerChannelRequiresCurrentExecution(t *testing.T) {
	c := NewSessionChannels("test")
	id := CallerIdentity{Role: RoleWorker, UserID: "user", RootID: "r", TaskID: "task", SessionKey: "session", RunflowID: "run", RunflowNodeID: "node"}
	pid := func() int { return 123 }
	c.Bind(id, pid)
	if _, ok := c.Resolve(123); ok {
		t.Fatal("unverified worker admitted")
	}
	active := true
	end := c.BindWorker(id, pid, func() bool { return active })
	defer end()
	if got, ok := c.Resolve(123); !ok || got != id {
		t.Fatal("active worker denied")
	}
	active = false
	if _, ok := c.Resolve(123); ok {
		t.Fatal("stale execution still bound")
	}
}

func TestWorkerReportChannelIndependentOfRun(t *testing.T) {
	c := NewSessionChannels("test")
	id := CallerIdentity{Role: RoleWorker, UserID: "u", RootID: "r", SessionKey: "session"}
	release := c.BindWorker(id, func() int { return 123 }, nil)
	if _, ok := c.Resolve(123); ok {
		t.Fatal("report-only channel allowed other operations")
	}
	if got, ok := c.ResolveReport(123); !ok || got != id {
		t.Fatal("no originating Run should be required for reporting")
	}
	release()
	if _, ok := c.ResolveReport(123); ok {
		t.Fatal("closed channel remained available")
	}
}
