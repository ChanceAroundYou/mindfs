package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
)

func setupLocalAdminStore(t *testing.T) (*profile.Store, profile.Selection) {
	t.Helper()
	root := t.TempDir()
	store := profile.NewStore(root)
	for name, body := range map[string]string{
		"home":   `{"role":"controller"}`,
		"worker": `{"role":"worker"}`,
		"edge":   `{"role":"edge","control_sync":{"enabled":true,"primary_url":"https://control.example.com"}}`,
		"broken": `{"role":"worker","control_sync":{"enabled":true}}`,
	} {
		path := store.ConfigPath(name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Activate("home"); err != nil {
		t.Fatalf("activate home: %v", err)
	}
	sel, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	return store, sel
}

func TestLocalAdminStatusAndList(t *testing.T) {
	store, sel := setupLocalAdminStore(t)
	admin := newLocalAdmin(store.Root, "127.0.0.1:7433", StartOptions{Version: "9.9.9", Profile: sel}, store.Root, nil, func() bool { return true })

	status, err := admin.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Profile.Name != "home" || status.Profile.Source != profile.SourceActive || status.Profile.Explicit {
		t.Fatalf("profile status = %+v", status.Profile)
	}
	if status.Version != "9.9.9" || status.Addr != "127.0.0.1:7433" {
		t.Fatalf("version/addr = %q/%q", status.Version, status.Addr)
	}
	if !status.Busy {
		t.Fatal("busy should reflect HasAnyActiveUse")
	}
	if status.Role != "controller" || status.LegacyRole != "control" {
		t.Fatalf("role = %q legacy = %q", status.Role, status.LegacyRole)
	}

	list, err := admin.ListProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 4 {
		t.Fatalf("profiles = %+v", list)
	}
}

func TestLocalAdminValidateAndActivate(t *testing.T) {
	store, sel := setupLocalAdminStore(t)
	admin := newLocalAdmin(store.Root, "127.0.0.1:7433", StartOptions{Profile: sel}, store.Root, nil, func() bool { return false })

	if err := admin.ValidateProfile(context.Background(), "edge"); err != nil {
		t.Fatalf("edge should be valid while unpaired: %v", err)
	}
	if err := admin.ValidateProfile(context.Background(), "broken"); !errors.Is(err, api.ErrLocalProfileInvalid) {
		t.Fatalf("broken err = %v, want ErrLocalProfileInvalid", err)
	}
	if err := admin.ValidateProfile(context.Background(), "../b"); !errors.Is(err, api.ErrLocalProfileInvalid) {
		t.Fatalf("traversal err = %v, want ErrLocalProfileInvalid", err)
	}

	result, err := admin.ActivateProfile(context.Background(), "worker", false, false)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	if result.Name != "worker" || result.RestartRequested || result.Restarting {
		t.Fatalf("result = %+v", result)
	}
	active, err := store.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if active.Name != "worker" {
		t.Fatalf("active = %q, want worker", active.Name)
	}
}

func TestLocalAdminActivateGuards(t *testing.T) {
	store, sel := setupLocalAdminStore(t)

	busy := newLocalAdmin(store.Root, "127.0.0.1:7433", StartOptions{Profile: sel}, store.Root, nil, func() bool { return true })
	if _, err := busy.ActivateProfile(context.Background(), "worker", false, false); !errors.Is(err, api.ErrLocalBusy) {
		t.Fatalf("busy err = %v, want ErrLocalBusy", err)
	}
	if _, err := busy.ActivateProfile(context.Background(), "worker", true, false); err != nil {
		t.Fatalf("force activate: %v", err)
	}

	explicitSel := sel
	explicitSel.Explicit = true
	explicitSel.Source = profile.SourceExplicit
	explicit := newLocalAdmin(store.Root, "127.0.0.1:7433", StartOptions{Profile: explicitSel}, store.Root, nil, nil)
	if _, err := explicit.ActivateProfile(context.Background(), "home", true, false); !errors.Is(err, api.ErrLocalProfileExplicit) {
		t.Fatalf("explicit err = %v, want ErrLocalProfileExplicit", err)
	}

	if _, err := busy.ActivateProfile(context.Background(), "missing", false, false); !errors.Is(err, api.ErrLocalProfileNotFound) {
		t.Fatalf("missing err = %v, want ErrLocalProfileNotFound", err)
	}
}

func TestLocalAdminStatusControllerURLFromWorkerRelay(t *testing.T) {
	store, sel := setupLocalAdminStore(t)
	opts := StartOptions{
		Profile: sel,
		Relay:   &RelayOptions{Enabled: true, PrimaryURL: "https://home.xiaokubao.space/mindfs"},
	}
	admin := newLocalAdmin(store.Root, "127.0.0.1:7331", opts, store.Root, nil, func() bool { return false })
	status, err := admin.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.ControllerURL != "https://home.xiaokubao.space/mindfs" {
		t.Fatalf("controllerURL = %q, want relay primary fallback", status.ControllerURL)
	}
}
