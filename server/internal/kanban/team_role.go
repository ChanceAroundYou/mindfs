package kanban

import (
	"errors"
	"fmt"
	"strings"
)

// Task 10: Team is the collaboration semantics of one dynamic workflow run, not
// a new orchestrator, data model or mailbox.
//
//   - The Leader is the Router: the only actor that may author/modify an
//     unstarted plan, pick a Connector, aggregate Teammate reports and advance
//     the Run.
//   - A Teammate is an Agent node: it may only execute its assigned node and
//     report results/artifacts. It must not modify the plan, create peers or
//     recursively delegate.
//
// Authorization reuses the existing workspace, approval and node-execution
// permissions. This file only decides *which role may cross the team boundary*;
// it adds no runtime state. A denied operation fails closed with a typed,
// diagnosable error instead of silently continuing.
type TeamRole string

const (
	TeamRoleLeader   TeamRole = "leader"
	TeamRoleTeammate TeamRole = "teammate"
)

// Valid reports whether the role is one the team runtime knows.
func (r TeamRole) Valid() bool {
	return r == TeamRoleLeader || r == TeamRoleTeammate
}

// teamRoleUnknown marks provenance whose token is not a recognized team role.
// It is deliberately outside the valid role set so authorization fails closed.
// Persisted tokens must be mapped explicitly; casting an arbitrary token would
// let one literally spelled "leader" confer Leader authority.
const teamRoleUnknown TeamRole = "unknown"

// TeamCapability is an action that crosses the Leader/Teammate boundary.
type TeamCapability string

const (
	// Leader-only capabilities.
	TeamCapPlanMutation       TeamCapability = "plan_mutation"
	TeamCapConnectorSelection TeamCapability = "connector_selection"
	TeamCapReportAggregation  TeamCapability = "report_aggregation"
	TeamCapRunAdvancement     TeamCapability = "run_advancement"
	TeamCapCreateTeammate     TeamCapability = "create_teammate"

	// Teammate capabilities.
	TeamCapExecuteNode  TeamCapability = "execute_node"
	TeamCapReportResult TeamCapability = "report_result"

	// TeamCapRecursiveDelegation is forbidden to every role. A Teammate must not
	// spawn work outside the DAG, and the Leader creates Teammates only through
	// the planned graph (TeamCapCreateTeammate), never by ad-hoc recursion.
	TeamCapRecursiveDelegation TeamCapability = "recursive_delegation"
)

// ErrTeamPermissionDenied is the sentinel for every fail-closed team denial.
var ErrTeamPermissionDenied = errors.New("team permission denied")

// TeamPermissionDeniedError carries enough context to be diagnosed from a
// Router decision error, a node failure or a session tool-use denial.
type TeamPermissionDeniedError struct {
	Role       TeamRole
	Capability TeamCapability
	Actor      string
	Detail     string
}

func (e *TeamPermissionDeniedError) Error() string { return e.Diagnostic() }

// Diagnostic is the stable, structured reason recorded in the trajectory.
func (e *TeamPermissionDeniedError) Diagnostic() string {
	actor := e.Actor
	if actor == "" {
		actor = "unknown"
	}
	detail := e.Detail
	if detail == "" {
		detail = "capability is not granted to this team role"
	}
	return fmt.Sprintf("team permission denied: role=%q capability=%q actor=%q: %s",
		e.Role, e.Capability, actor, detail)
}

func (e *TeamPermissionDeniedError) Unwrap() error { return ErrTeamPermissionDenied }

// TeamRoleAllows is the single capability matrix. Unknown roles and capabilities
// return false, so every caller fails closed by construction.
func TeamRoleAllows(role TeamRole, capability TeamCapability) bool {
	switch capability {
	case TeamCapPlanMutation,
		TeamCapConnectorSelection,
		TeamCapReportAggregation,
		TeamCapRunAdvancement,
		TeamCapCreateTeammate:
		return role == TeamRoleLeader
	case TeamCapExecuteNode,
		TeamCapReportResult:
		return role == TeamRoleTeammate
	default:
		return false
	}
}

