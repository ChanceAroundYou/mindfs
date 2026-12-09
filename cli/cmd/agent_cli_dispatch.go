package main

import (
	"context"
	"net/url"
	"os"
	"strings"

	"io"

	"mindfs/internal/dispatch"
	"mindfs/server/app"
)

// agentCLIRunDispatch is the thin CLI seam for the validated dispatch entry.
// It deliberately does not construct the agent gateway client: a claude or
// codex dispatch must work without a running MindFS daemon. The MindFS
// adapter resolves the loopback base URL from the local daemon store.
func agentCLIRunDispatch(globals agentCLIGlobals, rest []string, stdout, stderr io.Writer, callerToken string) int {
	baseURL, localToken := resolveMindFSDispatchEndpoint(globals)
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
			MindFSToken:   localToken,
			CallerToken:   callerToken,
			WorkDir:       workDir,
		},
	})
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
