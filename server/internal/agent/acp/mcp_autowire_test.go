package acp

import (
	"strings"
	"testing"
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
	if servers := buildMindFSMCPServers("", "/opt/mindfs/bin/mindfs"); len(servers) != 0 {
		t.Fatalf("no gateway address must inject nothing, got %d", len(servers))
	}
	if servers := buildMindFSMCPServers("   ", ""); len(servers) != 0 {
		t.Fatalf("blank address must inject nothing, got %d", len(servers))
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
