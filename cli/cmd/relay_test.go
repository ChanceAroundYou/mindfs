package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/app"
)

func strptr(v string) *string { return &v }
func boolptr(v bool) *bool    { return &v }

func TestRelayOptionsDerivesLegacyEdge(t *testing.T) {
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Role:       strptr("edge"),
		PrimaryURL: strptr("https://controller.example/mindfs"),
		TokenFile:  strptr("/tmp/token"),
		InstanceID: strptr("edge-01"),
		RelayName:  strptr("office-pc"),
		CAFile:     strptr("/tmp/ca.pem"),
	}}
	cs := &app.ControlSyncOptions{
		Enabled: true, Role: "edge", PrimaryURL: "https://controller.example/mindfs",
		Token: "shared-token", InstanceID: "edge-01", RelayName: "office-pc", CAFile: "/tmp/ca.pem",
	}
	got, err := relayOptions(cfg, "edge", cs)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Enabled || got.Role != "edge" || got.Token != "shared-token" ||
		got.PrimaryURL != "https://controller.example/mindfs" || got.Name != "office-pc" ||
		got.InstanceID != "edge-01" || got.CAFile != "/tmp/ca.pem" {
		t.Fatalf("legacy relay options = %+v", got)
	}

	// 没配对（没有 token）时不拨隧道，服务照常起。
	cs.Token = ""
	if got, err := relayOptions(cfg, "edge", cs); err != nil || got != nil {
		t.Fatalf("pending pairing relay = %+v, err = %v", got, err)
	}
}

func TestRelayOptionsWorkerEnrollment(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "relay.token")
	if err := os.WriteFile(tokenPath, []byte(" relay-secret \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := startupConfig{
		Role: strptr("worker"),
		Enrollment: &startupEnrollmentConfig{
			ControllerURL: strptr("https://127.0.0.1:7441"),
			InstanceID:    strptr("worker-01"),
			Role:          strptr("worker"),
			Relay: &startupEnrollmentRelay{
				Name:      strptr("worker-01"),
				TokenFile: strptr(tokenPath),
				CAFile:    strptr(filepath.Join(dir, "ca.pem")),
			},
		},
	}
	got, err := relayOptions(cfg, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Role != "worker" || got.Token != "relay-secret" ||
		got.InstanceID != "worker-01" || got.Name != "worker-01" || !got.Enabled {
		t.Fatalf("worker relay options = %+v", got)
	}
	if got.CAFile != filepath.Join(dir, "ca.pem") || got.PrimaryURL != "https://127.0.0.1:7441" {
		t.Fatalf("worker relay url/ca = %+v", got)
	}

	disabled := *cfg.Enrollment.Relay
	disabled.Enabled = boolptr(false)
	cfg.Enrollment.Relay = &disabled
	_, err = relayOptions(cfg, "worker", nil)
	if err == nil || !strings.Contains(err.Error(), "worker requires relay") {
		t.Fatalf("disabled worker relay err = %v; want \"worker requires relay\"", err)
	}
}

func TestRelayOptionsFallsBackToNodeName(t *testing.T) {
	nodeName := "pc"
	cfg := startupConfig{
		Node: &startupNodeConfig{Name: &nodeName},
		ControlSync: &startupControlSyncConfig{
			Role: strptr("edge"), RelayName: strptr(""),
		},
	}
	cs := &app.ControlSyncOptions{
		Enabled: true, Role: "edge", PrimaryURL: "https://controller.example/mindfs",
		Token: "shared-token", InstanceID: "edge-01",
	}
	got, err := relayOptions(cfg, "edge", cs)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Name != "pc" {
		t.Fatalf("relay 名应回退到节点名：%+v", got)
	}

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "relay.token")
	if err := os.WriteFile(tokenPath, []byte("relay-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = startupConfig{
		Node: &startupNodeConfig{Name: &nodeName},
		Enrollment: &startupEnrollmentConfig{
			ControllerURL: strptr("https://controller.example/mindfs"),
			InstanceID:    strptr("worker-01"),
			Relay:         &startupEnrollmentRelay{TokenFile: strptr(tokenPath)},
		},
	}
	got, err = relayOptions(cfg, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Name != "pc" {
		t.Fatalf("enrollment relay 名应回退到节点名：%+v", got)
	}
}

func TestRelayOptionsWorkerDefaultsNameToNodeName(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "relay.token")
	if err := os.WriteFile(tokenPath, []byte("relay-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nodeName := "pc-wsl"
	cfg := startupConfig{
		Node: &startupNodeConfig{Name: &nodeName},
		Enrollment: &startupEnrollmentConfig{
			ControllerURL: strptr("https://home.xiaokubao.space/mindfs"),
			Relay:         &startupEnrollmentRelay{TokenFile: strptr(tokenPath)},
		},
	}
	got, err := relayOptions(cfg, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Enabled || got.Name != "pc-wsl" {
		t.Fatalf("worker relay should default name to node.name: %+v", got)
	}
}

func TestRelayOptionsWorkerImplicitRelay(t *testing.T) {
	// An enrolled worker without an explicit relay block still relays when the
	// profile carries the default relay.token; the relay name defaults to node.name.
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	tokenDir := filepath.Join(configHome, "mindfs", "profiles", "default")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokenDir, "relay.token"), []byte("implicit-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nodeName := "pc-wsl"
	cfg := startupConfig{
		Node: &startupNodeConfig{Name: &nodeName},
		Enrollment: &startupEnrollmentConfig{
			ControllerURL: strptr("https://home.xiaokubao.space/mindfs"),
			InstanceID:    strptr("pc-wsl-01"),
		},
	}
	got, err := relayOptions(cfg, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Enabled || got.Name != "pc-wsl" || got.Token != "implicit-secret" || got.Role != "worker" {
		t.Fatalf("implicit worker relay = %+v", got)
	}
}

func TestRelayOptionsRejectsControllerAndMissingFields(t *testing.T) {
	cfg := startupConfig{Enrollment: &startupEnrollmentConfig{
		ControllerURL: strptr("https://controller.example"),
		Relay:         &startupEnrollmentRelay{TokenFile: strptr("/tmp/token")},
	}}
	if _, err := relayOptions(cfg, "controller", nil); err == nil {
		t.Fatal("controller accepted relay")
	}
	if _, err := relayOptions(cfg, "worker", nil); err == nil {
		t.Fatal("missing instance_id/controller_url accepted")
	}
}

func TestApplyStartupConfigEnrollmentRole(t *testing.T) {
	role := "controller"
	flags := startupFlags{Role: &role}
	cfg := startupConfig{Enrollment: &startupEnrollmentConfig{Role: strptr("worker")}}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	if role != "worker" {
		t.Fatalf("role = %q, want worker", role)
	}

	role = "edge"
	if err := applyStartupConfig(cfg, map[string]bool{"role": true}, flags); err != nil {
		t.Fatal(err)
	}
	if role != "edge" {
		t.Fatalf("explicit flag lost: %q", role)
	}
}

func TestEffectiveStartupConfigEnrollmentControlSync(t *testing.T) {
	cs := &startupControlSyncConfig{Role: strptr("edge")}
	cfg := startupConfig{Enrollment: &startupEnrollmentConfig{ControlSync: cs}}
	if got := effectiveStartupConfig(cfg); got.ControlSync != cs {
		t.Fatal("enrollment.control_sync not promoted")
	}
	root := &startupControlSyncConfig{Role: strptr("primary")}
	cfg.ControlSync = root
	if got := effectiveStartupConfig(cfg); got.ControlSync != root {
		t.Fatal("root control_sync should win")
	}
}
