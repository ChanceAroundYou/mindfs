package kanban

import (
	"errors"
	"strings"
	"testing"
)

// Task 10: Team is collaboration semantics on an existing dynamic workflow run.
// The Leader is the Router; a Teammate is an Agent node. This file pins the
// capability matrix and the fail-closed authorization contract.

func TestTeamRoleCapabilityMatrix(t *testing.T) {
	leaderOnly := []TeamCapability{
		TeamCapPlanMutation,
		TeamCapConnectorSelection,
		TeamCapReportAggregation,
		TeamCapRunAdvancement,
		TeamCapCreateTeammate,
	}
	teammateOnly := []TeamCapability{
		TeamCapExecuteNode,
		TeamCapReportResult,
	}
	for _, capability := range leaderOnly {
		if !TeamRoleAllows(TeamRoleLeader, capability) {
			t.Errorf("leader must be allowed %q", capability)
		}
		if TeamRoleAllows(TeamRoleTeammate, capability) {
			t.Errorf("teammate must not be allowed %q", capability)
		}
	}
	for _, capability := range teammateOnly {
		if !TeamRoleAllows(TeamRoleTeammate, capability) {
			t.Errorf("teammate must be allowed %q", capability)
		}
		if TeamRoleAllows(TeamRoleLeader, capability) {
			t.Errorf("leader must not be allowed %q", capability)
		}
	}
	// Recursion outside the DAG is forbidden to every role.
	for _, role := range []TeamRole{TeamRoleLeader, TeamRoleTeammate} {
		if TeamRoleAllows(role, TeamCapRecursiveDelegation) {
			t.Errorf("role %q must not be allowed recursive delegation", role)
		}
	}
	// Unknown roles and capabilities fail closed.
	if TeamRoleAllows(TeamRole("router"), TeamCapExecuteNode) {
		t.Error("unknown role must not be allowed any capability")
	}
	if TeamRoleAllows(TeamRoleLeader, TeamCapability("rewrite_plan")) {
		t.Error("unknown capability must not be allowed")
	}
}

func TestTeamTeammateDeniedLeaderCapabilitiesFailClosed(t *testing.T) {
	for _, capability := range []TeamCapability{
		TeamCapPlanMutation,
		TeamCapConnectorSelection,
		TeamCapReportAggregation,
		TeamCapRunAdvancement,
		TeamCapCreateTeammate,
		TeamCapRecursiveDelegation,
	} {
		err := AuthorizeTeamCapability(TeamRoleTeammate, capability, "agent-node-1")
		if !errors.Is(err, ErrTeamPermissionDenied) {
			t.Fatalf("capability %q: err = %v, want ErrTeamPermissionDenied", capability, err)
		}
		var denied *TeamPermissionDeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("capability %q: err type = %T, want *TeamPermissionDeniedError", capability, err)
		}
		if denied.Role != TeamRoleTeammate || denied.Capability != capability || denied.Actor != "agent-node-1" {
			t.Fatalf("denied = %+v, want role/capability/actor echoed", denied)
		}
		for _, want := range []string{"teammate", string(capability), "agent-node-1"} {
			if !strings.Contains(denied.Diagnostic(), want) {
				t.Fatalf("diagnostic %q missing %q", denied.Diagnostic(), want)
			}
		}
	}
	for _, capability := range []TeamCapability{
		TeamCapPlanMutation,
		TeamCapConnectorSelection,
		TeamCapReportAggregation,
		TeamCapRunAdvancement,
		TeamCapCreateTeammate,
	} {
		if err := AuthorizeTeamCapability(TeamRoleLeader, capability, "router"); err != nil {
			t.Fatalf("leader capability %q denied: %v", capability, err)
		}
	}
}

func TestTeamTeammateCanExecuteAndReportAssignedNode(t *testing.T) {
	for _, capability := range []TeamCapability{TeamCapExecuteNode, TeamCapReportResult} {
		if err := AuthorizeTeamCapability(TeamRoleTeammate, capability, "agent-node-2"); err != nil {
			t.Fatalf("teammate capability %q denied: %v", capability, err)
		}
	}
}

func TestTeamRecursiveDelegationDeniedForEveryRole(t *testing.T) {
	for _, role := range []TeamRole{TeamRoleLeader, TeamRoleTeammate} {
		if err := AuthorizeTeamCapability(role, TeamCapRecursiveDelegation, "caller"); !errors.Is(err, ErrTeamPermissionDenied) {
			t.Fatalf("role %q recursive delegation err = %v, want denial", role, err)
		}
	}
}

