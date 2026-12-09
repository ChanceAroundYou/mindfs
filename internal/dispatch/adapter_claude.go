package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ClaudeAdapter runs `claude -p --model <model>` with stream-json output. The
// model is always passed explicitly; the prompt travels on stdin.
type ClaudeAdapter struct{}

func (a *ClaudeAdapter) Name() string { return "claude" }

func (a *ClaudeAdapter) Manifest() Manifest { return claudeManifest }

func (a *ClaudeAdapter) Preflight(ctx context.Context, env Env, _ string, _ AdapterOptions) (PreflightInfo, error) {
	info := PreflightInfo{DispatchMode: "argv"}
	bin, err := resolveBinary(env, "MINDFS_DISPATCH_CLAUDE_BIN", "claude")
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "unsupported_on_node", "claude binary not found; install Claude Code or set MINDFS_DISPATCH_CLAUDE_BIN", err)
	}
	info.Binary = bin

	version := runProbe(ctx, env, bin, []string{"--version"}, probeTimeout)
	info.CapabilitiesProbe = append(info.CapabilitiesProbe, formatArgv(bin, []string{"--version"}))
	if version.Err != nil || version.ExitCode != 0 {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "claude --version failed", probeError(version))
	}
	info.Version = firstNonEmptyLine(version.Stdout)

	help := runProbe(ctx, env, bin, []string{"--help"}, probeTimeout)
	info.CapabilitiesProbe = append(info.CapabilitiesProbe, formatArgv(bin, []string{"--help"}))
	if help.Err != nil || help.ExitCode != 0 {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "claude --help failed", probeError(help))
	}
	helpText := string(help.Stdout)
	if !strings.Contains(helpText, "--model <") || !strings.Contains(helpText, "-p, --print") {
		return info, newError(ExitPreflightFailed, "preflight_failed", "claude --help does not expose both --model and -p/--print; refusing to dispatch without an explicit model selector")
	}
	info.CatalogProbe = "none (claude --help exposes no model catalog command; explicit manifest is the allowlist)"

	source, ok := claudeCredentials(env)
	if !ok {
		return info, newError(ExitPreflightFailed, "preflight_failed", "claude provider credentials not found (checked ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN, ~/.claude/.credentials.json, ~/.claude/settings.json env)")
	}
	info.CredentialsSource = source
	return info, nil
}

func (a *ClaudeAdapter) Dispatch(ctx context.Context, env Env, req DispatchRequest) (DispatchResult, error) {
	result := DispatchResult{Agent: "claude"}
	bin, err := resolveBinary(env, "MINDFS_DISPATCH_CLAUDE_BIN", "claude")
	if err != nil {
		return result, wrapError(ExitPreflightFailed, "unsupported_on_node", "claude binary disappeared after preflight", err)
	}
	args := []string{"-p", "--model", req.Model, "--output-format", "stream-json", "--verbose"}
	result.Invocation = formatArgv(bin, args) + " <stdin>"
	run := env.Runner.Run(ctx, RunSpec{Path: bin, Args: args, Dir: req.Options.WorkDir, Stdin: req.Prompt})
	result.ExitCode = run.ExitCode

	parsed := parseClaudeStreamJSON(run.Stdout)
	result.ChildReportedModel = parsed.apiModel
	result.ChildReportedModelSource = "claude.stream_json.assistant.message.model"
	if result.ChildReportedModel == "" && parsed.resultModel != "" {
		result.ChildReportedModel = parsed.resultModel
		result.ChildReportedModelSource = "claude.stream_json.result.modelUsage"
	}
	result.ChildSessionID = parsed.sessionID
	result.ReplyText = parsed.reply

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result, newError(ExitDispatchFailed, "dispatch_timeout", "claude dispatch exceeded the timeout")
	}
	if run.Err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "claude dispatch failed to run", run.Err)
	}
	if run.ExitCode != 0 || parsed.isError {
		return result, newError(ExitDispatchFailed, "dispatch_failed", "claude exited with code %d", run.ExitCode)
	}
	if result.ChildReportedModel == "" {
		return result, newError(ExitPreflightFailed, "model_unverified", "claude did not report the model it used; refusing to report success")
	}
	return result, nil
}

type claudeEvent struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Message   *struct {
		Model string `json:"model"`
	} `json:"message,omitempty"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage,omitempty"`
	IsError    bool                       `json:"is_error,omitempty"`
	Result     string                     `json:"result,omitempty"`
}

type claudeParse struct {
	apiModel    string
	initModel   string
	sessionID   string
	resultModel string
	reply       string
	isError     bool
}

func parseClaudeStreamJSON(stdout []byte) claudeParse {
	var parsed claudeParse
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event claudeEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if event.SessionID != "" {
			parsed.sessionID = event.SessionID
		}
		switch {
		case event.Type == "system" && event.Subtype == "init":
			if event.Model != "" {
				parsed.initModel = event.Model
			}
		case event.Type == "assistant":
			if event.Message != nil && event.Message.Model != "" {
				parsed.apiModel = event.Message.Model
			}
		case event.Type == "result":
			if len(event.ModelUsage) == 1 {
				for model := range event.ModelUsage {
					parsed.resultModel = model
				}
			}
			if event.Result != "" {
				parsed.reply = event.Result
			}
			if event.IsError {
				parsed.isError = true
			}
		}
	}
	return parsed
}

func probeError(res RunResult) error {
	if res.Err != nil {
		return res.Err
	}
	detail := truncateForError(res.Stderr)
	if detail == "" {
		return fmt.Errorf("exit code %d", res.ExitCode)
	}
	return fmt.Errorf("exit code %d: %s", res.ExitCode, detail)
}
