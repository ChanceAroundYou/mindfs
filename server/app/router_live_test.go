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

func TestRouterTaskSelectionAtBootAndReload(t *testing.T) {
	terra := RouterSelection{Agent: "codex", Model: "gpt-6.1-terra", Effort: "low"}
	opts := StartOptions{RouterMode: "coordinate", RouterAgent: "claude", RouterModel: "sonnet", TaskRouterSelection: terra}
	svc := new(kanban.Service)
	svc.SetRouterConfig(routerConfigFromOptions(opts))
	check := func(sel RouterSelection) {
		t.Helper()
		cfg := svc.RouterConfig()
		if cfg.Task != sel || cfg.Agent != "claude" || cfg.Model != "sonnet" || taskConfigFromOptions(opts).Model != "haiku" {
			t.Fatal("task override leaked or was lost")
		}
	}
	check(terra)
	next := RouterTuning{Agent: "claude", Model: "sonnet", Task: RouterSelection{Agent: "codex", Model: "gpt-6.2-sol", Effort: "low"}}
	opts.RouterLiveTuning = func() (RouterTuning, bool) { return next, true }
	svc.SetRouterConfig(routerConfigFromOptions(opts))
	check(next.Task)
	next.Task = RouterSelection{}
	check(RouterSelection{})
}