// AuthorizeTeamCapability fails closed for unknown roles and forbidden
// capabilities. actor is recorded verbatim for diagnosis.
func AuthorizeTeamCapability(role TeamRole, capability TeamCapability, actor string) error {
	if !role.Valid() {
		return &TeamPermissionDeniedError{
			Role: role, Capability: capability, Actor: actor,
			Detail: "unknown team role",
		}
	}
	if TeamRoleAllows(role, capability) {
		return nil
	}
	return &TeamPermissionDeniedError{Role: role, Capability: capability, Actor: actor}
}

// TeamCapabilityForRouterAction maps a Router action to the team capability it
// exercises. ok=false means the action does not cross the team boundary (chat,
// questions, supervision noise) and stays unrestricted.
func TeamCapabilityForRouterAction(kind RouterActionKind) (TeamCapability, bool) {
	switch kind {
	case RouterActionRunWorkflow, RouterActionSaveWorkflow:
		// Launching or saving a plan is what creates the Agent nodes that run
		// as Teammates.
		return TeamCapCreateTeammate, true
	case RouterActionSkipNode, RouterActionCreateApproval, RouterActionPatchRun, RouterActionSetNodeSession:
		return TeamCapPlanMutation, true
	case RouterActionSetNodeModel:
		return TeamCapConnectorSelection, true
	case RouterActionMessageAgent,
		RouterActionDeliver,
		RouterActionAnswerWaiting,
		RouterActionRetryNode,
		RouterActionResumeRun,
		RouterActionRetryDirect,
		RouterActionPauseTask,
		RouterActionPauseRun,
		RouterActionResumeTask,
		RouterActionCancelNode,
		RouterActionCancelRun,
		RouterActionCancelTask,
		RouterActionFinishWorktree,
		RouterActionSessionMaintenance,
		RouterActionRepointSession:
		return TeamCapRunAdvancement, true
	case RouterActionComplete, RouterActionRecordAcceptance:
		return TeamCapReportAggregation, true
	default:
		return "", false
	}
}

// TeamOrigin attributes one runtime operation to a team role. It is always
// derived from persisted runtime state (a route decision and its origin
// activity, or a workflow node and its node run), never from a request field
// the user or an agent can set.
type TeamOrigin struct {
	Role  TeamRole
	Actor string
}

// RouteDecisionOrigin resolves who authored a route decision from the state the
// runtime already stored for it.
//
// The Router applies actions on behalf of the origin activity. A user activity
// or a supervision trigger therefore acts as Leader authority. An
// agent-authored origin is a Teammate: it cannot launder a plan mutation through
// a route decision. When there is no origin activity (legacy direct applies and
// system supervision), the persisted trigger decides; only known Router
// triggers confer Leader authority. Any other token is attributed to the
// unknown-role sentinel, never cast into a TeamRole, so a foreign token such as
// "leader" fails closed instead of silently escalating.
func RouteDecisionOrigin(decision *RouterDecision, origin *TaskActivity) TeamOrigin {
	actor := "router:unknown"
	if decision != nil && strings.TrimSpace(decision.ID) != "" {
		actor = "router:" + strings.TrimSpace(decision.ID)
	}
	if origin != nil {
		switch strings.TrimSpace(origin.Role) {
		case RoleUser:
			return TeamOrigin{Role: TeamRoleLeader, Actor: actor}
		case RoleAgent:
			return TeamOrigin{Role: TeamRoleTeammate, Actor: "agent:" + strings.TrimSpace(origin.ID)}
		default:
			return TeamOrigin{Role: teamRoleUnknown, Actor: "activity:" + strings.TrimSpace(origin.ID)}
		}
	}
	if decision == nil {
		return TeamOrigin{Actor: actor}
	}
	trigger := strings.TrimSpace(string(decision.TriggerKind))
	if trigger == "" || isRouterTriggerKind(trigger) {
		return TeamOrigin{Role: TeamRoleLeader, Actor: actor}
	}
	return TeamOrigin{Role: teamRoleUnknown, Actor: actor}
}

