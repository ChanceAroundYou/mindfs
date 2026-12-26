package acp

import (
	"os"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// buildMindFSMCPServers wires the `mindfs mcp` stdio server into an ACP session
// so the agent can reach this node's gateway tools. It injects nothing when the
// gateway address is unknown, so a session never starts carrying a broken MCP
// child: the address comes from the managed env (MINDFS_ADDR) and the child
// re-reads its local CLI token from local-cli-tokens.json on its own.
func buildMindFSMCPServers(addr, command string, channel ...string) []acp.McpServer {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		// ACP session/new requires an array even during probes. Hermes rejects null.
		return []acp.McpServer{}
	}
	command = strings.TrimSpace(command)
	if command == "" {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			command = exe
		} else {
			command = "mindfs"
		}
	}
	env := []acp.EnvVariable{{Name: "MINDFS_ADDR", Value: addr}}
	if len(channel) > 0 && channel[0] != "" {
		env = append(env, acp.EnvVariable{Name: "MINDFS_SESSION_CHANNEL", Value: channel[0]})
	}
	return []acp.McpServer{{
		Stdio: &acp.McpServerStdio{
			Name:    "mindfs",
			Command: command,
			Args:    []string{"mcp"},
			Env:     env,
		},
	}}
}
