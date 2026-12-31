package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"mindfs/internal/agentskills"
)

// agentCLIVerbs 是 Meta-Harness CLI 的动词单一来源：splitAgentCLIVerb 用它判定
// 命中，surface_inventory 门禁用它派生「当前 CLI 面」。加 verb 必须同步 golden。
var agentCLIVerbs = []string{
	"whoami", "status", "skill", "mcp", "node", "nodes",
	"root", "roots", "session", "task", "project", "workflow", "schedule", "dispatch",
}

// agentCLICore 是 Meta-Harness 核心子命令的单一落点：whoami / status / node / root / skill。
// 会话、任务、工作流、定时任务与审批域由后续任务在各自文件里注册到同一个分发器。

const agentCLIUsage = `usage:
  mindfs whoami                    打印调用者身份（节点/角色/项目/会话/任务）
  mindfs status                    本机守护进程健康与版本
  mindfs nodes | node list         节点表（在线态与角色）
  mindfs node info <name>          单节点详情
  mindfs node register <name> --role worker --relay-url <url>
  mindfs node issue-token <name> --out <path> [--ttl-hours 720]
  mindfs node online <name>        检查 relay 隧道
  mindfs roots | root list         项目根登记
  mindfs root add <path>           登记项目根
  mindfs root remove <path>        移除项目根
  mindfs skill list                列出内嵌 Skill
  mindfs skill show <name>         读取内嵌 Skill 全文
  mindfs session <sub> ...         会话发现/互聊/维护/当前会话定时唤醒（session --help 看子命令）
  mindfs project <sub> ...         本机项目状态、Router 选型与新任务接管
  mindfs task <sub> ...            任务查询/留言/推进/escalate（task --help 看子命令）
  mindfs workflow <sub> ...        工作流查询/patch/发布（workflow --help 看子命令）
  mindfs schedule <sub> ...        定时任务增删改查/立即运行（schedule --help 看子命令）
  mindfs mcp                       stdio MCP server：暴露看板任务、workflow 与 dispatch 工具
  mindfs skill sync --dir <path>   同步内嵌 Skill 到指定发现目录
  mindfs dispatch [--node <name>] <agent> <model> <prompt>  带显式模型的一次性校验分发（agent：claude / codex；默认本节点）`

// runAgentCLICommand 把 Meta-Harness CLI 接进 handleCLICommands 的既有约定：
// 返回 (handled bool, err error)。handled=false 表示这不是 CLI 域，
// 调用方必须落回存量分发链；err 非空时 entry 用 ExitCodeOf 取退出码。
func runAgentCLICommand(args []string) (bool, error) {
	return runAgentCLICommandWithStreams(args, os.Stdout, os.Stderr, "", "", "", agentCLIIsTTY())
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

// splitAgentCLIVerb 判断参数流是否命中 Meta-Harness CLI 域命令。
// 支持在子命令前传双短横全局标志（例如 `mindfs --caller-token <tok> whoami`），
// 但单短横旧标志（-addr / -status / <rootid> -task <n>）与未知首参一律 handled=false。
func splitAgentCLIVerb(args []string) (verb string, rest []string, handled bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	i := 0
	for i < len(args) {
		next, ok := consumeLeadingGlobalFlag(args, i)
		if !ok {
			break
		}
		i = next
	}
	if i >= len(args) {
		return "", nil, false
	}
	if !slices.Contains(agentCLIVerbs, args[i]) {
		return "", nil, false
	}
	rest = make([]string, 0, len(args)-1)
	rest = append(rest, args[:i]...)
	rest = append(rest, args[i+1:]...)
	return args[i], rest, true
}

func consumeLeadingGlobalFlag(args []string, i int) (int, bool) {
	arg := args[i]
	switch arg {
	case "--json", "--json=true", "--json=false":
		return i + 1, true
	case "--confirm":
		return i + 1, true
	case "--node", "--root", "--user", "--operator-stdin", "--caller-token", "--addr", "--request-id", "--reason":
		if i+1 < len(args) {
			return i + 2, true
		}
		return i, false
	}
	for _, prefix := range []string{"--node=", "--root=", "--user=", "--operator-stdin=", "--caller-token=", "--addr=", "--request-id=", "--reason="} {
		if strings.HasPrefix(arg, prefix) {
			return i + 1, true
		}
	}
	return i, false
}

func extractAgentCLIGlobals(args []string) (agentCLIGlobals, []string, error) {
	var operatorFlags, callerFlags int
	record := func(g *agentCLIGlobals, key, val string) {
		switch key {
		case "--operator-stdin":
			operatorFlags++
		case "--caller-token":
			callerFlags++
		}
		setAgentCLIGlobal(g, key, val)
	}
	var g agentCLIGlobals
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		switch arg {
		case "--json":
			g.jsonSet, g.jsonVal = true, true
		case "--json=true":
			g.jsonSet, g.jsonVal = true, true
		case "--json=false":
			g.jsonSet, g.jsonVal = true, false
		case "--confirm":
			g.confirm = true
		case "--node", "--root", "--user", "--operator-stdin", "--caller-token", "--addr", "--request-id", "--reason":
			if i+1 >= len(args) {
				return g, nil, &agentUsageError{err: fmt.Errorf("flag %s requires a value", arg)}
			}
			i++
			record(&g, arg, args[i])
		default:
			if key, val, ok := splitLongFlagKV(arg); ok {
				record(&g, key, val)
			} else {
				rest = append(rest, arg)
			}
		}
	}
	if operatorFlags > 0 && (operatorFlags != 1 || callerFlags > 0 || strings.TrimSpace(g.operator) == "") {
		return g, nil, &agentUsageError{err: errors.New("--operator-stdin requires one nonempty username and cannot be combined with --caller-token")}
	}
	return g, rest, nil
}

