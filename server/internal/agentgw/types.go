// Package agentgw implements the local agent gateway: caller identity tokens,
// the loopback control-plane seam, and the cross-node router that reaches
// remote nodes directly when possible and through the controller relay
// otherwise.
package agentgw

import "net/http"

// CallerRole classifies who is calling the daemon through the local gateway.
type CallerRole string

const (
	RoleChat        CallerRole = "chat"
	RoleWorker      CallerRole = "worker"
	RoleSchedule    CallerRole = "schedule"
	RoleHeadless    CallerRole = "headless"
	RoleOperatorTTY CallerRole = "operator_tty"
)

// Anti-loop hop accounting for cross-node agent conversations (CUSTOM(M2)).
// DefaultMaxHopDepth is the limit an agent message may carry; an inbound turn at
// depth k makes its outbound messages k+1. MaxConfiguredHopDepth clamps the
// operator-configurable ceiling.
const (
	DefaultMaxHopDepth    = 5
	MaxConfiguredHopDepth = 10
)

// CallerIdentity is the resolved identity behind a caller token. SessionKey is
// the unit of revocation; TaskID/WorkflowRunID/NodeRunID identify the work a
// worker or scheduled caller belongs to.
type CallerIdentity struct {
	UserID        string     `json:"user_id"`
	NodeName      string     `json:"node_name"`
	RootID        string     `json:"root_id"`
	SessionKey    string     `json:"session_key"`
	TaskID        string     `json:"task_id"`
	WorkflowRunID string     `json:"workflow_run_id"`
	NodeRunID     string     `json:"node_run_id"`
	Agent         string     `json:"agent,omitempty"`
	Role          CallerRole `json:"role"`
}

// Node is the subset of a node row the router needs: the optional direct URL
// and the mandatory relay fallback URL.
type Node struct {
	ID       string
	Name     string
	URL      string
	RelayURL string
	Role     string
}

// Response is a fully-read HTTP response returned by the router.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}
