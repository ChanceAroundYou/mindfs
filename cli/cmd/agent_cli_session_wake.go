package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const sessionWakePath = "/local/api/agent/session-wake"

func sessionWakeCLI(flags sessionCLIFlags, args []string, client *agentCLIClient, stdout, stderr io.Writer) int {
	if client.root != "" || client.node != "" || flags.root != "" || flags.node != "" {
		return sessionUsage(stderr, "session wake 只作用于当前受管会话，不接受 --root 或 --node")
	}
	if len(args) == 0 {
		if flags.after != "" {
			return sessionUsage(stderr, "usage: mindfs session wake --after 10m <prompt...>")
		}
		return sessionWakeGet(client, flags.json, stdout, stderr)
	}
	if flags.after != "" {
		after, err := time.ParseDuration(flags.after)
		if err != nil || after <= 0 {
			return sessionUsage(stderr, "--after 必须是大于 0 的时长，例如 10m")
		}
		prompt := strings.TrimSpace(strings.Join(args, " "))
		if prompt == "" {
			return sessionUsage(stderr, "session wake 需要非空提示")
		}
		var result map[string]any
		code, err := client.Do(context.Background(), http.MethodPost, sessionWakePath, map[string]any{"after": flags.after, "prompt": prompt}, &result)
		if err != nil {
			return agentCLIExitWithError(stderr, err)
		}
		if flags.json || client.wantsJSON {
			printCLIOutput(stdout, false, result, nil)
		} else {
			fmt.Fprintf(stdout, "已预约一次性唤醒 %s（%s）\n", strOf(result["id"]), strOf(result["due_at"]))
		}
		return code
	}
	switch args[0] {
	case "status":
		if len(args) != 1 || flags.after != "" {
			return sessionUsage(stderr, "usage: mindfs session wake status [--json]")
		}
		return sessionWakeGet(client, flags.json, stdout, stderr)
	case "cancel":
		if len(args) > 2 || flags.after != "" {
			return sessionUsage(stderr, "usage: mindfs session wake cancel [id] [--json]")
		}
		id := ""
		if len(args) == 2 {
			id = args[1]
		} else {
			var current map[string]any
			if _, err := client.Do(context.Background(), http.MethodGet, sessionWakePath, nil, &current); err != nil {
				return sessionWakeCancelError(stderr, err)
			}
			id = strOf(current["id"])
			if id == "" {
				fmt.Fprintln(stderr, "当前会话没有待取消的唤醒")
				return exitDenied
			}
		}
		q := url.Values{"id": []string{id}}
		var result map[string]any
		code, err := client.Do(context.Background(), http.MethodDelete, sessionWakePath+"?"+q.Encode(), nil, &result)
		if err != nil {
			return sessionWakeCancelError(stderr, err)
		}
		if flags.json || client.wantsJSON {
			printCLIOutput(stdout, false, result, nil)
		} else if result == nil {
			fmt.Fprintln(stdout, "已取消当前会话的定时唤醒")
		} else {
			fmt.Fprintf(stdout, "已取消唤醒 %s\n", strOf(result["id"]))
		}
		return code
	default:
		return sessionUsage(stderr, "usage: mindfs session wake --after 10m <prompt...>")
	}
}

func sessionWakeCancelError(stderr io.Writer, err error) int {
	var gw *agentGatewayError
	if errors.As(err, &gw) && gw.Status == http.StatusConflict {
		gw.ExitCode = exitDenied
	}
	return agentCLIExitWithError(stderr, err)
}

func sessionWakeGet(client *agentCLIClient, jsonOut bool, stdout, stderr io.Writer) int {
	var result map[string]any
	code, err := client.Do(context.Background(), http.MethodGet, sessionWakePath, nil, &result)
	if err != nil {
		return agentCLIExitWithError(stderr, err)
	}
	if jsonOut || client.wantsJSON {
		printCLIOutput(stdout, false, result, nil)
	} else if result == nil {
		fmt.Fprintln(stdout, "当前会话没有待执行的定时唤醒")
	} else {
		fmt.Fprintf(stdout, "%s %s %s\n", strOf(result["id"]), strOf(result["due_at"]), strOf(result["status"]))
	}
	return code
}
