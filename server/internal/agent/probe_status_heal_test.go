package agent

import (
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func healProber(statuses map[string]Status) (*Prober, *[]string) {
	calls := []string{}
	p := &Prober{
		statuses:     statuses,
		modelRetryAt: make(map[string]time.Time),
		reprobe:      func(name string) { calls = append(calls, name) },
	}
	return p, &calls
}

func TestRefreshModelsIfEmptyReprobesOnlyEmptyAvailableAgents(t *testing.T) {
	p, calls := healProber(map[string]Status{
		"antigravity": {Name: "antigravity", Installed: true, Available: true},
		"codex":       {Name: "codex", Installed: true, Available: true, Models: []agenttypes.ModelInfo{{ID: "gpt-6"}}},
		"broken":      {Name: "broken", Installed: true, Available: false},
	})
	if p.RefreshModelsIfEmpty("antigravity") != true {
		t.Fatal("available agent with empty models should be reprobed")
	}
	for _, name := range []string{"codex", "broken", "missing", ""} {
		if p.RefreshModelsIfEmpty(name) {
			t.Fatalf("%q must not be reprobed", name)
		}
	}
	if len(*calls) != 1 || (*calls)[0] != "antigravity" {
		t.Fatalf("reprobe calls = %v", *calls)
	}
}

func TestRefreshModelsIfEmptyHonorsCooldown(t *testing.T) {
	p, calls := healProber(map[string]Status{
		"antigravity": {Name: "antigravity", Installed: true, Available: true},
	})
	if !p.RefreshModelsIfEmpty("antigravity") {
		t.Fatal("first refresh should be scheduled")
	}
	if p.RefreshModelsIfEmpty("antigravity") {
		t.Fatal("second refresh inside cooldown must be skipped")
	}
	p.mu.Lock()
	p.modelRetryAt["antigravity"] = time.Now().Add(-emptyModelsReprobeCooldown - time.Second)
	p.mu.Unlock()
	if !p.RefreshModelsIfEmpty("antigravity") {
		t.Fatal("refresh after cooldown should be scheduled")
	}
	if len(*calls) != 2 {
		t.Fatalf("reprobe calls = %v", *calls)
	}
}
