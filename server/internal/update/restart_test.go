package update

import (
	"strings"
	"testing"
)

func TestDetectRestartPlan(t *testing.T) {
	const (
		systemCgroup = "0::/system.slice/mindfs.service\n"
		userCgroup   = "0::/user.slice/user-1000.slice/user@1000.service/app.slice/mindfs.service\n"
		v1Cgroup     = "1:name=systemd:/system.slice/mindfs.service\n0::/user.slice/user-1000.slice/session-2.scope\n"
		bareCgroup   = "0::/user.slice/user-1000.slice/user@1000.service/app.slice\n"
		hiddenCgroup = "0::/init.scope\n"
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
		{name: "env override with empty cgroup", goos: "linux", cgroup: "", envUnit: "mindfs.service", userBus: true, wantKind: restartKindManual, wantUnit: "mindfs.service", wantManual: true},
		{name: "env override with hidden slice", goos: "linux", cgroup: hiddenCgroup, envUnit: "mindfs.service", userBus: true, wantKind: restartKindManual, wantUnit: "mindfs.service", wantManual: true},
		{name: "env override with user slice", goos: "linux", cgroup: userCgroup, envUnit: "custom.service", userBus: true, wantKind: restartKindSystemdUser, wantUnit: "custom.service"},
		{name: "env override with system slice", goos: "linux", cgroup: systemCgroup, envUnit: "custom.service", userBus: true, wantKind: restartKindSystemdSystem, wantUnit: "custom.service", wantManual: true},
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

// Windows 重启脚本：等待上限 20s，超时后必须二次确认旧 PID 才能 Start-Process；
// 脚本生成是纯函数，Linux 上直接核对文本，不真的跑 PowerShell。
func TestWindowsRestartScriptWaitsThenConfirmsPID(t *testing.T) {
	script := windowsRestartScript(4321, `C:\Program Files\MindFS\mindfs.exe`, []string{"--addr", "127.0.0.1:7331", "it's"})
	for _, want := range []string{
		"$pidToWait = 4321",
		"$i -lt 100",
		"Start-Sleep -Milliseconds 200",
		"if (Get-Process -Id $pidToWait -ErrorAction SilentlyContinue) {",
		"exit 42",
		"Start-Process -FilePath $exe -ArgumentList $argList",
		"'it''s'",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q:\n%s", want, script)
		}
	}
	guard := strings.Index(script, "exit 42")
	spawn := strings.Index(script, "Start-Process -FilePath")
	if guard < 0 || spawn < 0 || guard >= spawn {
		t.Fatalf("Start-Process must come after the second PID check:\n%s", script)
	}
	if windowsRestartWaitIterations*windowsRestartPollMS != 20000 {
		t.Fatalf("wait budget = %dms, want 20000ms", windowsRestartWaitIterations*windowsRestartPollMS)
	}
	// 参数只作为 @() 数组交给 Start-Process，脚本不回显它们。
	if strings.Contains(script, "Write-Host") || strings.Contains(script, "Write-Output") {
		t.Fatalf("restart script must not echo arguments:\n%s", script)
	}
}
