package acp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"time"

	types "mindfs/server/internal/agent/types"
)

// CUSTOM(G-TY): agy 的 terminal auth 只把 device code 打到终端里，ACP
// AuthenticateResponse 没有 URL/code 字段；这里把终端输出解析回 login_notice。
const terminalLoginTimeout = 5 * time.Minute

var (
	terminalANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	terminalURL  = regexp.MustCompile(`https?://[^\s\]'"<>]+`)
	terminalCode = regexp.MustCompile(`(?i)(?:user[_\s-]?code|code)\s*[:=]\s*([A-Z0-9][A-Z0-9-]{3,})`)
	looseCode    = regexp.MustCompile(`\b[A-Z0-9]{4,}(?:-[A-Z0-9]{2,})+\b`)
)

type terminalLoginOptions struct {
	AgentName  string
	SessionKey string
	Command    string
	Args       []string
	Env        map[string]string
	Cwd        string
}

type terminalLoginStream struct {
	lines <-chan string
	wait  func() error
	close func()
}

type deviceCodeProgress struct {
	URL  string
	Code string
}

func (p *deviceCodeProgress) parse(line string) (changed bool) {
	line = strings.TrimSpace(strings.ReplaceAll(terminalANSI.ReplaceAllString(line, ""), "\r", ""))
	if line == "" {
		return false
	}
	if p.URL == "" {
		if match := terminalURL.FindString(line); match != "" {
			p.URL = strings.TrimRight(match, ".,;:!?)]}'\"")
			if code := codeFromDeviceURL(p.URL); code != "" && p.Code == "" {
				p.Code = code
			}
			changed = true
		}
	}
	if p.Code == "" {
		if match := terminalCode.FindStringSubmatch(line); len(match) == 2 {
			p.Code = strings.TrimSpace(match[1])
			changed = true
		} else if match := looseCode.FindString(line); match != "" && strings.Contains(strings.ToLower(line), "code") {
			p.Code = match
			changed = true
		}
	}
	return changed
}

func codeFromDeviceURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.Query().Get("user_code"))
}

func terminalLoginArgs(args []string) []string {
	out := append([]string(nil), args...)
	for _, arg := range out {
		if strings.TrimSpace(arg) == "--login" {
			return out
		}
	}
	return append(out, "--login")
}

// loginWithTerminal starts `agy acp --login`, emits URL/code as login notices,
// and returns after the interactive process exits. It never reads credentials
// or writes token files; the child process owns its own login state.
func loginWithTerminal(ctx context.Context, opts terminalLoginOptions, emit func(types.LoginNotice)) error {
	if strings.TrimSpace(opts.Command) == "" {
		return errors.New("antigravity command is empty")
	}
	if emit == nil {
		emit = func(types.LoginNotice) {}
	}
	loginID := fmt.Sprintf("terminal-%s-%d", strings.TrimSpace(opts.AgentName), time.Now().UnixNano())
	waitCtx, cancel := context.WithTimeout(ctx, terminalLoginTimeout)
	defer cancel()
	loginArgs := terminalLoginArgs(opts.Args)
	log.Printf("[agent/acp] terminal_login.begin agent=%s login_id=%s command=%s args=%q", opts.AgentName, loginID, opts.Command, loginArgs)
	stream, err := startTerminalLoginProcess(waitCtx, opts.Command, loginArgs, opts.Env, opts.Cwd)
	if err != nil {
		log.Printf("[agent/acp] terminal_login.start_error agent=%s login_id=%s err=%v", opts.AgentName, loginID, err)
		return err
	}
	defer stream.close()

	progress := deviceCodeProgress{}
	status := func(state string, progress deviceCodeProgress, errText string) {
		emit(types.LoginNotice{
			Status:          state,
			LoginID:         loginID,
			VerificationURL: progress.URL,
			UserCode:        progress.Code,
			Error:           errText,
		})
	}
	finish := func(err error) error {
		result := finishTerminalLogin(err, progress, status)
		if result != nil {
			log.Printf("[agent/acp] terminal_login.finish agent=%s login_id=%s status=error err=%v has_url=%t has_code=%t", opts.AgentName, loginID, result, progress.URL != "", progress.Code != "")
		} else {
			log.Printf("[agent/acp] terminal_login.finish agent=%s login_id=%s status=success has_url=%t has_code=%t", opts.AgentName, loginID, progress.URL != "", progress.Code != "")
		}
		return result
	}

	status("running", progress, "")
	waitCh := make(chan error, 1)
	go func() { waitCh <- stream.wait() }()

	for {
		select {
		case line, ok := <-stream.lines:
			if !ok {
				// Drain wait after the output reader closes; the process may still
				// be finishing its exit status.
				select {
				case err := <-waitCh:
					return finish(err)
				case <-waitCtx.Done():
					return finish(waitCtx.Err())
				}
			}
			if progress.parse(line) {
				log.Printf("[agent/acp] terminal_login.progress agent=%s login_id=%s has_url=%t has_code=%t", opts.AgentName, loginID, progress.URL != "", progress.Code != "")
				status("running", progress, "")
			}
		case err := <-waitCh:
			drainTerminalLines(stream.lines, &progress, status)
			return finish(err)
		case <-waitCtx.Done():
			drainTerminalLines(stream.lines, &progress, status)
			return finish(waitCtx.Err())
		}
	}
}

// drainTerminalLines gives the reader a short window to deliver output already
// buffered when the child exits, so a fast failure cannot hide the URL/code.
func drainTerminalLines(lines <-chan string, progress *deviceCodeProgress, status func(string, deviceCodeProgress, string)) {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return
			}
			if progress.parse(line) {
				status("running", *progress, "")
			}
		case <-timer.C:
			return
		}
	}
}

func finishTerminalLogin(err error, progress deviceCodeProgress, status func(string, deviceCodeProgress, string)) error {
	if err == nil {
		// UI 的 login card 只把 "success" 视为终态（与 Codex LoginEvent 一致）；
		// 写 "done" 会让卡片永远停在登录中。
		status("success", progress, "")
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		status("error", progress, "login timed out or was cancelled")
		return err
	}
	status("error", progress, err.Error())
	return err
}
