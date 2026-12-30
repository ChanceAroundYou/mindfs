package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"sync"

	"mindfs/internal/brand"
)

// handleCLICommands 处理纯命令行入口（agent config 同步、安装向导、服务任务、profile）。
// 返回 true 表示命令已被处理，main 直接返回。
func handleCLICommands(args []string) bool {
	if runAGYCompactCommand(args, os.Stdin, os.Stdout, os.Getenv) {
		return true
	}
	if handled, err := runAgentConfigSyncCommand(args); handled {
		if err != nil {
			os.Exit(1)
		}
		return true
	}
	// 安装向导的两个纯命令行入口。必须在 attachParentConsole 之前：GUI 子系统下
	// 这里不该弹控制台，结果走 --out 文件与退出码。
	if handled, err := runNodeNameCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	if handled, err := runInitConfigCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	// 安装向导预填：读本机现有 pairing 状态（是否已配对、主控地址、节点名）。
	if handled, err := runInstallStateCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	// 安装向导的主控验证与身份写入。--verify-primary 只验证不落盘（「验证」按钮），
	// --apply-pairing 写主控地址与节点名（「下一步」）。
	if handled, err := runVerifyPrimaryCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	if handled, err := runApplyPairingCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	if handled, err := runServiceTaskCommand(args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	// profile 管理是纯命令行入口：只读写指针与状态，绝不启动或重启服务。
	if handled, err := runProfileCommand(args, os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return true
	}
	// Meta-Harness CLI（whoami/status/node/root/skill 与后续域）也是纯命令行入口：
	// 未识别的首参落回原路径，<rootid> -task <n> 等存量语义不受影响。
	if handled, err := runAgentCLICommand(args); handled {
		if err != nil {
			var exitErr *agentExitError
			if !errors.As(err, &exitErr) {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(ExitCodeOf(err))
		}
		return true
	}
	return false
}

func printUsage() {
	out := flag.CommandLine.Output()
	fmt.Fprintf(out, "Usage:\n")
	fmt.Fprintf(out, "  mindfs [flags] [root]\n\n")
	fmt.Fprintf(out, "Arguments:\n")
	fmt.Fprintf(out, "  root    Directory to manage. If omitted, %s opens without adding a directory.\n\n", brand.Name())
	fmt.Fprintf(out, "Flags:\n")
	flag.PrintDefaults()
	fmt.Fprintf(out, "\nExamples:\n")
	fmt.Fprintf(out, "  mindfs\n")
	fmt.Fprintf(out, "  mindfs /path/to/project\n")
	fmt.Fprintf(out, "  mindfs --foreground\n")
	fmt.Fprintf(out, "  mindfs --desktop\n")
	fmt.Fprintf(out, "  mindfs --status\n")
	fmt.Fprintf(out, "  mindfs --version\n")
	fmt.Fprintf(out, "  mindfs --update\n")
	fmt.Fprintf(out, "  mindfs --uninstall\n")
	fmt.Fprintf(out, "  mindfs --stop\n")
	fmt.Fprintf(out, "  mindfs -addr :9000 /path/to/project\n")
	fmt.Fprintf(out, "  mindfs -remove /path/to/project\n")
	fmt.Fprintf(out, "  mindfs <rootid> -task 12\n")
	fmt.Fprintf(out, "  mindfs <rootid> -task 12 -next\n")
	fmt.Fprintf(out, "\nAgent CLI (node / session / task / workflow):\n")
	fmt.Fprintf(out, "  mindfs whoami | status | node list | root list\n")
	fmt.Fprintf(out, "  mindfs root add <path>            # returns the root id used below\n")
	fmt.Fprintf(out, "  mindfs task create \"...\" --root <id>\n")
	fmt.Fprintf(out, "  mindfs task create \"...\" --root <id> --workflow-choice specified --workflow-version-id <id>:draft-rN\n")
	fmt.Fprintf(out, "  mindfs workflow list | get <id> | create <id> --file <graph.json>\n")
	fmt.Fprintf(out, "  mindfs workflow replace <id> --file <graph.json> --revision <rN>\n")
	fmt.Fprintf(out, "\nBefore specialized MindFS work run `mindfs skill list` and `mindfs skill show <name>`.\n")
}

// prepareAutoStart 判断本次进程是否由开机自启拉起，并在是的情况下恢复登录环境。
func prepareAutoStart() bool {
	autoStartBoot := autoStartRequested(os.Args[1:])
	if autoStartBoot {
		if err := prepareAutoStartEnvironment(); err != nil {
			log.Printf("[mindfs/autostart] environment restore warning: %v", err)
		}
	}
	return autoStartBoot
}

// redirectBackgroundLogsIfNeeded 让后台实例把日志落盘，和 systemd/launchd 一致。
func redirectBackgroundLogsIfNeeded(internalAutoStart bool, logPath string) {
	// 后台实例没有终端可看（Windows 上连黑框都没有了）。
	if internalAutoStart {
		redirectBackgroundLogs(logPath)
	}
}

// configureAutoStartOnBoot 维护开机自启项：显式 --autostart 或上次已配置时写入，
// 显式关闭时移除。
func configureAutoStartOnBoot(internalAutoStart, daemonMode, internalRestart bool, explicitFlags map[string]bool, autoStart, webPushFlag, tlsFlag *bool, certFlag, keyFlag, agentConfigFlag, notifyScriptFlag, configFlag, addr *string, logPath string) {
	if internalAutoStart || daemonMode || internalRestart {
		return
	}
	autoStartExplicit := explicitFlags["autostart"]
	if *autoStart || (!autoStartExplicit && autoStartConfigured()) {
		autoArgs := autoStartArguments(
			*addr,
			*webPushFlag,
			*tlsFlag,
			*certFlag,
			*keyFlag,
			*agentConfigFlag,
			*notifyScriptFlag,
			*configFlag,
		)
		if _, err := configureAutoStart(logPath, autoArgs); err != nil {
			fmt.Fprintf(os.Stderr, "mindfs autostart warning: %v\n", err)
		}
	} else if autoStartExplicit {
		if err := removeAutoStart(); err != nil {
			fmt.Fprintf(os.Stderr, "mindfs autostart disable warning: %v\n", err)
		}
	}
}

// readyNotifier 只在首次就绪时标记 profile good 并放行启动等待者。
func readyNotifier(boot startupProfile, profileName string, ready chan struct{}, once *sync.Once) func() {
	return func() {
		once.Do(func() {
			if boot.Store != nil {
				if err := boot.Store.MarkGood(profileName); err != nil {
					log.Printf("[profile] mark good %q: %v", profileName, err)
				}
			}
			close(ready)
		})
	}
}
