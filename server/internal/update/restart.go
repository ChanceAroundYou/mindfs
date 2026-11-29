package update

import (
	"errors"
	"os"
	"runtime"
	"strconv"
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
	// restartKindManual 用在 MINDFS_SYSTEMD_UNIT 已指定、但 cgroup 看不出
	// system.slice / user.slice 的场景：不敢猜，只能请用户人工重启。
	restartKindManual restartKind = "manual"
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
		// cgroup 里的 slice 是唯一可信的 system/user 证据。看不见或读不到时
		// 一律按最保守档处理：绝不把 system 单元当 user 单元去 systemctl --user。
		switch sliceFromCgroup(cgroup) {
		case "system":
			system = true
		case "user":
			system = false
		default:
			return restartPlan{Kind: restartKindManual, Unit: unit, RequiresManual: true}
		}
	}
	if unit == "" {
		return restartPlan{Kind: restartKindSpawn}
	}
	if system {
		return restartPlan{Kind: restartKindSystemdSystem, Unit: unit, RequiresManual: true}
	}
	return restartPlan{Kind: restartKindSystemdUser, Unit: unit, RequiresManual: !userBus}
}

// sliceFromCgroup 只在 cgroup 文本里出现明确的 system.slice / user.slice 时才给
// 结论；两者都出现时按 system 处理（更保守的一侧）。空文件、隐藏 slice、
// name=systemd 路径里没有 slice 段都返回空。
func sliceFromCgroup(cgroup string) string {
	if strings.Contains(cgroup, "system.slice") {
		return "system"
	}
	if strings.Contains(cgroup, "user.slice") {
		return "user"
	}
	return ""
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
	case restartKindSystemdSystem, restartKindManual:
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

// Windows 重启脚本的生成是纯逻辑（不执行 PowerShell），放在平台无关文件里，
// Linux 上也能直接测脚本的等待/二次确认顺序。总等待上限 =
// windowsRestartWaitIterations * windowsRestartPollMilliseconds = 20s。
const (
	windowsRestartWaitIterations = 100
	windowsRestartPollMS         = 200
)

func windowsRestartScript(pid int, exe string, args []string) string {
	quotedArgs := make([]string, 0, len(args))
	for _, arg := range args {
		quotedArgs = append(quotedArgs, psQuoteArg(arg))
	}
	return strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"$pidToWait = " + strconv.Itoa(pid),
		"$exe = " + psQuoteArg(exe),
		"$argList = @(" + strings.Join(quotedArgs, ", ") + ")",
		"$env:MINDFS_INTERNAL_RESTART = '1'",
		"for ($i = 0; $i -lt " + strconv.Itoa(windowsRestartWaitIterations) + "; $i++) {",
		"  if (-not (Get-Process -Id $pidToWait -ErrorAction SilentlyContinue)) { break }",
		"  Start-Sleep -Milliseconds " + strconv.Itoa(windowsRestartPollMS),
		"}",
		// 超时后必须再确认一次：旧进程还在就绝不拉起新的，否则两个实例抢同一端口。
		"if (Get-Process -Id $pidToWait -ErrorAction SilentlyContinue) {",
		"  [Console]::Error.WriteLine('mindfs restart aborted: old PID still running')",
		"  exit 42",
		"}",
		"Start-Process -FilePath $exe -ArgumentList $argList -WindowStyle Hidden",
	}, "; ")
}

// psQuoteArg 用 PowerShell 单引号字面量；内部的单引号翻倍。脚本不回显参数，
// 错误信息里只带 PowerShell 自己的输出，不会把 token 之类的参数写进日志。
func psQuoteArg(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}
