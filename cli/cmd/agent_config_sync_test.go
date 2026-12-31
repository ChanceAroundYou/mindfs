package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/internal/codexsync"
)

func TestAgentConfigSyncCommandDispatchesSingleMode(t *testing.T) {
	for _, test := range []struct {
		flag string
		mode codexsync.Mode
	}{
		{"--check", codexsync.ModeCheck},
		{"--apply", codexsync.ModeApply},
		{"--sync", codexsync.ModeSync},
		{"--render", codexsync.ModeRender},
		{"--check-runtime", codexsync.ModeCheckRuntime},
	} {
		t.Run(test.flag, func(t *testing.T) {
			var output bytes.Buffer
			handled, err := runAgentConfigSyncCommandWith([]string{"agents-config-sync", test.flag}, &output, func(_ context.Context, mode codexsync.Mode) (codexsync.Result, error) {
				if mode != test.mode {
					t.Fatalf("mode = %q, want %q", mode, test.mode)
				}
				return codexsync.Result{State: "synced", Message: "safe"}, nil
			})
			if err != nil || !handled {
				t.Fatalf("handled=%t err=%v", handled, err)
			}
			var result codexsync.Result
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatalf("command output is not JSON: %v", err)
			}
			if result.State != "synced" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestAgentConfigSyncCommandRejectsAmbiguousMode(t *testing.T) {
	for _, args := range [][]string{
		{"agents-config-sync"},
		{"agents-config-sync", "--check", "--sync"},
		{"agents-config-sync", "--apply", "extra"},
		{"agents-config-sync", "--render", "--sync"},
	} {
		handled, err := runAgentConfigSyncCommandWith(args, &bytes.Buffer{}, func(context.Context, codexsync.Mode) (codexsync.Result, error) {
			t.Fatal("runner called for invalid command")
			return codexsync.Result{}, nil
		})
		if !handled || err == nil {
			t.Fatalf("args %v: handled=%t err=%v", args, handled, err)
		}
	}
}

func TestAgentConfigSyncCommandPrintsSafeStateWhenRunFails(t *testing.T) {
	var output bytes.Buffer
	secret := "do-not-print-this"
	handled, err := runAgentConfigSyncCommandWith([]string{"agents-config-sync", "--sync"}, &output, func(context.Context, codexsync.Mode) (codexsync.Result, error) {
		return codexsync.Result{State: "pending", Message: "sync pending"}, errors.New(secret)
	})
	if !handled || err == nil {
		t.Fatalf("handled=%t err=%v", handled, err)
	}
	if bytes.Contains(output.Bytes(), []byte(secret)) {
		t.Fatal("command output included raw sync error")
	}
}

func TestAgentConfigSyncRejectsEffectiveDeviceRole(t *testing.T) {
	control, edge, worker := "control", "edge", "worker"
	cases := []struct {
		cfg  startupConfig
		want bool
	}{
		{startupConfig{Role: &control, ControlSync: &startupControlSyncConfig{Role: &edge}}, true},
		{startupConfig{Role: &worker}, true},
		{startupConfig{Role: &control, Enrollment: &startupEnrollmentConfig{ControlSync: &startupControlSyncConfig{Role: &edge}}}, true},
		{startupConfig{Role: &control}, false},
	}
	for _, tc := range cases {
		if got := agentConfigDeviceRole(tc.cfg); got != tc.want {
			t.Fatalf("role %v: got %v", tc.cfg, got)
		}
	}
}

func TestAgentConfigSessionContextHonorsDisabled(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(config, "mindfs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"agent_config_sync":{"enabled":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	handled, err := runAgentConfigSyncCommandWith([]string{"agents-config-sync", "--session-context"}, &out, func(context.Context, codexsync.Mode) (codexsync.Result, error) {
		t.Fatal("runner called")
		return codexsync.Result{}, nil
	})
	if !handled || err == nil || !strings.Contains(err.Error(), "disabled") || out.Len() != 0 {
		t.Fatalf("handled %v, err %v, output %s", handled, err, out.String())
	}
}

func TestAgentConfigApplyDoesNotImportOnEffectiveEdge(t *testing.T) {
	home := t.TempDir()
	config := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "mindfs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"role":"control","control_sync":{"role":"edge"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(home, ".agents")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "AGENTS.md"), []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	handled, err := runAgentConfigSyncCommand([]string{"agents-config-sync", "--apply"})
	if !handled || err == nil {
		t.Fatalf("handled %v err %v", handled, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "agents")); !os.IsNotExist(err) {
		t.Fatalf("edge wrote managed root: %v", err)
	}
}
