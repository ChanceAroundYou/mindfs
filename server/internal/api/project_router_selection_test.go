package api

import (
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"testing"
)

func TestProjectEffortCatalog(t *testing.T) {
	opt := projectModelCatalog(agent.Status{Name: "codex", DefaultModelID: "astra", CurrentModelID: "other", Efforts: []string{"low", "high", "xhigh"}, Models: []types.ModelInfo{
		{ID: "astra", SupportEffort: true, Efforts: []string{"low", "high"}},
		{ID: "other", SupportEffort: true},
		{ID: "none"},
		{ID: "hidden", Hidden: true},
	}})
	if opt.DefaultModelID != "astra" || len(opt.Models) != 3 || !opt.Models[0].SupportEffort {
		t.Fatal(opt)
	}
	for _, c := range []struct {
		id, effort string
		want       bool
	}{
		{"", "high", true}, {"", "xhigh", false}, {"astra", "xhigh", false}, {"other", "xhigh", true}, {"none", "high", false}, {"hidden", "", false}, {"astra", "", true}, {"other", "invalid", false},
	} {
		if got := validProjectSelection([]projectAgentOption{opt}, "codex", c.id, &c.effort); got != c.want {
			t.Errorf("case %+v got %v", c, got)
		}
	}
}

func TestProjectFastServiceCatalog(t *testing.T) {
	opt := projectModelCatalog(agent.Status{Name: "codex", SupportsFastService: true, DefaultFastService: "on"})
	if !opt.SupportsFastService || opt.DefaultFastService != "on" {
		t.Fatalf("missing FAST capability: %+v", opt)
	}
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"codex", "on", true}, {"codex", "off", true}, {"codex", "fast", false}, {"codex", "", false}, {"claude", "on", false},
	} {
		if got := validProjectFastService([]projectAgentOption{opt, {Name: "claude"}}, c.name, &c.value); got != c.want {
			t.Errorf("case %+v got %v", c, got)
		}
	}
	on := "on"
	if validProjectFastService([]projectAgentOption{{Name: "codex"}}, "codex", &on) || !validProjectFastService(nil, "claude", nil) {
		t.Fatal("missing capability or omitted override handled incorrectly")
	}
}
