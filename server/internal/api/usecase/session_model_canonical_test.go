package usecase

import "testing"

// 模型名进入运行时与落盘前必须归一成全名；历史短名只作为输入兼容。
// 非 Claude 家族（含第三方带上游前缀的 id）不能被改写。
func TestNormalizeAgentModelCanonicalizesClaudeFamiliesOnly(t *testing.T) {
	cases := []struct {
		agent, in, want string
	}{
		{"claude", "os", "sonnet"},
		{"claude", "ok", "haiku"},
		{"claude", "op", "opus"},
		{"claude", "of", "fable"},
		{"claude", "os[1m]", "sonnet[1m]"},
		{"claude", "OP[1M]", "opus[1m]"},
		{"claude", "sonnet", "sonnet"},
		{"claude", "haiku[1m]", "haiku[1m]"},
		{"claude", "deepseek-v4-pro", "deepseek-v4-pro"},
		{"claude", "deepseek-official::os", "deepseek-official::os"},
		{"codex", "os", "os"},
		{"claude", "", ""},
		{"codex", "", ""},
	}
	for _, tc := range cases {
		if got := normalizeAgentModel(tc.agent, tc.in); got != tc.want {
			t.Fatalf("normalizeAgentModel(%q, %q) = %q, want %q", tc.agent, tc.in, got, tc.want)
		}
	}
}
