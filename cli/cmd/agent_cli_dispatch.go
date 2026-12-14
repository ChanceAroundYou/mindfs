package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"mindfs/internal/dispatch"
)

// agentCLIRunDispatch hands the validated dispatch request to a node's daemon
// gateway. Without --node (or with --node local) the local node is the target.
// Harness execution lives in the daemon's Turn engine, so dispatch requires the
// daemon to be running.
func agentCLIRunDispatch(globals agentCLIGlobals, rest []string, addrOverride, localToken, callerToken string, tty bool, stdout, stderr io.Writer) int {
	node := strings.TrimSpace(globals.node)
	if node == "" {
		node = "local"
	}
	return agentCLIRunDispatchRemote(globals, node, rest, addrOverride, localToken, callerToken, tty, stdout, stderr)
}

// agentCLIRunDispatchRemote parses locally (usage errors never reach the
// daemon), then posts to /local/api/agent/dispatch. The origin daemon owns the
// node table and the link token; the target verdict is returned verbatim.
func agentCLIRunDispatchRemote(globals agentCLIGlobals, node string, rest []string, addrOverride, localToken, callerToken string, tty bool, stdout, stderr io.Writer) int {
	inv, err := dispatch.Parse(rest, os.Stdin)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch:", err.Error())
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, dispatch.Usage)
		return dispatch.CodeOf(err)
	}
	client, err := newAgentCLIClient(addrOverride, localToken, callerToken, tty, globals)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	body := map[string]any{
		"harness": inv.Harness,
		"model":   inv.Model,
		"prompt":  inv.Prompt,
	}
	if globals.root != "" {
		body["root_id"] = globals.root
	}
	if inv.Timeout > 0 {
		body["timeout"] = inv.Timeout.String()
	}
	if strings.EqualFold(strings.TrimSpace(node), "local") {
		// The daemon does not share the CLI's working directory; pass it for the
		// local target so dispatch keeps running from where the user invoked it.
		if workDir, err := os.Getwd(); err == nil && strings.TrimSpace(workDir) != "" {
			body["work_dir"] = workDir
		}
	}
	receipt, err := dispatchSubmitAndPoll(context.Background(), client, node, body, dispatchPollBudget(inv.Timeout))
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	if payload, err := json.MarshalIndent(receipt, "", "  "); err == nil {
		fmt.Fprintln(stdout, string(payload))
	} else {
		return agentCLIExitWithError(stderr, err)
	}
	return intOf(receipt["exit_code"])
}

// dispatchPollSlice bounds one poll long-poll. It stays well under the shared
// http.Client timeout, which now bounds a single HTTP round trip rather than a
// whole dispatch.
const dispatchPollSlice = 20 * time.Second

// dispatchPollMargin is added past the job timeout so the target can return its
// own timeout receipt before the CLI stops waiting.
const dispatchPollMargin = 30 * time.Second

// dispatchRunningJob returns the job id when receipt is an accepted-but-running
// dispatch that still needs polling. Terminal receipts (completed, preflight
// failure, unreachable node) return "".
func dispatchRunningJob(receipt map[string]any) string {
	status, _ := receipt["status"].(string)
	if !strings.EqualFold(strings.TrimSpace(status), "running") {
		return ""
	}
	jobID, _ := receipt["job_id"].(string)
	return strings.TrimSpace(jobID)
}

// dispatchSubmitAndPoll posts a dispatch and, when the origin accepts it as a
// running job, long-polls it to a terminal receipt. On budget timeout the job is
// left running on the target; this never cancels it.
func dispatchSubmitAndPoll(ctx context.Context, client *agentCLIClient, node string, body map[string]any, budget time.Duration) (map[string]any, error) {
	path := "/local/api/agent/dispatch?node=" + url.QueryEscape(node)
	var receipt map[string]any
	if _, err := client.Do(ctx, http.MethodPost, path, body, &receipt); err != nil {
		return nil, err
	}
	jobID := dispatchRunningJob(receipt)
	if jobID == "" {
		return receipt, nil
	}
	return dispatchPollUntil(ctx, client, node, jobID, budget)
}

// dispatchTimeoutValue parses a raw --timeout argument, falling back to the
// dispatch default so the poll budget matches what the target will run.
func dispatchTimeoutValue(raw string) time.Duration {
	if raw = strings.TrimSpace(raw); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return dispatch.DefaultTimeout
}

// dispatchPollBudget gives the CLI the same wait window the target uses: the
// job timeout plus a grace window for a timeout receipt to come back.
func dispatchPollBudget(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		timeout = dispatch.DefaultTimeout
	}
	return timeout + dispatchPollMargin
}

// dispatchPollUntil long-polls the origin for jobID in slices until it completes
// or budget runs out. A budget timeout returns a receipt for a job that keeps
// running on the target; it never cancels the job.
func dispatchPollUntil(ctx context.Context, client *agentCLIClient, node, jobID string, budget time.Duration) (map[string]any, error) {
	deadline := time.Now().Add(budget)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return map[string]any{
				"job_id":      jobID,
				"status":      "poll_timeout",
				"exit_code":   dispatch.ExitNodeUnreachable,
				"executed_on": node,
				"error":       fmt.Sprintf("dispatch job %s still running after %s; it continues on the target", jobID, budget),
			}, nil
		}
		wait := dispatchPollSlice
		if remaining < wait {
			wait = remaining
		}
		q := url.Values{}
		q.Set("node", node)
		q.Set("job", jobID)
		q.Set("wait", wait.String())
		var view map[string]any
		if _, err := client.Do(ctx, http.MethodGet, "/local/api/agent/dispatch?"+q.Encode(), nil, &view); err != nil {
			return nil, err
		}
		if dispatchRunningJob(view) == "" {
			return view, nil
		}
	}
}
