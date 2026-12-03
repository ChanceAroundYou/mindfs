package main

import "testing"

func TestAgentConfigSyncEnabledTriState(t *testing.T) {
	if got := agentConfigSyncEnabled(startupConfig{}); got != nil {
		t.Fatalf("未配置时 want nil，got %v", *got)
	}

	on := true
	if got := agentConfigSyncEnabled(startupConfig{
		AgentConfigSync: &startupAgentConfigSync{Enabled: &on},
	}); got == nil || !*got {
		t.Fatalf("显式 true want true，got %v", got)
	}

	off := false
	if got := agentConfigSyncEnabled(startupConfig{
		AgentConfigSync: &startupAgentConfigSync{Enabled: &off},
	}); got == nil || *got {
		t.Fatalf("显式 false want false，got %v", got)
	}

	// 配了段但没写 enabled：按启用处理，保持旧行为。
	if got := agentConfigSyncEnabled(startupConfig{
		AgentConfigSync: &startupAgentConfigSync{},
	}); got == nil || !*got {
		t.Fatalf("空段 want true，got %v", got)
	}
}
