package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// agentCLICore 是 Meta-Harness 核心子命令的单一落点：whoami / status / node / root / skill。
// 会话、任务、工作流、定时任务与审批域由后续任务在各自文件里注册到同一个分发器。

const agentCLIUsage = `usage:
  mindfs whoami                 打印调用者身份（节点/角色/项目/会话/任务）
  mindfs status                 本机守护进程健康与版本
  mindfs nodes | node list      节点表（在线态与角色）
  mindfs node info <name>       单节点详情
  mindfs roots | root list      项目根登记
  mindfs skill list             列出内嵌 Skill
  mindfs skill show <name>      读取内嵌 Skill 全文`

// agentExitError 让 entry 侧拿到非 1 的稳定退出码（10/11/12/13）；
// 错误文本在命令层已经打到 stderr，这里只承载退出码。
type agentExitError struct {
	code int
}

func (e *agentExitError) Error() string {
	return fmt.Sprintf("exit code %d", e.code)
}

// runAgentCLICommand 把 Meta-Harness CLI 接进 handleCLICommands 的既有约定：
// 返回 (handled bool, err error)。handled=false 表示这不是 CLI 域，
// 调用方必须落回存量分发链；err 非空时 entry 用 ExitCodeOf 取退出码。
func runAgentCLICommand(args []string) (bool, error) {
	return runAgentCLICommandWithStreams(args, os.Stdout, os.Stderr, "", "", "", agentCLIIsTTY())
}

// agentCLIDispatch 是核心域的唯一入口（可测）：解析全局标志、组装客户端、分发子命令。
func agentCLIDispatch(args []string, stdout, stderr io.Writer, addrOverride, localToken, callerToken string, tty bool) (int, error) {
	verb, rest, handled := splitAgentCLIVerb(args)
	if !handled {
		return exitOK, nil
	}
	// 全局标志：--json 让所有核心命令打紧凑 JSON；非 TTY 也默认 JSON。
	agentCLIWantsJSON = !tty
	for _, arg := range rest {
		if arg == "--json" {
			agentCLIWantsJSON = true
		}
	}

	client, err := newAgentCLIClientForTest(addrOverride, localToken, callerToken, tty)
	if err != nil {
		return exitRuntime, err
	}

	switch verb {
	case "whoami":
		return agentCLIWhoami(client, stdout, stderr), nil
	case "status":
		return agentCLIStatus(client, stdout, stderr), nil
	case "nodes", "node":
		return agentCLINodes(verb, rest, client, stdout, stderr), nil
	case "roots", "root":
		return agentCLIRoots(verb, rest, client, stdout, stderr), nil
	case "skill":
		return agentCLISkill(rest, stdout, stderr), nil
	default:
		return exitUsage, fmt.Errorf("unknown mindfs command %q\n%s", verb, agentCLIUsage)
	}
}

// runAgentCLICommandWithStreams 是 runAgentCLICommand 的可测壳：
// 注入 stdout/stderr/地址/令牌/tty，并把治理退出码包成 *agentExitError。
func runAgentCLICommandWithStreams(args []string, stdout, stderr io.Writer, addrOverride, localToken, callerToken string, tty bool) (bool, error) {
	if _, _, handled := splitAgentCLIVerb(args); !handled {
		return false, nil
	}
	code, err := agentCLIDispatch(args, stdout, stderr, addrOverride, localToken, callerToken, tty)
	if err != nil {
		return true, err
	}
	if code == exitOK {
		return true, nil
	}
	return true, &agentExitError{code: code}
}

// ExitCodeOf 给 entry 用：从 error 里取稳定退出码，取不到就是 1。
func ExitCodeOf(err error) int {
	var exitErr *agentExitError
	if err == nil {
		return exitOK
	}
	if errors.As(err, &exitErr) {
		return exitErr.code
	}
	return exitRuntime
}
