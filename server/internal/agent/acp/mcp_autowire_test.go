package acp

import (
	"encoding/json"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
)

func TestBuildMindFSMCPServersInjectsOneStdioServer(t *testing.T) {
	servers := buildMindFSMCPServers("127.0.0.1:7331", "/opt/mindfs/bin/mindfs")
	if len(servers) != 1 {
		t.Fatalf("want exactly 1 MCP server, got %d", len(servers))
	}
	stdio := servers[0].Stdio
	if stdio == nil {
		t.Fatal("MCP server must use the stdio transport")
	}
	if stdio.Name != "mindfs" {
		t.Fatalf("name = %q, want mindfs", stdio.Name)
	}
	if stdio.Command != "/opt/mindfs/bin/mindfs" {
		t.Fatalf("command = %q, want the CLI path", stdio.Command)
	}
	if len(stdio.Args) != 1 || stdio.Args[0] != "mcp" {
		t.Fatalf("args = %v, want [mcp]", stdio.Args)
	}
	var addr string
	for _, ev := range stdio.Env {
		if ev.Name == "MINDFS_ADDR" {
			addr = ev.Value
		}
	}
	if addr != "127.0.0.1:7331" {
		t.Fatalf("MINDFS_ADDR env = %q, want the gateway address", addr)
	}
}

func TestBuildMindFSMCPServersSkipsWhenAddrMissing(t *testing.T) {
	for _, addr := range []string{"", "   "} {
		req := acpsdk.NewSessionRequest{
			Cwd:        "/workspace",
			McpServers: buildMindFSMCPServers(addr, "/opt/mindfs/bin/mindfs"),
		}
		wire, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(wire), `"mcpServers":[]`) {
			t.Errorf("addr=%q: session/new must send an empty MCP array, got %s", addr, wire)
		}
	}
}

func TestBuildMindFSMCPServersFallsBackToExecutable(t *testing.T) {
	servers := buildMindFSMCPServers("127.0.0.1:7331", "")
	if len(servers) != 1 {
		t.Fatalf("want 1 server, got %d", len(servers))
	}
	if strings.TrimSpace(servers[0].Stdio.Command) == "" {
		t.Fatal("empty command must fall back to a concrete executable")
	}
}
