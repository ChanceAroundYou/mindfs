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
	path := "/local/api/agent/dispatch?node=" + url.QueryEscape(node)
	var receipt map[string]any
	if _, err := client.Do(context.Background(), http.MethodPost, path, body, &receipt); err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	if payload, err := json.MarshalIndent(receipt, "", "  "); err == nil {
		fmt.Fprintln(stdout, string(payload))
	} else {
		return agentCLIExitWithError(stderr, err)
	}
	return intOf(receipt["exit_code"])
}