func TestTeamUnknownRoleFailsClosed(t *testing.T) {
	err := AuthorizeTeamCapability(TeamRole("rogue"), TeamCapExecuteNode, "caller")
	if !errors.Is(err, ErrTeamPermissionDenied) {
		t.Fatalf("err = %v, want ErrTeamPermissionDenied", err)
	}
	var denied *TeamPermissionDeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("err type = %T, want *TeamPermissionDeniedError", err)
	}
	if !strings.Contains(denied.Diagnostic(), "unknown team role") {
		t.Fatalf("diagnostic = %q, want unknown-role detail", denied.Diagnostic())
	}
}

func TestTeamRouterActionClassification(t *testing.T) {
	cases := []struct {
		kind RouterActionKind
		want TeamCapability
		ok   bool
	}{
		// Launching or saving a plan is what brings Agent nodes (Teammates)
		// into existence; skipping a node mutates an already-created plan.
		{RouterActionRunWorkflow, TeamCapCreateTeammate, true},
		{RouterActionSaveWorkflow, TeamCapCreateTeammate, true},
		{RouterActionSkipNode, TeamCapPlanMutation, true},
		{RouterActionSetNodeModel, TeamCapConnectorSelection, true},
		{RouterActionMessageAgent, TeamCapRunAdvancement, true},
		{RouterActionDeliver, TeamCapRunAdvancement, true},
		{RouterActionAnswerWaiting, TeamCapRunAdvancement, true},
		{RouterActionRetryNode, TeamCapRunAdvancement, true},
		{RouterActionResumeRun, TeamCapRunAdvancement, true},
		{RouterActionCancelRun, TeamCapRunAdvancement, true},
		{RouterActionComplete, TeamCapReportAggregation, true},
		{RouterActionRecordAcceptance, TeamCapReportAggregation, true},
		{RouterActionSay, "", false},
		{RouterActionAskUser, "", false},
		{RouterActionSilent, "", false},
	}
	for _, tc := range cases {
		got, ok := TeamCapabilityForRouterAction(tc.kind)
		if ok != tc.ok || got != tc.want {
			t.Errorf("classify %q = (%q,%v), want (%q,%v)", tc.kind, got, ok, tc.want, tc.ok)
		}
	}
}

func TestTeamAuthorizeRouterActionUsesLeaderRole(t *testing.T) {
	// The Router applies plan-mutating and run-advancing actions as the Leader.
	for _, kind := range []RouterActionKind{
		RouterActionRunWorkflow,
		RouterActionSaveWorkflow,
		RouterActionSkipNode,
		RouterActionSetNodeModel,
		RouterActionMessageAgent,
		RouterActionComplete,
	} {
		if err := AuthorizeRouterAction(TeamRoleLeader, RouterAction{Kind: kind}, "router:decision-1"); err != nil {
			t.Fatalf("leader action %q denied: %v", kind, err)
		}
	}
	// A Teammate must never exercise a Leader action, even if one is presented.
	for _, kind := range []RouterActionKind{
		RouterActionRunWorkflow,
		RouterActionSaveWorkflow,
		RouterActionSkipNode,
		RouterActionSetNodeModel,
		RouterActionMessageAgent,
		RouterActionComplete,
	} {
		if err := AuthorizeRouterAction(TeamRoleTeammate, RouterAction{Kind: kind}, "agent-node-1"); !errors.Is(err, ErrTeamPermissionDenied) {
			t.Fatalf("teammate action %q err = %v, want denial", kind, err)
		}
	}
	// Actions that do not cross the team boundary remain unrestricted.
	if err := AuthorizeRouterAction(TeamRoleTeammate, RouterAction{Kind: RouterActionSay}, "agent-node-1"); err != nil {
		t.Fatalf("say action denied: %v", err)
	}
}

// Every boundary capability must be reachable from the production router gate,
// not only asserted in the matrix. This pins which capability each role/action
// combination actually reaches so an unreferenced capability cannot silently
// return.
func TestTeamRouterActionBoundaryCapabilities(t *testing.T) {
	cases := []struct {
		name       string
		role       TeamRole
		kind       RouterActionKind
		wantCap    TeamCapability
		wantDenied bool
	}{
		{"leader creates teammates", TeamRoleLeader, RouterActionRunWorkflow, TeamCapCreateTeammate, false},
		{"teammate run is recursive delegation", TeamRoleTeammate, RouterActionRunWorkflow, TeamCapRecursiveDelegation, true},
		{"teammate message is recursive delegation", TeamRoleTeammate, RouterActionMessageAgent, TeamCapRecursiveDelegation, true},
		{"teammate save creates teammates", TeamRoleTeammate, RouterActionSaveWorkflow, TeamCapCreateTeammate, true},
		{"teammate skip mutates plan", TeamRoleTeammate, RouterActionSkipNode, TeamCapPlanMutation, true},
		{"unknown role creates nothing", teamRoleUnknown, RouterActionRunWorkflow, TeamCapCreateTeammate, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuthorizeRouterAction(tc.role, RouterAction{Kind: tc.kind}, "router:decision-1")
			if !tc.wantDenied {
				if err != nil {
					t.Fatalf("action %q denied: %v", tc.kind, err)
				}
				return
			}
			var denied *TeamPermissionDeniedError
			if !errors.As(err, &denied) || denied.Capability != tc.wantCap {
				t.Fatalf("action %q err = %v, want denial capability %q", tc.kind, err, tc.wantCap)
			}
		})
	}
}

