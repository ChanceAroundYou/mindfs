package update

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"time"
)

// ErrManualRestartRequired 表示当前进程由系统级单元托管，或没有可用的 user bus：
// MindFS 绝不 sudo、也不代用户重启系统服务，只把「需要人工重启」如实返回。
var ErrManualRestartRequired = errors.New("mindfs: 需要人工重启（系统级服务或无 user bus）")

type restartKind string

const (
	restartKindSpawn         restartKind = "spawn"
	restartKindSystemdUser   restartKind = "systemd-user"
	restartKindSystemdSystem restartKind = "systemd-system"
	restartKindWindows       restartKind = "windows"
)

type restartPlan struct {
	Kind           restartKind
	Unit           string
	RequiresManual bool
}

// DetectRestartPlan 是纯检测：注入 goos / cgroup 文本 / MINDFS_SYSTEMD_UNIT /
// user bus 可用性，测试不 spawn 任何进程。
func detectRestartPlan(goos, cgroup, envUnit string, userBus bool) restartPlan {
	if goos == "windows" {
		return restartPlan{Kind: restartKindWindows}
	}
	unit, system := unitFromCgroup(cgroup)
	if strings.TrimSpace(envUnit) != "" {
		unit = strings.TrimSpace(envUnit)
		system = strings.Contains(cgroup, "system.slice")
	}
	if unit == "" {
		return restartPlan{Kind: restartKindSpawn}
	}
	if system {
		return restartPlan{Kind: restartKindSystemdSystem, Unit: unit, RequiresManual: true}
	}
	return restartPlan{Kind: restartKindSystemdUser, Unit: unit, RequiresManual: !userBus}
}

// unitFromCgroup 从 /proc/self/cgroup 文本里取应用单元的 *.service，并判断是否系统级。
// 跳过 user@/session- 这类 slice 级单元；取路径里最后一个普通 service。
func unitFromCgroup(cgroup string) (unit string, system bool) {
	for _, line := range strings.Split(cgroup, "\n") {
		path := strings.TrimSpace(line)
		parts := strings.SplitN(path, ":", 3)
		if len(parts) == 3 {
			path = parts[2]
		}
		segs := strings.Split(path, "/")
		for i := len(segs) - 1; i >= 0; i-- {
			seg := segs[i]
			if !strings.HasSuffix(seg, ".service") {
				continue
			}
			if strings.HasPrefix(seg, "user@") || strings.HasPrefix(seg, "session-") {
				continue
			}
			return seg, strings.Contains(path, "system.slice")
		}
	}
	return "", false
}

func readSelfCgroup() string {
	payload, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	return string(payload)
}

// systemdUserBusAvailable 只看本机 user bus 是否存在；没有 bus 时 systemctl --user
// 会失败，提前返回人工重启错误比留一段 systemd 报错更清楚。
func systemdUserBusAvailable() bool {
	if dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); dir != "" {
		if _, err := os.Stat(dir + "/bus"); err == nil {
			return true
		}
	}
	addr := strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	return strings.Contains(addr, "unix:path=")
}

// RestartPlan 供本地 API 展示：返回策略名与是否需要人工重启，不执行任何动作。
func (s *Service) RestartPlan() (strategy string, requiresManual bool) {
	plan := detectRestartPlan(runtime.GOOS, readSelfCgroup(), os.Getenv("MINDFS_SYSTEMD_UNIT"), systemdUserBusAvailable())
	return string(plan.Kind), plan.RequiresManual
}

// RestartSelf 用当前二进制与参数重启自己。
//
//   - systemd user unit：systemctl --user restart --no-block，不主动 exit；
//   - systemd system unit：返回 ErrManualRestartRequired，绝不 sudo；
//   - Windows：PowerShell 等本 PID 退出后以相同 exe+args 启动；
//   - 裸跑 Unix：setsid 起一个 sleep 1 的替身，本进程约 300ms 后退出。
func (s *Service) RestartSelf() (string, error) {
	if strings.TrimSpace(s.executable) == "" {
		return "", errors.New("current executable path unavailable")
	}
	plan := detectRestartPlan(runtime.GOOS, readSelfCgroup(), os.Getenv("MINDFS_SYSTEMD_UNIT"), systemdUserBusAvailable())
	strategy := string(plan.Kind)
	switch plan.Kind {
	case restartKindSystemdSystem:
		return strategy, ErrManualRestartRequired
	case restartKindSystemdUser:
		if plan.RequiresManual {
			return strategy, ErrManualRestartRequired
		}
		if err := restartSystemdUserUnit(plan.Unit); err != nil {
			return strategy, err
		}
		return strategy, nil
	case restartKindWindows:
		if err := startWindowsSelfRestart(os.Getpid(), s.executable, s.args); err != nil {
			return strategy, err
		}
		s.scheduleExit(500 * time.Millisecond)
		return strategy, nil
	default:
		if err := startReplacementProcess(os.Getpid(), s.executable, s.args, nil, nil, "", "", "", ""); err != nil {
			return strategy, err
		}
		s.scheduleExit(300 * time.Millisecond)
		return strategy, nil
	}
}

func (s *Service) scheduleExit(after time.Duration) {
	go func() {
		time.Sleep(after)
		s.exit(0)
	}()
}
