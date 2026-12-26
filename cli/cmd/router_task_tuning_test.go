package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/app"
)

func TestTaskRouterProfile(t *testing.T) {
	const staged = `{"router":{"mode":"coordinate","agent":"claude","model":"sonnet","effort":"high","task":{"agent":"codex","model":"gpt-6.1-terra","effort":"low"}}}`
	var cfg startupConfig
	if err := json.Unmarshal([]byte(staged), &cfg); err != nil {
		t.Fatal(err)
	}
	roundTrip, _ := json.Marshal(cfg)
	var doc map[string]map[string]any
	_ = json.Unmarshal(roundTrip, &doc)
	if doc["router"]["task"] == nil {
		t.Fatal("task override discarded by config decoder")
	}
	want := app.RouterSelection{Agent: "codex", Model: "gpt-6.1-terra", Effort: "low"}
	for _, tc := range []struct {
		in       string
		expected app.RouterSelection
	}{
		{staged, want}, {`{"router":{"mode":"coordinate"}}`, want},
		{`{"router":{"agent":"claude","model":"sonnet"}}`, app.RouterSelection{}},
	} {
		var decoded startupConfig
		if err := json.Unmarshal([]byte(tc.in), &decoded); err != nil {
			t.Fatal(err)
		}
		var got app.RouterSelection
		err := applyStartupConfig(decoded, nil, startupFlags{TaskRouterSelection: &got})
		if err != nil || got != tc.expected {
			t.Fatalf("boot %+v %v", got, err)
		}
		v, ok := decodeRouterTuning([]byte(tc.in), nil, app.RouterTuning{})
		if !ok || v.Task != got {
			t.Fatalf("reload %+v %v", v, ok)
		}
	}
	v, ok := decodeRouterTuning([]byte(staged), nil, app.RouterTuning{})
	if !ok || v.Agent != "claude" || v.Model != "sonnet" || v.Effort != "high" {
		t.Fatalf("shared tuning changed: %+v", v)
	}
	if _, ok := decodeRouterTuning([]byte(`{"router":{"task":{"model":"sonnet"}}}`), nil, v); ok {
		t.Fatal("accepted incomplete override")
	}
	if _, ok := decodeRouterTuning([]byte(`{"router":{"task":{"agent":"claude","model":"gpt-6.1-terra","effort":"low"}}}`), nil, v); ok {
		t.Fatal("accepted mixed harness/model")
	}
	flags := map[string]bool{"router-agent": true, "router-model": true, "router-effort": true}
	if got, ok := decodeRouterTuning([]byte(staged), flags, v); !ok || got.Task != (app.RouterSelection{}) {
		t.Fatalf("flag lost: %+v", got)
	}
}

func TestStagedTaskProfileHotSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write := func(task string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"router":{"agent":"claude","model":"sonnet","effort":"low","task":`+task+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	write(`{"agent":"codex","model":"gpt-6.1-terra","effort":"low"}`)
	read := watchRouterTuning(ctx, path, nil, app.RouterTuning{}, 5*time.Millisecond)
	wait := func(model string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if v, ok := read(); ok && v.Task.Model == model && v.Agent == "claude" && v.Model == "sonnet" {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("lost task update %q or changed project selection", model)
	}
	wait("gpt-6.1-terra")
	write(`{"agent":"codex","model":"gpt-6.2-sol","effort":"low"}`)
	wait("gpt-6.2-sol")
	write("null")
	wait("")
}
