package usecase

import (
	"context"
	"strings"
	"testing"

	"mindfs/internal/runtimecap"
	"mindfs/server/internal/agentgw"
)

type fakeRuntimeOwners struct {
	owner RuntimeOwner
	err   error
	calls int
	last  agentgw.CallerIdentity
}

func (f *fakeRuntimeOwners) ResolveRuntimeOwner(_ context.Context, id agentgw.CallerIdentity) (RuntimeOwner, error) {
	f.calls++
	f.last = id
	return f.owner, f.err
}

func newCapabilityTestService(reg *agentgw.CallerRegistry, owners RuntimeOwnerResolver) *Service {
	return &Service{Registry: &runtimeTestRegistry{
		cfg: RuntimeContextConfig{
			NodeName:      "home",
			SkillsDir:     "/opt/mindfs/skills",
			Registry:      reg,
			RuntimeOwners: owners,
		},
		userID: "u1",
	}}
}

func workerIdentity() agentgw.CallerIdentity {
	return agentgw.CallerIdentity{
		UserID:     "u1",
		NodeName:   "home",
		RootID:     "mindfs",
		SessionKey: "s-worker",
		TaskID:     "task_1",
		Role:       agentgw.RoleWorker,
	}
}

// TestLCCapabilityUse covers the 4d capability-discovery contract: a Worker
// with no extra tool hints can find its logical owner and the real entries
// available to it, while unknown owners and unimplemented 3a/4a features are
// never claimed.
func TestLCCapabilityUse(t *testing.T) {
	t.Run("worker finds owner and real communication entries without extra hints", func(t *testing.T) {
		owners := &fakeRuntimeOwners{owner: RuntimeOwner{
			OwnerID: "project-router:mindfs", OwnerRole: "router", RootID: "mindfs",
		}}
		reg := agentgw.NewCallerRegistry()
		s := newCapabilityTestService(reg, owners)
		got := s.RuntimePreambleForSession("s-worker", "mindfs", "task_1", "claude")
		for _, want := range []string{
			"Owner: owner_id=project-router:mindfs role=router task_id=task_1",
			"mindfs task message task_1 <message...>",
			"task_message",
			"send_and_continue: accepted, then continue working",
			"mindfs task escalate task_1 --action <action> --reason <reason>",
			"wait (wait_unavailable)",
			"delivery_receipt (receipt_unavailable)",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("worker preamble missing %q:\n%s", want, got)
			}
		}
		for _, forbidden := range []string{"router-task_1", "mindfs session send", "wait (available"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("worker preamble must not contain %q:\n%s", forbidden, got)
			}
		}
		if owners.calls != 1 || owners.last.Role != agentgw.RoleWorker || owners.last.TaskID != "task_1" || owners.last.RootID != "mindfs" {
			t.Fatalf("owner resolver call = %d last=%+v, want one worker identity call", owners.calls, owners.last)
		}

		report := ResolveRuntimeContact(context.Background(), workerIdentity(), owners)
		if report.Contact == nil || report.Contact.OwnerID != "project-router:mindfs" || report.Contact.TaskID != "task_1" {
			t.Fatalf("contact report = %+v", report)
		}
		if len(report.Contact.Entries) != 2 {
			t.Fatalf("entries = %+v, want task_message + task_escalate", report.Contact.Entries)
		}
		first := report.Contact.Entries[0]
		if first.Kind != runtimecap.KindTaskMessage || first.Timing != runtimecap.TimingSendAndContinue || first.Waits || first.MCP != "task_message" {
			t.Fatalf("task_message entry = %+v", first)
		}
		if report.Contact.Entries[1].Kind != runtimecap.KindTaskEscalate || report.Contact.Entries[1].Timing != runtimecap.TimingYieldTurn {
			t.Fatalf("task_escalate entry = %+v", report.Contact.Entries[1])
		}
		for _, want := range []struct {
			name      string
			available bool
			reason    string
		}{
			{runtimecap.CapabilityMessage, true, ""},
			{runtimecap.CapabilitySendAndContinue, true, ""},
			{runtimecap.CapabilityWait, false, runtimecap.CodeWaitUnavailable},
			{runtimecap.CapabilityDeliveryReceipt, false, runtimecap.CodeReceiptUnavailable},
		} {
			got, ok := runtimecap.CapabilityByName(report, want.name)
			if !ok || got.Available != want.available || got.Reason != want.reason {
				t.Fatalf("capability %s = %+v (present=%v), want available=%v reason=%q", want.name, got, ok, want.available, want.reason)
			}
		}

		// The worker preamble keeps the thin line budget even with node rule.
		withNodeRule := buildRuntimePreamble(workerIdentity(), "tok", "/opt/mindfs/skills", "worker", report)
		if lines := nonEmptyLines(withNodeRule); len(lines) > 12 {
			t.Fatalf("worker preamble has %d non-empty lines, want <= 12:\n%s", len(lines), withNodeRule)
		}
	})

	t.Run("no valid delegation exposes no owner or entry", func(t *testing.T) {
		owners := &fakeRuntimeOwners{err: runtimecap.ErrNoValidMandate}
		report := ResolveRuntimeContact(context.Background(), workerIdentity(), owners)
		if report.Reason != runtimecap.CodeNoValidMandate || report.Contact != nil {
			t.Fatalf("report = %+v, want no_valid_mandate without contact", report)
		}
		if len(report.Capabilities) == 0 || report.Capabilities[0].Available {
			t.Fatalf("message capability must be unavailable: %+v", report.Capabilities)
		}
		got := buildRuntimePreamble(workerIdentity(), "tok", "", "", report)
		if !strings.Contains(got, "Owner unavailable (code=no_valid_mandate)") {
			t.Fatalf("preamble missing no_valid_mandate:\n%s", got)
		}
		if strings.Contains(got, "mindfs task message") || strings.Contains(got, "owner_id=") {
			t.Fatalf("preamble must not expose an entry or guessed owner:\n%s", got)
		}

		// Incomplete managed identity also fails closed before calling the resolver.
		incomplete := &fakeRuntimeOwners{owner: RuntimeOwner{OwnerID: "project-router:mindfs"}}
		id := workerIdentity()
		id.RootID = ""
		rep := ResolveRuntimeContact(context.Background(), id, incomplete)
		if rep.Reason != runtimecap.CodeNoValidMandate || incomplete.calls != 0 {
			t.Fatalf("incomplete identity = %+v (resolver calls=%d)", rep, incomplete.calls)
		}
	})

	t.Run("owner scope mismatch is rejected", func(t *testing.T) {
		for _, owner := range []RuntimeOwner{
			{OwnerID: "project-router:other-root", RootID: "other-root"},
		} {
			report := ResolveRuntimeContact(context.Background(), workerIdentity(), &fakeRuntimeOwners{owner: owner})
			if report.Reason != runtimecap.CodeNoValidMandate || report.Contact != nil {
				t.Fatalf("owner %+v must not be used: %+v", owner, report)
			}
		}
	})

	t.Run("unknown owner is never guessed", func(t *testing.T) {
		cases := []struct {
			name    string
			owners  RuntimeOwnerResolver
			service bool
		}{
			{"resolver error", &fakeRuntimeOwners{err: runtimecap.ErrOwnerUnknown}, false},
			{"empty owner id", &fakeRuntimeOwners{owner: RuntimeOwner{OwnerRole: "router", RootID: "mindfs"}}, false},
			{"no resolver wired", nil, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var got string
				if tc.service {
					s := newCapabilityTestService(agentgw.NewCallerRegistry(), tc.owners)
					got = s.RuntimePreambleForSession("s-worker", "mindfs", "task_1", "claude")
				} else {
					report := ResolveRuntimeContact(context.Background(), workerIdentity(), tc.owners)
					if report.Reason != runtimecap.CodeOwnerUnknown || report.Contact != nil {
						t.Fatalf("report = %+v, want owner_unknown", report)
					}
					got = buildRuntimePreamble(workerIdentity(), "tok", "", "", report)
				}
				if !strings.Contains(got, "owner_unknown") || !strings.Contains(got, "do not guess") {
					t.Fatalf("preamble must report owner_unknown and forbid guessing:\n%s", got)
				}
				if strings.Contains(got, "router-task_1") || strings.Contains(got, "owner_id=") || !strings.Contains(got, "mindfs task message") || strings.Contains(got, "message (owner_unknown)") {
					t.Fatalf("unknown owner must retain project reporting:\n%s", got)
				}
			})
		}
	})

	t.Run("non-worker chat preamble is unchanged", func(t *testing.T) {
		id := agentgw.CallerIdentity{
			UserID: "u1", NodeName: "home", RootID: "mindfs", SessionKey: "s1", Role: agentgw.RoleChat,
		}
		chat := BuildRuntimePreamble(id, "tok", "/opt/mindfs/skills", "")
		if strings.Contains(chat, "Owner:") || strings.Contains(chat, "Unavailable capabilities:") {
			t.Fatalf("chat preamble must not carry worker owner contact:\n%s", chat)
		}
		if lines := nonEmptyLines(chat); len(lines) > 12 {
			t.Fatalf("chat preamble has %d non-empty lines, want <= 12", len(lines))
		}
	})
}

func TestWorkerContactNeedsNoOriginatingCard(t *testing.T) {
	id := workerIdentity()
	id.TaskID = ""
	report := ResolveRuntimeContact(t.Context(), id, &fakeRuntimeOwners{owner: RuntimeOwner{OwnerID: "main", RootID: id.RootID}})
	if report.Contact == nil || len(report.Contact.Entries) != 1 || report.Contact.Entries[0].Kind != runtimecap.KindTaskMessage {
		t.Fatalf("report=%+v", report)
	}
}
