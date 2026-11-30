package usecase

import "testing"

func TestAllowsTransientSlashCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		agent   string
		command string
		want    bool
	}{
		{"codex", "status", true},
		{"codex", "login", true},
		{"antigravity", "login", true},
		{"antigravity", "status", false},
		{"claude", "login", false},
	}
	for _, tc := range cases {
		if got := AllowsTransientSlashCommand(tc.agent, tc.command); got != tc.want {
			t.Errorf("AllowsTransientSlashCommand(%q, %q) = %v, want %v", tc.agent, tc.command, got, tc.want)
		}
	}
}
