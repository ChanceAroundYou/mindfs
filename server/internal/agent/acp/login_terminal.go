package acp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"sync"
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
	// CUSTOM(G-TY): agy 是 OAuth 授权码粘贴流程，不是设备码流程，提示行没有 code 值。
	terminalPrompt = regexp.MustCompile(`(?i)paste the authorization code`)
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
	// write 把一行输入写回子进程 stdin/pty；agy 在打印授权链接后会等待用户
	// 粘贴浏览器拿到的授权码。
	write func(string) error
	wait  func() error
	close func()
}

type deviceCodeProgress struct {
	URL  string
	Code string
	// InputRequired 一旦为 true 就不再回退：agy 的提示行只会出现一次，
	// 后续输出（如 token 交换的错误）不应该把输入框收回。
	InputRequired bool
}

func (p *deviceCodeProgress) parse(line string) (changed bool) {
	// 一旦进程开始等授权码，后续输出只可能包含用户输入的终端回显；不再解析，
	// 避免把授权码当成 user code 带进 login_notice。
	if p.InputRequired {
		return false
	}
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
	if !p.InputRequired && terminalPrompt.MatchString(line) {
		p.InputRequired = true
		changed = true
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

var (
	terminalLoginInputMu sync.Mutex
	terminalLoginInput   = map[string]func(string) error{}
)

// SubmitTerminalLoginInput 把用户粘贴的授权码写回指定登录进程的 stdin。
// 只有正在等待输入的进程会被登记；输入内容不写日志、不落盘。
func SubmitTerminalLoginInput(loginID, input string) error {
	loginID = strings.TrimSpace(loginID)
	input = strings.TrimSpace(input)
	if loginID == "" {
		return errors.New("login id is required")
	}
	if input == "" {
		return errors.New("authorization code is required")
	}
	if strings.ContainsAny(input, "\r\n") {
		return errors.New("authorization code must be a single line")
	}
	if len(input) > 8192 {
		return errors.New("authorization code is too long")
	}
	terminalLoginInputMu.Lock()
	write := terminalLoginInput[loginID]
	terminalLoginInputMu.Unlock()
	if write == nil {
		return errors.New("login process is not waiting for input")
	}
	return write(input)
}

func registerTerminalLoginInput(loginID string, write func(string) error) {
	if loginID == "" || write == nil {
		return
	}
	terminalLoginInputMu.Lock()
	terminalLoginInput[loginID] = write
	terminalLoginInputMu.Unlock()
}

func unregisterTerminalLoginInput(loginID string) {
	terminalLoginInputMu.Lock()
	delete(terminalLoginInput, loginID)
	terminalLoginInputMu.Unlock()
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
	registerTerminalLoginInput(loginID, stream.write)
	defer unregisterTerminalLoginInput(loginID)
	status := func(state string, progress deviceCodeProgress, errText string) {
		emit(types.LoginNotice{
			Status:          state,
			LoginID:         loginID,
			VerificationURL: progress.URL,
			UserCode:        progress.Code,
			Error:           errText,
			InputRequired:   progress.InputRequired && state == "running",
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