func agentCLIDispatch(args []string, stdout, stderr io.Writer, addrOverride, localToken, callerToken string, tty bool) (int, error) {
	verb, rawRest, handled := splitAgentCLIVerb(args)
	if !handled {
		return exitOK, nil
	}
	globals, rest, err := extractAgentCLIGlobals(rawRest)
	if err != nil {
		return agentCLIExitWithError(stderr, err), nil
	}
	// dispatch.Parse may read a prompt from stdin. Never give it the password pipe.
	if verb == "dispatch" {
		if globals.operator != "" {
			return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("dispatch cannot use --operator-stdin")}), nil
		}
		return agentCLIRunDispatch(globals, rest, addrOverride, localToken, callerToken, tty, stdout, stderr), nil
	}
	client, err := newAgentCLIClient(addrOverride, localToken, callerToken, tty, globals)
	if err != nil {
		return agentCLIExitWithError(stderr, err), nil
	}
	if globals.operator != "" {
		if err := client.readOperator(globals.operator, os.Stdin); err != nil {
			return agentCLIExitWithError(stderr, err), nil
		}
	}
	switch verb {
	case "whoami":
		return agentCLIWhoami(client, stdout, stderr), nil
	case "status":
		return agentCLIStatus(client, stdout, stderr), nil
	case "nodes", "node":
		if verb == "node" && len(rest) > 0 && (rest[0] == "set-url" || rest[0] == "register" || rest[0] == "issue-token" || rest[0] == "online" || rest[0] == "bootstrap") {
			return agentCLINodeAdmin(rest, client, stdout, stderr), nil
		}
		return agentCLINodes(verb, rest, client, stdout, stderr), nil
	case "roots", "root":
		return agentCLIRoots(verb, rest, client, stdout, stderr), nil
	case "skill":
		return agentCLISkill(rest, client.wantsJSON, stdout, stderr), nil
	case "session":
		return agentCLISession(rest, client, stdout, stderr), nil
	case "project":
		return agentCLIProject(rest, client, stdout, stderr), nil
	case "task":
		return agentCLITask(rest, client, stdout, stderr), nil
	case "workflow":
		return agentCLIWorkflow(rest, client, stdout, stderr), nil
	case "schedule":
		return agentCLISchedule(rest, client, stdout, stderr), nil
	case "mcp":
		return agentCLIMCP(client), nil
	default:
		return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown mindfs command %q\n%s", verb, agentCLIUsage)}), nil
	}
}

