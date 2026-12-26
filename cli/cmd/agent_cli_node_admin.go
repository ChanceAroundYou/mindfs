package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"io"
	"mindfs/server/app"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const nodeAdminUsage = `usage:
  mindfs node set-url <name> --url <url>
  mindfs node register <name> --role <worker|edge> --relay-url <url>
  mindfs node issue-token <name> --out <new-file> [--ttl-hours 720]
  mindfs node bootstrap <name> --out <new-file> [--ttl-hours 720]
  mindfs node online <name>
`

func agentCLINodeAdmin(args []string, c *agentCLIClient, stdout, stderr io.Writer) int {
	if c.directAddr || c.node != "" {
		return usageErr(stderr, nodeAdminUsage)
	}
	var role, relayURL, outFile, ttlText, directURL string
	pos, err := parseKanbanArgs(args[1:], nodeAdminUsage, map[string]*string{"--url": &directURL, "--role": &role, "--relay-url": &relayURL, "--out": &outFile, "--ttl-hours": &ttlText}, nil)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	if (args[0] != "set-url" && directURL != "") || len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return usageErr(stderr, nodeAdminUsage)
	}
	switch args[0] {
	case "set-url":
		if directURL == "" || role != "" || relayURL != "" || outFile != "" || ttlText != "" {
			return usageErr(stderr, nodeAdminUsage)
		}
		return kanbanRequest(c, http.MethodPost, "/local/api/agent/nodes/set-url", map[string]string{"name": pos[0], "url": directURL}, false, stdout, stderr)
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
	case "bootstrap":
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
		var status struct {
			Role    string `json:"role"`
			Addr    string `json:"addr"`
			Profile struct {
				TokenDir string `json:"token_dir"`
			} `json:"profile"`
		}
		if _, err := c.Do(context.Background(), http.MethodGet, "/local/api/agent/status", nil, &status); err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		if status.Role != "controller" || !filepath.IsAbs(status.Profile.TokenDir) {
			return agentCLIExitWithError(stderr, fmt.Errorf("bootstrap requires the local controller"))
		}
		var existing []struct {
			Name string `json:"name"`
		}
		if _, err := c.Do(context.Background(), http.MethodGet, "/local/api/agent/nodes", nil, &existing); err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		for _, n := range existing {
			if strings.EqualFold(strings.TrimSpace(n.Name), strings.TrimSpace(pos[0])) {
				return agentCLIExitWithError(stderr, fmt.Errorf("node name already exists"))
			}
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		f, err := os.OpenFile(outFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("create token file: %w", err))
		}
		defer f.Close()
		ep, err := app.ReadLocalCLIEndpoint(status.Addr)
		if err != nil || ep.Prefix == "" {
			return agentCLIExitWithError(stderr, fmt.Errorf("local controller endpoint unavailable"))
		}
		localBase := "http://" + status.Addr + ep.Prefix
		token, err := app.IssueLocalBootstrapRelay(context.Background(), c.http, localBase, status.Profile.TokenDir, id.String(), strings.TrimSpace(pos[0]), ttl)
		if err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("bootstrap failed; inspect reserved file %s before retrying: %w", outFile, err))
		}
		if _, err = io.WriteString(f, token+"\n"); err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("token issued but write failed: %w", err))
		}
		if err = f.Sync(); err != nil {
			return agentCLIExitWithError(stderr, fmt.Errorf("token issued but sync failed: %w", err))
		}
		result, _ := json.Marshal(map[string]string{"name": pos[0], "instance_id": id.String(), "token_file": outFile})
		fmt.Fprintln(stdout, string(result))
		return exitOK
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
