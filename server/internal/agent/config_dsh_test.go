package agent

import (
	"path/filepath"
	"slices"
	"testing"
)

// DSH 自己初始化 profile。重装或升级时再写 cordis.patch.yml 会清空用户的模型选择。
func TestDSHLifecyclePreservesProfile(t *testing.T) {
	cfg, err := loadConfigFile(filepath.Join("..", "..", "..", "agents.json"))
	if err != nil {
		t.Fatal(err)
	}
	dsh, ok := cfg.GetAgent("dsh")
	if !ok || dsh.Protocol != ProtocolACP || !slices.Equal(dsh.Args, []string{"--profile", "mindfs-acp"}) {
		t.Fatal("未选择独立的 DSH ACP profile")
	}
	want := LifecycleCommands{
		"npm install -g @deepseek-ai/dsh@next",
		"dsh plugin --profile mindfs-acp add -w @openma/deepseek-harness-acp@0.4.45 --save-exact",
	}
	for name, commands := range map[string]LifecycleCommands{"install": dsh.InstallCommands, "update": dsh.UpdateCommands} {
		if !slices.Equal(commands, want) {
			t.Errorf("%s 应只安装 DSH 和已验收的 ACP，实际有 %d 条命令", name, len(commands))
		}
	}
}
