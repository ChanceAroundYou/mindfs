package dispatchjob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"mindfs/internal/dispatch"
)

// NodeDoer forwards one request to a named node. agentgw.Router implements it.
type NodeDoer interface {
	DoNodeHeaders(ctx context.Context, userID, targetNode, method, path string, body []byte, headers map[string]string) (status int, respBody []byte, err error)
}

// RemoteOptions is the origin-side token configuration. It is shared with the
// target gate: both sides read the same node link token file.
type RemoteOptions struct {
	NodeToken string
}

// RemoteRequest is one cross-node dispatch at the origin.
type RemoteRequest struct {
	Node   string
	User   string
	Origin string
	Body   Request
}

// nowFunc is a test seam for the poll deadline.
var nowFunc = time.Now

const nodeTokenHeader = "X-MindFS-Node-Token"

// PollSlice bounds one long-poll. It matches the agent session wait rhythm.
const PollSlice = 20 * time.Second

// RunRemote submits a job on the target node and polls it to completion. The
// returned map is the receipt printed by the CLI: on success it is the target
// receipt plus transport metadata; on a transport failure it is an origin
// receipt that never fabricates target fields.
func RunRemote(ctx context.Context, doer NodeDoer, opts RemoteOptions, rr RemoteRequest) map[string]any {
	node := strings.TrimSpace(rr.Node)
	if node == "" {
		return originReceipt(dispatch.ExitUsage, "usage", "a target node is required", node, rr.Origin, "")
	}
	if _, err := NormalizeTimeout(rr.Body.Timeout); err != nil {
		return originReceipt(dispatch.ExitUsage, "usage", err.Error(), node, rr.Origin, "")
	}
	payload, err := json.Marshal(rr.Body)
	if err != nil {
		return originReceipt(dispatch.ExitUsage, "usage", "encode request: "+err.Error(), node, rr.Origin, "")
	}
	headers := map[string]string{}
	if tok := strings.TrimSpace(opts.NodeToken); tok != "" {
		headers[nodeTokenHeader] = tok
	}

	status, body, err := doer.DoNodeHeaders(ctx, rr.User, node, http.MethodPost, "/api/dispatch/jobs", payload, headers)
	if err != nil {
		return originReceipt(dispatch.ExitNodeUnreachable, "node_unreachable", err.Error(), node, rr.Origin, "")
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "target does not expose cross-node dispatch", node, rr.Origin, "")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", fmt.Sprintf("target rejected the node token (HTTP %d)", status), node, rr.Origin, "")
	case status == http.StatusBadRequest:
		return originReceipt(dispatch.ExitPreflightFailed, "preflight_failed", snippet(body), node, rr.Origin, "")
	case status < 200 || status >= 300:
		return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", fmt.Sprintf("target dispatch submit failed (HTTP %d): %s", status, snippet(body)), node, rr.Origin, "")
	}

	var submitted JobView
	if err := json.Unmarshal(body, &submitted); err != nil || strings.TrimSpace(submitted.JobID) == "" {
		return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "target returned no job id", node, rr.Origin, "")
	}
	// A canceled origin (Ctrl-C, caller deadline) must cancel the target job,
	// otherwise it keeps a harness turn running with nobody polling the result.
	stopCancel := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cancelRemoteJob(doer, rr, headers, submitted.JobID)
		case <-stopCancel:
		}
	}()
	defer close(stopCancel)

	deadline := nowFunc().Add(pollBudget(rr.Body.Timeout))
	for {
		view, ok, pollErr := pollOnce(ctx, doer, rr, headers, submitted.JobID)
		if pollErr != nil {
			return originReceipt(dispatch.ExitNodeUnreachable, "node_unreachable", pollErr.Error(), node, rr.Origin, submitted.JobID)
		}
		if !ok {
			return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "target lost the dispatch job", node, rr.Origin, submitted.JobID)
		}
		if view.Status == "completed" {
			return completedReceipt(view, node, rr.Origin)
		}
		if nowFunc().After(deadline) {
			return originReceipt(dispatch.ExitNodeUnreachable, "poll_timeout", "dispatch job did not finish before the deadline", node, rr.Origin, submitted.JobID)
		}
		select {
		case <-ctx.Done():
			return originReceipt(dispatch.ExitNodeUnreachable, "node_unreachable", ctx.Err().Error(), node, rr.Origin, submitted.JobID)
		default:
		}
	}
}

