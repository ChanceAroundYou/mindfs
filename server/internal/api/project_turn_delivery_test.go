package api

import (
	"strings"
	"testing"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

func TestLCProjectTurnDelivery(t *testing.T) {
	svc := &usecase.Service{}
	current := &session.Session{Type: session.TypeRouter}
	const rules = "stable instructions"
	for i, body := range []string{"第一轮", "  只核实，不要重派。\n"} {
		source := []string{"上轮报告", "最新回执"}[i]
		raw := mindfs.RenderRouterPromptEnvelope(mindfs.RouterPromptEnvelope{
			Version: 2, Kind: mindfs.RouterPromptKindUser, RawInput: body,
			Backgrounds: []mindfs.RouterPromptBackground{{Source: "worker", Body: source}},
		})
		input, err := projectRouterTurnInput(mindfs.RouterAgentRequest{Prompt: raw, DeveloperInstructions: rules})
		if err != nil {
			t.Fatal(err)
		}
		if input.Content != body || input.DeveloperInstructions != rules {
			t.Fatalf("history or persistent instructions contain transient data: %q / %q", input.Content, input.DeveloperInstructions)
		}
		prompt := svc.BuildPrompt(usecase.BuildPromptInput{Session: current, IsInitial: i == 0, Message: input.Content, RouterTurnEnvelope: input.RouterTurnEnvelope})
		env, err := mindfs.ParseRouterPromptEnvelope(prompt)
		if err != nil || env.RawInput != body || len(env.Backgrounds) != 1 || env.Backgrounds[0].Body != source {
			t.Fatalf("turn %d: received %+v, %v", i, env, err)
		}
		if _, err := projectRouterTurnInput(mindfs.RouterAgentRequest{Prompt: strings.Replace(raw, source, "corrupted", 1)}); err == nil {
			t.Fatal("corrupt frame accepted")
		}
	}
	if got := svc.BuildPrompt(usecase.BuildPromptInput{Session: &session.Session{}, Message: "plain", RouterTurnEnvelope: "unrelated"}); got != "plain" {
		t.Fatalf("ordinary prompt changed: %q", got)
	}
}
