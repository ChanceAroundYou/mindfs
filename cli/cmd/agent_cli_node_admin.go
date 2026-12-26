package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const nodeAdminUsage = `usage:
  mindfs node register <name> --role <worker|edge> --relay-url <url>
  mindfs node issue-token <name> --out <new-file> [--ttl-hours 720]
  mindfs node online <name>
`

func agentCLINodeAdmin(args []string, c *agentCLIClient, stdout, stderr io.Writer) int {
	if c.directAddr || c.node != "" {
		return usageErr(stderr, nodeAdminUsage)
	}
	var role, relayURL, outFile, ttlText string
	pos, err := parseKanbanArgs(args[1:], nodeAdminUsage, map[string]*string{"--role": &role, "--relay-url": &relayURL, "--out": &outFile, "--ttl-hours": &ttlText}, nil)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return usageErr(stderr, nodeAdminUsage)
	}
	switch args[0] {
	case "online":
		if role != "" || relayURL != "" || outFile != "" || ttlText != "" {
			return usageErr(stderr, nodeAdminUsage)
		}
		var result struct {
			Online bool `json:"online"`
		}
		if _, err := c.Do(context.Background(), http.MethodGet, "/local/api/agent/nodes/online?name="+url.QueryEscape(pos[0]), nil, &result); err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		if result.Online {
			fmt.Fprintln(stdout, "online")
			return exitOK
		}
		fmt.Fprintln(stdout, "offline")
		return exitRuntime
	case "register":
		if (role != "worker" && role != "edge") || strings.TrimSpace(relayURL) == "" || outFile != "" || ttlText != "" {
			return usageErr(stderr, nodeAdminUsage)
		}
		return kanbanRequest(c, http.MethodPost, "/local/api/agent/nodes/register", map[string]any{"name": pos[0], "role": role, "relay_url": relayURL}, false, stdout, stderr)
	case "issue-token":
		if outFile == "" || role != "" || relayURL != "" {
			return usageErr(stderr, nodeAdminUsage)
		}
		ttl := 720
		if ttlText != "" {
			ttl, err = strconv.Atoi(ttlText)
			if err != nil || ttl < 1 || ttl > 720 {
				return usageErr(stderr, nodeAdminUsage)
			}
		}
		// Reserve the destination before issuing: never overwrite an existing token.
		f, err := os.OpenFile(outFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("create token file: %w", err))
		}
		defer f.Close()
		var result struct {
			Token string `json:"token"`
		}
		if _, err = c.Do(context.Background(), http.MethodPost, "/local/api/agent/nodes/issue-token", map[string]any{"name": pos[0], "ttl_hours": ttl}, &result); err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("token request failed; token may already have been issued and previous token invalidated; inspect %s before retrying: %w", outFile, err))
		}
		if result.Token == "" {
			return agentCLIExitWithError(stderr, fmt.Errorf("token response empty; inspect %s", outFile))
		}
		if _, err = io.WriteString(f, result.Token+"\n"); err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("token issued but write to %s failed: %w", outFile, err))
		}
		if err = f.Sync(); err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("token issued but syncing %s failed: %w", outFile, err))
		}
		fmt.Fprintf(stdout, "token written to %s\n", outFile)
		return exitOK
	}
	return usageErr(stderr, nodeAdminUsage)
}
