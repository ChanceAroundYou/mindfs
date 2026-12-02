package app

import (
	"context"
	"strings"
	"testing"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
)

type fakeRoleAdmin struct {
	profiles  []profile.Profile
	activated string
	force     bool
	activate  func(name string, force bool) (api.LocalActivateResult, error)
}

func (f *fakeRoleAdmin) Status(context.Context) (api.LocalStatus, error) {
	return api.LocalStatus{}, nil
}
func (f *fakeRoleAdmin) ListProfiles(context.Context) ([]profile.Profile, error) {
	return f.profiles, nil
}
func (f *fakeRoleAdmin) ValidateProfile(context.Context, string) error { return nil }
func (f *fakeRoleAdmin) ActivateProfile(_ context.Context, name string, force, _ bool) (api.LocalActivateResult, error) {
	f.activated = name
	f.force = force
	if f.activate != nil {
		return f.activate(name, force)
	}
	return api.LocalActivateResult{Name: name, RestartRequested: true}, nil
}
func (f *fakeRoleAdmin) Restart(context.Context, string) (api.LocalRestartResult, error) {
	return api.LocalRestartResult{}, nil
}
func (f *fakeRoleAdmin) AcceptTransfer(context.Context, api.LocalTransferAcceptRequest) (api.LocalTransferAcceptResult, error) {
	return api.LocalTransferAcceptResult{}, nil
}

func switchCmd(role string, force bool) controlsync.Command {
	return controlsync.NewCommand(controlsync.CommandSwitchRole, role, force)
}

// 已有该角色的活动档：不重启、不重复激活，直接把「已经是这个角色」告诉主控。
func TestRemoteRoleAlreadyActive(t *testing.T) {
	admin := &fakeRoleAdmin{profiles: []profile.Profile{{Name: "worker", Role: "worker", Valid: true, Active: true}}}
	res := remoteRoleCommand(admin, switchCmd("worker", false))
	if !res.OK || res.Restarting || admin.activated != "" {
		t.Fatalf("res = %+v activated=%q", res, admin.activated)
	}
}

// 按角色挑档并激活；force 原样传下去（是否允许打断进行中的回合由本地管理面裁决）。
func TestRemoteRoleActivatesMatchingProfile(t *testing.T) {
	admin := &fakeRoleAdmin{profiles: []profile.Profile{
		{Name: "home", Role: "controller", Valid: true, Active: true},
		{Name: "edge", Role: "edge", Valid: true},
		{Name: "broken", Role: "edge", Valid: false},
	}}
	res := remoteRoleCommand(admin, switchCmd("edge", true))
	if !res.OK || !res.Restarting {
		t.Fatalf("res = %+v", res)
	}
	if admin.activated != "edge" || !admin.force {
		t.Fatalf("activated=%q force=%v", admin.activated, admin.force)
	}
}

func TestRemoteRoleNoProfile(t *testing.T) {
	admin := &fakeRoleAdmin{profiles: []profile.Profile{{Name: "worker", Role: "worker", Valid: true, Active: true}}}
	res := remoteRoleCommand(admin, switchCmd("edge", false))
	if res.OK || !strings.Contains(res.Error, "no valid profile") {
		t.Fatalf("res = %+v", res)
	}
}

// controller 不走远程切换：主控交接有绑定额度、generation 与快照，必须用接管流程。
func TestRemoteRoleRejectsController(t *testing.T) {
	admin := &fakeRoleAdmin{}
	res := remoteRoleCommand(admin, switchCmd("controller", true))
	if res.OK || !strings.Contains(res.Error, "takeover") {
		t.Fatalf("res = %+v", res)
	}
	if admin.activated != "" {
		t.Fatalf("不应激活任何档：%q", admin.activated)
	}
}

func TestRemoteRoleManualRestartIsSuccess(t *testing.T) {
	admin := &fakeRoleAdmin{
		profiles: []profile.Profile{{Name: "worker", Role: "worker", Valid: true, Active: true}, {Name: "edge", Role: "edge", Valid: true}},
		activate: func(name string, _ bool) (api.LocalActivateResult, error) {
			return api.LocalActivateResult{Name: name}, api.ErrLocalManualRestart
		},
	}
	res := remoteRoleCommand(admin, switchCmd("edge", false))
	if !res.OK || !res.Manual {
		t.Fatalf("res = %+v", res)
	}
}

func TestRemoteRoleBusyIsError(t *testing.T) {
	admin := &fakeRoleAdmin{
		profiles: []profile.Profile{{Name: "worker", Role: "worker", Valid: true, Active: true}, {Name: "edge", Role: "edge", Valid: true}},
		activate: func(string, bool) (api.LocalActivateResult, error) {
			return api.LocalActivateResult{}, api.ErrLocalBusy
		},
	}
	res := remoteRoleCommand(admin, switchCmd("edge", false))
	if res.OK || !strings.Contains(res.Error, "busy") {
		t.Fatalf("res = %+v", res)
	}
}

func TestRemoteRoleUnsupportedCommand(t *testing.T) {
	res := remoteRoleCommand(&fakeRoleAdmin{}, controlsync.NewCommand("reboot", "", false))
	if res.OK || !strings.Contains(res.Error, "unsupported") {
		t.Fatalf("res = %+v", res)
	}
}
