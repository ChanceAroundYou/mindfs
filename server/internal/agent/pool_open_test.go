package agent

import "testing"

func TestPoolOpenInjectsNodeEnvWithoutLeakingCallerTokenToSharedProcesses(t *testing.T) {
	pool := NewPool(Config{})
	pool.SetManagedEnv(map[string]string{
		"MINDFS_MANAGED":    "1",
		"MINDFS_NODE":       "home",
		"MINDFS_ADDR":       "127.0.0.1:7331",
		"MINDFS_CLI":        "/usr/local/bin/mindfs",
		"MINDFS_SKILLS_DIR": "/usr/local/share/mindfs/skills",
	})

	nodeEnv := []string{
		"MINDFS_MANAGED",
		"MINDFS_NODE",
		"MINDFS_ADDR",
		"MINDFS_CLI",
		"MINDFS_SKILLS_DIR",
	}

	claude := pool.runtimeChildEnv(ProtocolClaudeSDK, map[string]string{"KEEP": "1"}, "caller-abc")
	if claude["KEEP"] != "1" {
		t.Fatalf("claude env dropped existing entry: %#v", claude)
	}
	for _, key := range nodeEnv {
		if claude[key] == "" {
			t.Fatalf("claude env missing %s: %#v", key, claude)
		}
	}
	if claude["MINDFS_CALLER_TOKEN"] != "caller-abc" {
		t.Fatalf("claude env caller token = %q, want caller-abc", claude["MINDFS_CALLER_TOKEN"])
	}

	// Codex app-server and ACP agents are long-lived shared processes: a caller
	// token in their env would authenticate every conversation on the node.
	for _, protocol := range []Protocol{ProtocolCodexSDK, ProtocolACP} {
		env := pool.runtimeChildEnv(protocol, nil, "caller-abc")
		for _, key := range nodeEnv {
			if env[key] == "" {
				t.Fatalf("%s env missing %s: %#v", protocol, key, env)
			}
		}
		if _, ok := env["MINDFS_CALLER_TOKEN"]; ok {
			t.Fatalf("%s env leaked MINDFS_CALLER_TOKEN: %#v", protocol, env)
		}
	}
}