func isRouterTriggerKind(kind string) bool {
	switch RouterTriggerKind(kind) {
	case RouterTriggerUserMessage,
		RouterTriggerRunSettled,
		RouterTriggerRunFailed,
		RouterTriggerGateWaiting,
		RouterTriggerRunStalled,
		RouterTriggerDirectStalled,
		RouterTriggerStartup,
		RouterTriggerCompletionBlocked,
		RouterTriggerTurnSettled,
		RouterTriggerTurnInterrupted,
		RouterTriggerTurnStalled,
		RouterTriggerTurnHeartbeat,
		RouterTriggerTaskOrphaned,
		// Worker 升级请求是平台事件，等同巡检触发：Router 作为 Leader 裁决，
		// 工作者的诉求本身不构成 PlanMutation 授权。
		RouterTriggerWorkerRequest:
		return true
	default:
		return false
	}
}

// WorkflowNodeOrigin resolves the actor of a node dispatch from the node's role
// in the graph. Agent nodes are Teammates and only they execute node work. A
// human gate is resolved on the Leader/user side, so dispatching it through the
// node executor is a forbidden Leader execution. Engine control nodes
// (condition/loop/notify) are not team actors at all and stay unknown-role
// denials.
func WorkflowNodeOrigin(node WorkflowNode, nodeRun NodeRun) TeamOrigin {
	actor := "node:" + strings.TrimSpace(node.ID)
	if id := strings.TrimSpace(nodeRun.ID); id != "" {
		actor = "node_run:" + id
	}
	switch node.Kind {
	case NodeKindAgent:
		return TeamOrigin{Role: TeamRoleTeammate, Actor: actor}
	case NodeKindHumanGate:
		return TeamOrigin{Role: TeamRoleLeader, Actor: actor}
	default:
		// Engine control nodes are not team actors. Do not cast an arbitrary
		// node kind into a role; keep it on the fail-closed sentinel.
		return TeamOrigin{Role: teamRoleUnknown, Actor: actor}
	}
}

// authorizeWorkflowNodeDispatch is the single node-execution gate. It is called
// before any claim, workspace, session or external turn so a forbidden actor
// leaves no side effect.
func authorizeWorkflowNodeDispatch(node WorkflowNode, nodeRun NodeRun) error {
	origin := WorkflowNodeOrigin(node, nodeRun)
	return AuthorizeTeamCapability(origin.Role, TeamCapExecuteNode, origin.Actor)
}

// authorizeWorkflowNodeResultReport is the single gate for recording a node's
// terminal result. Reporting is a Teammate capability; a Leader-side gate that
// reaches a result sink (via recovery or a mis-wired caller) must fail closed
// before the row is written.
func authorizeWorkflowNodeResultReport(node WorkflowNode, nodeRun NodeRun) error {
	origin := WorkflowNodeOrigin(node, nodeRun)
	return AuthorizeTeamCapability(origin.Role, TeamCapReportResult, origin.Actor)
}

// AuthorizeRouterAction verifies that role may apply the Router action. The
// caller resolves the role from RouteDecisionOrigin; a Teammate origin is
// rejected for every Leader action.
func AuthorizeRouterAction(role TeamRole, action RouterAction, actor string) error {
	// A route decision authored by an Agent node belongs to a Teammate. Any
	// execution action it requests would start work outside that node's assigned
	// DAG position: recursive delegation, which is forbidden to every role. This
	// is checked before the generic matrix so the denial names recursion rather
	// than the Leader-only action it happens to resemble.
	if role == TeamRoleTeammate && action.IsExecutionAction() {
		return AuthorizeTeamCapability(role, TeamCapRecursiveDelegation, actor)
	}
	capability, ok := TeamCapabilityForRouterAction(action.Kind)
	if !ok {
		return nil
	}
	return AuthorizeTeamCapability(role, capability, actor)
}
