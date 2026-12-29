package codex

import (
	"testing"

	"github.com/fanwenlin/codex-go-sdk/types"
)

func TestAstra63TurnSettings(t *testing.T) {
	exec := NewAppServerExec("", nil, nil, types.ClientInfo{}, "", "")
	for _, effort := range []string{"max", "ultra", "persistent"} {
		params, err := exec.buildTurnParams("thread-1", CodexExecArgs{
			Input: "code", Model: "gpt-6.3-astra", ModelReasoningEffort: effort, FastService: "on",
		})
		if err != nil {
			t.Fatal(err)
		}
		assertParam(t, params, "effort", effort)
		assertParam(t, params, "serviceTier", "fast")
	}
}
