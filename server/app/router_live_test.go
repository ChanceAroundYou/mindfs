package app

import (
	"testing"

	"mindfs/server/internal/kanban"
)

func TestRouterTuningSharedAcrossWorkspaces(t *testing.T) {
	model := "ok"
	opts := StartOptions{RouterMode: "coordinate", RouterModel: "ok", RouterLiveTuning: func() (RouterTuning, bool) {
		return RouterTuning{Agent: "claude", Model: model}, true
	}}
	config := routerConfigFromOptions(opts)
	a, b := new(kanban.Service), new(kanban.Service)
	a.SetRouterConfig(config)
	if got := a.RouterConfig().Model; got != "haiku" {
		t.Fatalf("initial model=%q", got)
	}
	model = "os"
	b.SetRouterConfig(config)
	for _, svc := range []*kanban.Service{a, b} {
		got := svc.RouterConfig()
		if got.Model != "sonnet" || got.Mode != kanban.RouterModeCoordinate || got.Effort != "low" {
			t.Fatalf("live=%+v", got)
		}
	}
	if taskConfigFromOptions(opts).Model != "haiku" {
		t.Fatal("router changed worker defaults")
	}
}
