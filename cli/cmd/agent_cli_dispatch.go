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
	"mindfs/server/app"
)

// agentCLIRunDispatch is the thin CLI seam for the validated dispatch entry.
//
// Without --node (or with --node local) it runs locally and never touches the
// daemon: a claude or codex dispatch must work even when MindFS is not running.
// With --node <name> it hands the request to this node's own daemon gateway,
// which owns the node table and the link token.
func agentCLIRunDispatch(globals agentCLIGlobals, rest []string, addrOverride, localToken, callerToken string, tty bool, stdout, stderr io.Writer) int {
	if node := strings.TrimSpace(globals.node); node != "" && !strings.EqualFold(node, "local") {
		return agentCLIRunDispatchRemote(globals, node, rest, addrOverride, localToken, callerToken, tty, stdout, stderr)
	}
	baseURL, endpointToken := resolveMindFSDispatchEndpoint(globals)
	if callerToken == "" {
		callerToken = globals.callerToken
	}
	workDir, _ := os.Getwd()
	return dispatch.Run(context.Background(), dispatch.Options{
		Args:   rest,
		Stdin:  os.Stdin,
		Stdout: stdout,
		Stderr: stderr,
		Globals: dispatch.Globals{
			Root:        globals.root,
			Addr:        globals.addr,
			CallerToken: callerToken,
		},
		Env: dispatch.DefaultEnv(),
		Adapter: dispatch.AdapterOptions{
			MindFSBaseURL: baseURL,
			MindFSRoot:    globals.root,
			MindFSToken:   endpointToken,
			CallerToken:   callerToken,
			WorkDir:       workDir,
		},
	})
}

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

// resolveMindFSDispatchEndpoint mirrors the agent CLI's endpoint resolution.
// The explicit environment override is the escape hatch for non-default
// prefixes and remote nodes; otherwise the local daemon store supplies the
// address, deployment prefix and local CLI token.
func resolveMindFSDispatchEndpoint(globals agentCLIGlobals) (baseURL, token string) {
	if override := strings.TrimSpace(os.Getenv("MINDFS_DISPATCH_BASE_URL")); override != "" {
		return strings.TrimRight(override, "/"), ""
	}
	if addr := strings.TrimSpace(globals.addr); addr != "" {
		base := strings.TrimRight(addr, "/")
		if !strings.Contains(base, "://") {
			base = "http://" + base
		}
		if parsed, err := url.Parse(base); err == nil && strings.Trim(parsed.Path, "/") == "" {
			base += "/mindfs"
		}
		return base, ""
	}
	if endpoint, err := app.ReadLocalCLIEndpoint(""); err == nil {
		return agentCLIBaseURL(endpoint), endpoint.Token
	}
	return "http://127.0.0.1:7331/mindfs", ""
}