// RunLocal executes a dispatch against this process's own job service. It is the
// `--node <self>` path: it must not go through the remote router, which on a
// controller only exposes the control plane.
func RunLocal(ctx context.Context, svc *Service, rr RemoteRequest) map[string]any {
	if svc == nil {
		return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "local dispatch service unavailable", rr.Node, rr.Origin, "")
	}
	view, err := svc.Submit(rr.Body)
	if err != nil {
		return originReceipt(dispatch.ExitPreflightFailed, "preflight_failed", err.Error(), rr.Node, rr.Origin, "")
	}
	stopCancel := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			svc.Cancel(view.JobID)
		case <-stopCancel:
		}
	}()
	defer close(stopCancel)

	deadline := nowFunc().Add(pollBudget(rr.Body.Timeout))
	for {
		got, ok := svc.Get(view.JobID, PollSlice)
		if !ok {
			return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "local dispatch job disappeared", rr.Node, rr.Origin, view.JobID)
		}
		if got.Status == "completed" {
			return completedReceipt(got, rr.Node, rr.Origin)
		}
		if nowFunc().After(deadline) {
			return originReceipt(dispatch.ExitNodeUnreachable, "poll_timeout", "dispatch job did not finish before the deadline", rr.Node, rr.Origin, view.JobID)
		}
		select {
		case <-ctx.Done():
			return originReceipt(dispatch.ExitNodeUnreachable, "node_unreachable", ctx.Err().Error(), rr.Node, rr.Origin, view.JobID)
		default:
		}
	}
}

func cancelRemoteJob(doer NodeDoer, rr RemoteRequest, headers map[string]string, jobID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	path := "/api/dispatch/jobs/" + jobID + "/cancel"
	// Best effort: the origin is already aborting, a failed cancel only leaves
	// the target to finish on its own timeout.
	_, _, _ = doer.DoNodeHeaders(ctx, rr.User, rr.Node, http.MethodPost, path, nil, headers)
}

func pollOnce(ctx context.Context, doer NodeDoer, rr RemoteRequest, headers map[string]string, jobID string) (JobView, bool, error) {
	path := "/api/dispatch/jobs/" + jobID + "?wait=" + PollSlice.String()
	status, body, err := doer.DoNodeHeaders(ctx, rr.User, rr.Node, http.MethodGet, path, nil, headers)
	if err != nil {
		return JobView{}, false, err
	}
	switch {
	case status == http.StatusNotFound:
		return JobView{}, false, nil
	case status < 200 || status >= 300:
		return JobView{}, false, fmt.Errorf("target job poll failed (HTTP %d): %s", status, snippet(body))
	}
	var view JobView
	if err := json.Unmarshal(body, &view); err != nil {
		return JobView{}, false, fmt.Errorf("target job poll returned invalid JSON: %w", err)
	}
	return view, true, nil
}

func completedReceipt(view JobView, node, origin string) map[string]any {
	out := map[string]any{
		"executed_on": node,
		"origin_node": origin,
		"transport":   "node",
		"job_id":      view.JobID,
	}
	if len(view.Receipt) > 0 {
		if err := json.Unmarshal(view.Receipt, &out); err != nil {
			// A malformed target receipt is not a success; report it honestly.
			return originReceipt(dispatch.ExitNodeIncompatible, "node_incompatible", "target receipt was not valid JSON", node, origin, view.JobID)
		}
	}
	// Target verdict is authoritative; never overwrite it with the origin's own.
	out["exit_code"] = view.ExitCode
	out["executed_on"] = node
	out["origin_node"] = origin
	out["transport"] = "node"
	out["job_id"] = view.JobID
	if _, ok := out["status"]; !ok {
		out["status"] = statusForExit(view.ExitCode)
	}
	if view.Error != "" {
		if _, ok := out["error"]; !ok {
			out["error"] = view.Error
		}
	}
	return out
}

func originReceipt(exit int, status, message, node, origin, jobID string) map[string]any {
	out := map[string]any{
		"exit_code":   exit,
		"status":      status,
		"error":       message,
		"executed_on": node,
		"origin_node": origin,
		"transport":   "node",
	}
	if jobID != "" {
		out["job_id"] = jobID
	}
	return out
}

func pollBudget(timeout string) time.Duration {
	d, err := NormalizeTimeout(timeout)
	if err != nil {
		d = dispatch.DefaultTimeout
	}
	// Give the target a small grace window past its own execution timeout so a
	// timeout receipt can still come back instead of being clipped here.
	return d + 30*time.Second
}

func statusForExit(code int) string {
	switch code {
	case dispatch.ExitOK:
		return "ok"
	case dispatch.ExitDispatchFailed:
		return "dispatch_failed"
	case dispatch.ExitUsage:
		return "usage"
	case dispatch.ExitUnknownHarness:
		return "unknown_harness"
	case dispatch.ExitUnsupportedModel:
		return "unsupported_model"
	case dispatch.ExitPreflightFailed:
		return "preflight_failed"
	case dispatch.ExitModelMismatch:
		return "model_mismatch"
	default:
		return "dispatch_failed"
	}
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	if s == "" {
		return "empty response"
	}
	return s
}