func agentCLIWhoami(client *agentCLIClient, stdout, stderr io.Writer) int {
	if client.directAddr {
		return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("whoami requires local daemon gateway (do not pass --addr)")})
	}
	var identity map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, "/local/api/agent/whoami", nil, &identity)
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	printCLIOutput(stdout, !client.wantsJSON, identity, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "node:    %s\nrole:    %s\nroot_id: %s\nsession: %s\ntask_id: %s\nuser:    %s\n",
			strOf(identity["node_name"]), strOf(identity["role"]), strOf(identity["root_id"]),
			strOf(identity["session_key"]), strOf(identity["task_id"]), strOf(identity["user_id"]))
		return err
	})
	return exit
}

func agentCLIStatus(client *agentCLIClient, stdout, stderr io.Writer) int {
	path := "/local/api/agent/status"
	if client.directAddr {
		path = "/health"
	}
	var status map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, path, nil, &status)
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	printCLIOutput(stdout, !client.wantsJSON, status, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "role:    %s\nversion: %s\naddr:    %s\ncontroller: %s\n",
			strOf(status["role"]), strOf(status["version"]), strOf(status["addr"]), strOf(status["controller_url"]))
		return err
	})
	return exit
}

func agentCLINodes(verb string, rest []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	targetName := ""
	if verb == "node" && len(rest) > 0 {
		switch rest[0] {
		case "help", "--help", "-h":
			fmt.Fprint(stdout, "usage: mindfs node list | info <name>\n"+nodeAdminUsage)
			return exitOK
		case "list":
			if len(rest) > 1 {
				return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs node list")})
			}
		case "info":
			if len(rest) != 2 || strings.TrimSpace(rest[1]) == "" {
				return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs node info <name>")})
			}
			targetName = strings.TrimSpace(rest[1])
		default:
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown node subcommand %q (want list|info <name>)", rest[0])})
		}
	} else if verb == "nodes" && len(rest) > 0 {
		return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs nodes")})
	}
	path := "/local/api/agent/nodes"
	if client.directAddr {
		path = "/api/nodes"
	}
	var nodes []map[string]any
	exit, err := client.Do(context.Background(), http.MethodGet, path, nil, &nodes)
	if err != nil {
		return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
	}
	if targetName != "" {
		filtered := make([]map[string]any, 0, 1)
		for _, node := range nodes {
			if strOf(node["name"]) == targetName || strOf(node["id"]) == targetName {
				filtered = append(filtered, node)
			}
		}
		nodes = filtered
	}
	printCLIOutput(stdout, !client.wantsJSON, nodes, func(w io.Writer) error {
		if len(nodes) == 0 {
			_, err := fmt.Fprintln(w, "no nodes")
			return err
		}
		if _, err := fmt.Fprintln(w, "NAME\tROLE\tREMOTE\tURL"); err != nil {
			return err
		}
		for _, node := range nodes {
			remote := ""
			if strOf(node["remote"]) == "true" || node["remote"] == true {
				remote = "yes"
			}
			u := strOf(node["url"])
			if u == "" {
				u = strOf(node["relayUrl"])
			}
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
				strOf(node["name"]), strOf(node["role"]), remote, u); err != nil {
				return err
			}
		}
		return nil
	})
	return exit
}

const agentCLIRootUsage = `usage:
  mindfs root list
  mindfs root add <path>
  mindfs root remove <path>

<path> 是目录路径，不是 id；add 返回的 id 才是 task create --root 要用的值。`

