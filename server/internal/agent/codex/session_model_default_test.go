package codex

import "testing"

// Codex 没有名为 "default" 的模型；通用哨兵必须翻成「不指定模型」，
// 让 CLI 用自己配置里的默认模型。具体模型原样透传。
func TestHarnessModelArgTranslatesDefaultSentinel(t *testing.T) {
	for _, in := range []string{"default", " Default "} {
		if got := harnessModelArg(in); got != "" {
			t.Fatalf("harnessModelArg(%q) = %q, want empty (no explicit model)", in, got)
		}
	}
	if got := harnessModelArg("  gpt-6-sol  "); got != "gpt-6-sol" {
		t.Fatalf("harnessModelArg concrete model = %q, want trimmed name", got)
	}
}
