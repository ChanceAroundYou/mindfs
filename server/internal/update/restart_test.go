package update

import "testing"

func TestDetectRestartPlan(t *testing.T) {
	const (
		systemCgroup = "0::/system.slice/mindfs.service\n"
		userCgroup   = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/mindfs.service\n"
		v1Cgroup     = "1:name=systemd:/system.slice/mindfs.service\n0::/user.slice/user-1000.slice/session-2.scope\n"
		bareCgroup   = "0::/user.slice/user-1000.slice/user@1000.service/app.slice\n"
	)
	tests := []struct {
		name       string
		goos       string
		cgroup     string
		envUnit    string
		userBus    bool
		wantKind   restartKind
		wantUnit   string
		wantManual bool
	}{
		{name: "windows", goos: "windows", wantKind: restartKindWindows},
		{name: "system unit", goos: "linux", cgroup: systemCgroup, userBus: true, wantKind: restartKindSystemdSystem, wantUnit: "mindfs.service", wantManual: true},
		{name: "user unit with bus", goos: "linux", cgroup: userCgroup, userBus: true, wantKind: restartKindSystemdUser, wantUnit: "mindfs.service"},
		{name: "user unit without bus", goos: "linux", cgroup: userCgroup, userBus: false, wantKind: restartKindSystemdUser, wantUnit: "mindfs.service", wantManual: true},
		{name: "v1 cgroup", goos: "linux", cgroup: v1Cgroup, userBus: true, wantKind: restartKindSystemdSystem, wantUnit: "mindfs.service", wantManual: true},
		{name: "bare process", goos: "linux", cgroup: bareCgroup, userBus: true, wantKind: restartKindSpawn},
		{name: "env override no cgroup service", goos: "linux", cgroup: bareCgroup, envUnit: "mindfs@home.service", userBus: true, wantKind: restartKindSystemdUser, wantUnit: "mindfs@home.service"},
		{name: "env override without bus", goos: "linux", cgroup: bareCgroup, envUnit: "mindfs@home.service", userBus: false, wantKind: restartKindSystemdUser, wantUnit: "mindfs@home.service", wantManual: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := detectRestartPlan(tt.goos, tt.cgroup, tt.envUnit, tt.userBus)
			if plan.Kind != tt.wantKind || plan.Unit != tt.wantUnit || plan.RequiresManual != tt.wantManual {
				t.Fatalf("plan = %+v, want kind=%s unit=%q manual=%t", plan, tt.wantKind, tt.wantUnit, tt.wantManual)
			}
		})
	}
}

func TestUnitFromCgroupIgnoresUserSlice(t *testing.T) {
	unit, system := unitFromCgroup("0::/user.slice/user-1000.slice/user@1000.service\n")
	if unit != "" || system {
		t.Fatalf("user@ slice must not be treated as the app unit: unit=%q system=%t", unit, system)
	}
}
