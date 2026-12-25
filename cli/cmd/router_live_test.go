package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/app"
)

func TestRouterTuningReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path+".new", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	boot := app.RouterTuning{Agent: "claude", Model: "haiku", Effort: "low"}
	write(`{"router":{"agent":"claude","model":"haiku","effort":"low"}}`)
	read := watchRouterTuning(t.Context(), path, map[string]bool{"router-agent": true}, boot, 5*time.Millisecond)
	wait := func(want app.RouterTuning) {
		t.Helper()
		until := time.Now().Add(3 * time.Second)
		for {
			got, ok := read()
			if ok && got == want {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("got %+v ok=%t want %+v", got, ok, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(boot)
	write(`{"task":{"model":"haiku"},"router":{"agent":"codex","model":"sonnet","effort":"high","turn_timeout":"2m","idle_close":"5m"}}`)
	want := app.RouterTuning{Agent: "claude", Model: "sonnet", Effort: "high", TurnTimeout: 2 * time.Minute, IdleClose: 5 * time.Minute}
	wait(want)
	for _, bad := range []string{`{"router":`, `{}`, `{"router":{"model":"wrong","idle_close":"broken"}}`, `{"router":{"turn_timeout":"-1s"}}`} {
		if _, ok := decodeRouterTuning([]byte(bad), nil, boot); ok {
			t.Fatalf("accepted %s", bad)
		}
		write(bad)
		time.Sleep(15 * time.Millisecond)
		if got, ok := read(); !ok || got != want {
			t.Fatalf("lost last good snapshot: %+v", got)
		}
	}
	write(`{"router":{"model":"haiku","effort":"low"}}`)
	wait(boot)
}

func TestRouterTuningExplicitFlags(t *testing.T) {
	boot := app.RouterTuning{Agent: "claude", Model: "sonnet", Effort: "high", TurnTimeout: time.Minute, IdleClose: time.Hour}
	got, ok := decodeRouterTuning([]byte(`{"router":{"agent":"codex","model":"other","effort":"low","turn_timeout":"bad","idle_close":"bad"}}`),
		map[string]bool{"router-agent": true, "router-model": true, "router-effort": true, "router-turn-timeout": true, "router-idle-close": true}, boot)
	if !ok || got != boot {
		t.Fatalf("flags lost: %+v ok=%v", got, ok)
	}
}