// A persisted trigger token must never be cast into a TeamRole. A token that
// literally says "leader" is foreign input, not authority.
func TestTeamUnknownTriggerTokenCannotEscalateToLeader(t *testing.T) {
	origin := RouteDecisionOrigin(&RouterDecision{
		ID:          "decision-evil",
		TriggerKind: RouterTriggerKind(TeamRoleLeader),
	}, nil)
	if origin.Role.Valid() {
		t.Fatalf("unknown trigger resolved to valid role %q", origin.Role)
	}
	err := AuthorizeRouterAction(origin.Role, RouterAction{Kind: RouterActionRunWorkflow}, origin.Actor)
	var denied *TeamPermissionDeniedError
	if !errors.As(err, &denied) || denied.Capability != TeamCapCreateTeammate {
		t.Fatalf("unknown trigger err = %v, want denial capability %q", err, TeamCapCreateTeammate)
	}
}

// Role attribution must come from persisted runtime state, not a call-site
// constant. These cases pin the closed mapping: user/system provenance is
// Leader, agent provenance is Teammate, and unknown tokens stay unknown so the
// matrix denies them.
func TestTeamOriginFromRouteDecisionState(t *testing.T) {
	user := &TaskActivity{ID: "act-user", Role: RoleUser}
	agent := &TaskActivity{ID: "act-agent", Role: RoleAgent}
	stranger := &TaskActivity{ID: "act-stranger", Role: "service"}
	decision := func(trigger RouterTriggerKind) *RouterDecision {
		return &RouterDecision{ID: "decision-1", TriggerKind: trigger}
	}

	cases := []struct {
		name    string
		origin  *TaskActivity
		trigger RouterTriggerKind
		role    TeamRole
		actor   string
	}{
		{"user activity", user, RouterTriggerUserMessage, TeamRoleLeader, "router:decision-1"},
		{"agent activity", agent, RouterTriggerUserMessage, TeamRoleTeammate, "agent:act-agent"},
		// An unrecognized persisted role must not be cast into a TeamRole.
		{"unknown activity role", stranger, RouterTriggerUserMessage, teamRoleUnknown, "activity:act-stranger"},
		{"system supervision", nil, RouterTriggerTurnSettled, TeamRoleLeader, "router:decision-1"},
		{"run event supervision", nil, RouterTriggerRunSettled, TeamRoleLeader, "router:decision-1"},
		{"startup reconcile", nil, RouterTriggerStartup, TeamRoleLeader, "router:decision-1"},
		// A worker escalation is a platform event like supervision: the Router
		// decides it as Leader; the worker's own ask never confers authority.
		{"worker request escalation", nil, RouterTriggerWorkerRequest, TeamRoleLeader, "router:decision-1"},
		{"legacy empty trigger", nil, "", TeamRoleLeader, "router:decision-1"},
		// A persisted trigger token that happens to spell a role name is not a
		// role: casting it would let a foreign token grant Leader/Teammate.
		{"foreign trigger token", nil, RouterTriggerKind(TeamRoleTeammate), teamRoleUnknown, "router:decision-1"},
		{"leader trigger token", nil, RouterTriggerKind(TeamRoleLeader), teamRoleUnknown, "router:decision-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RouteDecisionOrigin(decision(tc.trigger), tc.origin)
			if got.Role != tc.role || got.Actor != tc.actor {
				t.Fatalf("origin = %+v, want role=%q actor=%q", got, tc.role, tc.actor)
			}
		})
	}
}

func TestTeamOriginFromWorkflowNodeState(t *testing.T) {
	runflowNode := RunflowNode{ID: "nr-1"}
	cases := []struct {
		name string
		node WorkflowNode
		role TeamRole
	}{
		{"agent node is teammate", WorkflowNode{ID: "build", Kind: NodeKindAgent}, TeamRoleTeammate},
		{"human gate is leader-side", WorkflowNode{ID: "approve", Kind: NodeKindHumanGate}, TeamRoleLeader},
		{"engine control node has no team role", WorkflowNode{ID: "when", Kind: NodeKindCondition}, teamRoleUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := WorkflowNodeOrigin(tc.node, runflowNode)
			if got.Role != tc.role || got.Actor != "node_run:nr-1" {
				t.Fatalf("origin = %+v, want role=%q actor=node_run:nr-1", got, tc.role)
			}
		})
	}
}