func agentCLIRoots(verb string, rest []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	sub := "list"
	if len(rest) > 0 {
		switch rest[0] {
		case "-h", "--help", "help":
			_, _ = fmt.Fprint(stdout, agentCLIRootUsage)
			return exitOK
		}
		sub = rest[0]
	}
	path := "/local/api/agent/roots"
	if client.node != "" {
		path += "?node=" + url.QueryEscape(client.node)
	}
	switch sub {
	case "list":
		if (verb == "roots" && len(rest) > 1) || (verb == "root" && len(rest) > 1) {
			return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs root list")})
		}
		var roots []map[string]any
		exit, err := client.Do(context.Background(), http.MethodGet, path, nil, &roots)
		if err != nil {
			return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
		}
		printCLIOutput(stdout, !client.wantsJSON, roots, func(w io.Writer) error {
			if len(roots) == 0 {
				_, err := fmt.Fprintln(w, "no roots")
				return err
			}
			if _, err := fmt.Fprintln(w, "ID\tNAME\tPATH"); err != nil {
				return err
			}
			for _, root := range roots {
				name := strOf(root["name"])
				if name == "" {
					name = strOf(root["display_name"])
				}
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n",
					strOf(root["id"]), name, strOf(root["root_path"])); err != nil {
					return err
				}
			}
			return nil
		})
		return exit
	case "add", "remove":
		if client.directAddr {
			return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("write operations cannot use --addr direct fallback")})
		}
		if len(rest) != 2 || strings.TrimSpace(rest[1]) == "" {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("usage: mindfs root %s <path>", sub)})
		}
		if strings.HasPrefix(strings.TrimSpace(rest[1]), "-") {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("root %s expects a directory path, got %q\n%s", sub, rest[1], agentCLIRootUsage)})
		}
		method := http.MethodPost
		if sub == "remove" {
			method = http.MethodDelete
		}
		var out map[string]any
		exit, err := client.Do(context.Background(), method, path, map[string]string{"root": strings.TrimSpace(rest[1])}, &out)
		if err != nil {
			return agentCLIExitWithError(stderr, wrapCallerTokenHint(err))
		}
		printCLIOutput(stdout, !client.wantsJSON, out, func(w io.Writer) error {
			_, err := fmt.Fprintf(w, "%s\t%s\n", strOf(out["id"]), strOf(out["root_path"]))
			return err
		})
		return exit
	default:
		return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown root subcommand %q (want list|add|remove)", sub)})
	}
}

func agentCLISkill(rest []string, wantsJSON bool, stdout, stderr io.Writer) int {
	if len(rest) == 0 {
		return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs skill list|show <name>|sync --dir <path>")})
	}
	switch rest[0] {
	case "list":
		skills := agentskills.List()
		printCLIOutput(stdout, !wantsJSON, skills, func(w io.Writer) error {
			if len(skills) == 0 {
				_, err := fmt.Fprintln(w, "no skills")
				return err
			}
			for _, skill := range skills {
				if _, err := fmt.Fprintf(w, "%s\t%s\n", skill.Name, skill.Description); err != nil {
					return err
				}
			}
			return nil
		})
		return exitOK
	case "show":
		if len(rest) < 2 || strings.TrimSpace(rest[1]) == "" {
			return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs skill show <name>")})
		}
		body, err := agentskills.Get(rest[1])
		if err != nil {
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("%w (try `mindfs skill list`)", err)})
		}
		_, _ = io.WriteString(stdout, body)
		return exitOK
	case "sync":
		return agentCLISkillSync(rest[1:], wantsJSON, stdout, stderr)
	default:
		return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown skill subcommand %q (want list|show|sync)", rest[0])})
	}
}

func agentCLISkillSync(args []string, wantsJSON bool, stdout, stderr io.Writer) int {
	var targets []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--dir":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs skill sync --dir <path>")})
			}
			i++
			targets = append(targets, strings.TrimSpace(args[i]))
		case strings.HasPrefix(args[i], "--dir="):
			val := strings.TrimSpace(strings.TrimPrefix(args[i], "--dir="))
			if val == "" {
				return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs skill sync --dir <path>")})
			}
			targets = append(targets, val)
		default:
			return agentCLIExitWithError(stderr, &agentUsageError{err: fmt.Errorf("unknown skill sync argument %q (want --dir <path>)", args[i])})
		}
	}
	if len(targets) == 0 {
		return agentCLIExitWithError(stderr, &agentUsageError{err: errors.New("usage: mindfs skill sync --dir <path> [--dir <path>...]")})
	}
	tmpDir, err := os.MkdirTemp("", "mindfs-skill-sync-*")
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	defer os.RemoveAll(tmpDir)
	src, err := agentskills.MaterializeTo(tmpDir, "sync")
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	written, err := agentskills.SyncToHarnessDirs(src, targets)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	printCLIOutput(stdout, !wantsJSON, map[string]any{"synced": written}, func(w io.Writer) error {
		for _, dir := range written {
			if _, err := fmt.Fprintln(w, dir); err != nil {
				return err
			}
		}
		return nil
	})
	return exitOK
}
