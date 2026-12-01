package acp

import (
	"testing"

	types "mindfs/server/internal/agent/types"

	acp "github.com/coder/acp-go-sdk"
)

func TestDeviceCodeProgressParse(t *testing.T) {
	t.Parallel()

	var progress deviceCodeProgress
	if !progress.parse("Open the following URL in your local browser to authenticate: https://accounts.google.com/o/oauth2/device?user_code=ABCD-EFGH.\r") {
		t.Fatal("first line should change the progress")
	}
	if progress.URL != "https://accounts.google.com/o/oauth2/device?user_code=ABCD-EFGH" {
		t.Fatalf("unexpected URL: %q", progress.URL)
	}
	if progress.Code != "ABCD-EFGH" {
		t.Fatalf("unexpected code from URL: %q", progress.Code)
	}

	var colored deviceCodeProgress
	if !colored.parse("\x1b[32mEnter your code: ZXCV-BNMA\x1b[0m") {
		t.Fatal("colored code line should change the progress")
	}
	if colored.Code != "ZXCV-BNMA" {
		t.Fatalf("unexpected ANSI-stripped code: %q", colored.Code)
	}

	var plain deviceCodeProgress
	if plain.parse("initialized successfully") {
		t.Fatal("ordinary output must not be treated as a device code")
	}
}

func TestDeviceCodeProgressParseDetectsAuthorizationCodePrompt(t *testing.T) {
	t.Parallel()

	var progress deviceCodeProgress
	line := "Then paste the authorization code, or the full URL of the page you land on, and press Enter:"
	if !progress.parse(line) {
		t.Fatal("the authorization prompt must change the progress")
	}
	if !progress.InputRequired {
		t.Fatal("the authorization prompt must request UI input")
	}
	if progress.Code != "" {
		t.Fatalf("the prompt itself must not be parsed as a user code: %q", progress.Code)
	}
}

func TestSubmitTerminalLoginInputRoutesToRegisteredProcess(t *testing.T) {
	got := make(chan string, 1)
	registerTerminalLoginInput("login-test", func(input string) error {
		got <- input
		return nil
	})
	defer unregisterTerminalLoginInput("login-test")

	if err := SubmitTerminalLoginInput(" login-test ", "  code-123  "); err != nil {
		t.Fatalf("submit login input: %v", err)
	}
	select {
	case input := <-got:
		if input != "code-123" {
			t.Fatalf("forwarded input = %q, want trimmed code", input)
		}
	default:
		t.Fatal("input was not forwarded to the registered login process")
	}

	if err := SubmitTerminalLoginInput("login-test", "a\nb"); err == nil {
		t.Fatal("multi-line input must be rejected")
	}
	if err := SubmitTerminalLoginInput("missing", "code"); err == nil {
		t.Fatal("unknown login id must be rejected")
	}
	unregisterTerminalLoginInput("login-test")
	if err := SubmitTerminalLoginInput("login-test", "code"); err == nil {
		t.Fatal("unregistered login id must be rejected")
	}
}

func TestTerminalLoginArgs(t *testing.T) {
	t.Parallel()

	args := terminalLoginArgs([]string{"acp"})
	if len(args) != 2 || args[0] != "acp" || args[1] != "--login" {
		t.Fatalf("unexpected login args: %#v", args)
	}
	again := terminalLoginArgs([]string{"acp", "--login"})
	if len(again) != 2 {
		t.Fatalf("--login must not be duplicated: %#v", again)
	}
}

func TestACPClientCapabilitiesAntigravityTerminalAuth(t *testing.T) {
	t.Parallel()

	if !acpClientCapabilities("antigravity").Auth.Terminal {
		t.Fatal("antigravity must advertise terminal auth")
	}
	if acpClientCapabilities("codex").Auth.Terminal {
		t.Fatal("codex must keep its SDK login path")
	}
}

func TestProcessAuthMethodsReturnsCopy(t *testing.T) {
	t.Parallel()

	p := &Process{authMethods: []acp.AuthMethod{{Terminal: &acp.AuthMethodTerminalInline{Id: "terminal-login"}}}}
	got := p.AuthMethods()
	if len(got) != 1 || got[0].Terminal == nil || got[0].Terminal.Id != "terminal-login" {
		t.Fatalf("unexpected auth methods: %#v", got)
	}
	got[0].Terminal.Id = "mutated"
	if p.authMethods[0].Terminal.Id != "terminal-login" {
		t.Fatal("AuthMethods must not expose the internal slice")
	}
}

func TestFinishTerminalLoginUsesSuccessStatus(t *testing.T) {
	t.Parallel()

	var notices []types.LoginNotice
	status := func(state string, progress deviceCodeProgress, errText string) {
		notices = append(notices, types.LoginNotice{
			Status:          state,
			VerificationURL: progress.URL,
			UserCode:        progress.Code,
			Error:           errText,
		})
	}
	progress := deviceCodeProgress{URL: "https://accounts.google.com/o/oauth2/device?user_code=ABCD-EFGH", Code: "ABCD-EFGH"}
	if err := finishTerminalLogin(nil, progress, status); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(notices) != 1 || notices[0].Status != "success" {
		t.Fatalf("terminal login must finish with the UI's success status: %#v", notices)
	}
	if notices[0].VerificationURL != progress.URL || notices[0].UserCode != progress.Code {
		t.Fatalf("success notice must retain URL/code: %#v", notices[0])
	}
}
