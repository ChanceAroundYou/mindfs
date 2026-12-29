package usecase

import (
	"strings"
	"testing"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
)

const expectedCodexContextAdvice = "Prefer path:line hits and focused reads. Aggregate large results locally, retaining needed text, failures and verification."
const codexContextAdviceMarker = "Prefer path:line hits and focused reads."

func adviceTestToken(t *testing.T, instructions string) string {
	t.Helper()
	const marker = "--caller-token "
	idx := strings.Index(instructions, marker)
	if idx < 0 {
		t.Fatal("developer instructions have no caller token")
	}
	fields := strings.Fields(instructions[idx+len(marker):])
	if len(fields) == 0 {
		t.Fatal("developer instructions have an empty caller token")
	}
	return strings.TrimRight(fields[0], ".,;:`")
}

func TestCodexContextReadAdviceInjectionLifecycle(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	svc := newRuntimeTestService(reg)

	first := svc.UserAgentDeveloperInstructions("s1", "mindfs", "", "codex")
	if strings.Count(first, codexContextAdviceMarker) != 1 {
		t.Fatalf("new Codex chat advice count = %d, want 1", strings.Count(first, codexContextAdviceMarker))
	}
	firstToken := adviceTestToken(t, first)

	second := svc.UserAgentDeveloperInstructions("s1", "mindfs", "", "codex")
	if strings.Count(second, codexContextAdviceMarker) != 1 {
		t.Fatalf("reused Codex chat advice count = %d, want 1", strings.Count(second, codexContextAdviceMarker))
	}
	if got := adviceTestToken(t, second); got != firstToken {
		t.Fatalf("reused runtime token differs from initial token")
	}

	base := strings.TrimSuffix(second, "\n"+expectedCodexContextAdvice)
	if got, want := len(second)-len(base), len(expectedCodexContextAdvice)+1; got != want {
		t.Fatalf("advice adds %d bytes, want %d including line separator", got, want)
	}

	// A daemon restart loses the registry token; the resumed developer block
	// still carries the advice and receives a fresh token.
	restarted := newRuntimeTestService(agentgw.NewCallerRegistry())
	resumed := restarted.UserAgentDeveloperInstructions("s1", "mindfs", "", "codex")
	if strings.Count(resumed, codexContextAdviceMarker) != 1 {
		t.Fatalf("restored Codex chat advice count = %d, want 1", strings.Count(resumed, codexContextAdviceMarker))
	}
	if got := adviceTestToken(t, resumed); got == firstToken {
		t.Fatalf("restored runtime token unexpectedly reused stale token")
	}
}

func TestCodexContextReadAdviceIsScopedToRuntimeChats(t *testing.T) {
	reg := agentgw.NewCallerRegistry()
	base := newRuntimeTestService(reg)

	cases := []struct {
		name  string
		svc   *Service
		sess  string
		root  string
		task  string
		agent string
	}{
		{name: "worker task", svc: base, sess: "worker", root: "mindfs", task: "task_1", agent: "codex"},
		{name: "worker turn", svc: &Service{Registry: base.Registry, workerTurn: "owner"}, sess: "worker-turn", root: "mindfs", agent: "codex"},
		{name: "files boundary", svc: &Service{Registry: base.Registry, filesBoundary: &types.WorkerBoundary{}}, sess: "files", root: "mindfs", agent: "codex"},
		{name: "non Codex", svc: base, sess: "claude", root: "mindfs", agent: "claude"},
		{name: "no runtime", svc: &Service{}, sess: "offline", root: "mindfs", agent: "codex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.svc.UserAgentDeveloperInstructions(tc.sess, tc.root, tc.task, tc.agent)
			if strings.Contains(got, codexContextAdviceMarker) {
				t.Fatalf("unexpected Codex context advice in %s developer instructions", tc.name)
			}
		})
	}
}
