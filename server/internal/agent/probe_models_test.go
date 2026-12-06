package agent

import (
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestSanitizeDefaultModelID(t *testing.T) {
	models := []agenttypes.ModelInfo{{ID: "default"}, {ID: "d4p"}, {ID: "d4"}}
	// 过期默认模型（fable 不在目录）回退到目录第一个非 default。
	st := SanitizeDefaultModelID(Status{DefaultModelID: "fable", Models: models})
	if st.DefaultModelID != "d4p" {
		t.Fatalf("stale default = %q, want d4p", st.DefaultModelID)
	}
	// 目录内模型保留。
	st = SanitizeDefaultModelID(Status{DefaultModelID: "d4p", Models: models})
	if st.DefaultModelID != "d4p" {
		t.Fatalf("valid default = %q, want d4p", st.DefaultModelID)
	}
	// [1m] 后缀不影响归属：sonnet[1m] 与目录中的 sonnet 等价，保留。
	st = SanitizeDefaultModelID(Status{DefaultModelID: "sonnet[1m]", Models: []agenttypes.ModelInfo{{ID: "sonnet"}, {ID: "opus"}}})
	if st.DefaultModelID != "sonnet[1m]" {
		t.Fatalf("1m default = %q, want sonnet[1m]", st.DefaultModelID)
	}
	// 短缩略名不再与全名等价：claude 目录里 op 不可通，回退到 sonnet。
	st = SanitizeDefaultModelID(Status{
		Name:           "claude",
		DefaultModelID: "op",
		Models:         []agenttypes.ModelInfo{{ID: "default"}, {ID: "opus"}, {ID: "sonnet"}, {ID: "haiku"}},
	})
	if st.DefaultModelID != "sonnet" {
		t.Fatalf("legacy short default = %q, want sonnet", st.DefaultModelID)
	}
	// Claude 的过期默认模型优先回退到 sonnet，而不是目录第一项 opus。
	st = SanitizeDefaultModelID(Status{
		Name:           "claude",
		DefaultModelID: "glm-4",
		Models:         []agenttypes.ModelInfo{{ID: "default"}, {ID: "opus"}, {ID: "sonnet"}, {ID: "haiku"}},
	})
	if st.DefaultModelID != "sonnet" {
		t.Fatalf("claude fallback = %q, want sonnet", st.DefaultModelID)
	}
	// 无目录（探活未完成）保持现状。
	st = SanitizeDefaultModelID(Status{DefaultModelID: "haiku"})
	if st.DefaultModelID != "haiku" {
		t.Fatalf("empty catalog default = %q, want haiku", st.DefaultModelID)
	}
}