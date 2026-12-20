package kanban

import (
	"strings"
	"testing"
)

// 首次会话策略只有两种取值，未配置落 new_session（plan §8.1）。
func TestParseSessionStrategyDefaultsToNewSession(t *testing.T) {
	tests := []struct {
		name   string
		params map[string]any
	}{
		{"没有参数", nil},
		{"参数是空串", map[string]any{WorkflowNodeSessionStrategyParam: "  "}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			strategy, key, err := ParseSessionStrategy(WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: tc.params})
			if err != nil {
				t.Fatalf("ParseSessionStrategy: %v", err)
			}
			if strategy != SessionStrategyNew {
				t.Fatalf("strategy = %q, want %q", strategy, SessionStrategyNew)
			}
			if key != "" {
				t.Fatalf("key = %q, want empty", key)
			}
		})
	}
}

func TestParseSessionStrategySpecifiedRequiresKey(t *testing.T) {
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		WorkflowNodeSessionStrategyParam: string(SessionStrategySpecified),
	}}
	_, _, err := ParseSessionStrategy(node)
	if err == nil {
		t.Fatal("specified_session without key must be rejected")
	}
	// 报错必须指名缺的是哪个键，用户才知道该补什么。
	if !strings.Contains(err.Error(), WorkflowNodeSpecifiedSessionKeyParam) {
		t.Fatalf("error must name %s, got %q", WorkflowNodeSpecifiedSessionKeyParam, err.Error())
	}

	node.Params[WorkflowNodeSpecifiedSessionKeyParam] = "  sess-1 "
	strategy, key, err := ParseSessionStrategy(node)
	if err != nil {
		t.Fatalf("ParseSessionStrategy: %v", err)
	}
	if strategy != SessionStrategySpecified || key != "sess-1" {
		t.Fatalf("got (%q, %q), want (%q, sess-1)", strategy, key, SessionStrategySpecified)
	}
}

// new_session 不绑别人：写了 specified_session_key 也不生效。
func TestParseSessionStrategyNewSessionIgnoresSpecifiedKey(t *testing.T) {
	node := WorkflowNode{ID: "build", Kind: NodeKindAgent, Params: map[string]any{
		WorkflowNodeSessionStrategyParam:     string(SessionStrategyNew),
		WorkflowNodeSpecifiedSessionKeyParam: "sess-1",
	}}
	strategy, key, err := ParseSessionStrategy(node)
	if err != nil {
		t.Fatalf("ParseSessionStrategy: %v", err)
	}
	if strategy != SessionStrategyNew || key != "" {
		t.Fatalf("got (%q, %q), want (%q, \"\")", strategy, key, SessionStrategyNew)
	}
}

// 旧策略名不做运行期兼容：一律明确拒绝，不静默回落。
func TestParseSessionStrategyRejectsLegacyValues(t *testing.T) {
	for _, legacy := range []string{"always_new", "per_node"} {
		node := WorkflowNode{ID: "n", Kind: NodeKindAgent, Params: map[string]any{
			WorkflowNodeSessionStrategyParam: legacy,
		}}
		_, _, err := ParseSessionStrategy(node)
		if err == nil {
			t.Fatalf("legacy %q must be rejected", legacy)
		}
		if !strings.Contains(err.Error(), legacy) {
			t.Fatalf("error must quote %q, got %q", legacy, err.Error())
		}
	}
}

func TestSessionStrategyProblems(t *testing.T) {
	problems := SessionStrategyProblems("n", map[string]any{WorkflowNodeSessionStrategyParam: "per_node"})
	if len(problems) != 1 || problems[0].Param != WorkflowNodeSessionStrategyParam {
		t.Fatalf("bad value must report one problem on %s, got %+v", WorkflowNodeSessionStrategyParam, problems)
	}
	problems = SessionStrategyProblems("n", map[string]any{
		WorkflowNodeSessionStrategyParam: string(SessionStrategySpecified),
	})
	if len(problems) != 1 || problems[0].Param != WorkflowNodeSpecifiedSessionKeyParam {
		t.Fatalf("missing key must report one problem on %s, got %+v", WorkflowNodeSpecifiedSessionKeyParam, problems)
	}
	if got := SessionStrategyProblems("n", map[string]any{
		WorkflowNodeSessionStrategyParam:     string(SessionStrategySpecified),
		WorkflowNodeSpecifiedSessionKeyParam: "sess-1",
	}); len(got) != 0 {
		t.Fatalf("valid pair must be clean, got %+v", got)
	}
}
