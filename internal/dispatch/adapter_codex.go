package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CodexAdapter runs `codex exec -m <model> --json`. The live catalog probe is
// `codex debug models`; the child's self-report is read from the rollout
// session metadata that codex writes for the thread it just ran.
type CodexAdapter struct{}

func (a *CodexAdapter) Name() string { return "codex" }

func (a *CodexAdapter) Manifest() Manifest { return codexManifest }

func (a *CodexAdapter) Preflight(ctx context.Context, env Env, model string, _ AdapterOptions) (PreflightInfo, error) {
	info := PreflightInfo{DispatchMode: "argv"}
	bin, err := resolveBinary(env, "MINDFS_DISPATCH_CODEX_BIN", "codex")
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "unsupported_on_node", "codex binary not found; install Codex or set MINDFS_DISPATCH_CODEX_BIN", err)
	}
	info.Binary = bin

	version := runProbe(ctx, env, bin, []string{"--version"}, probeTimeout)
	info.CapabilitiesProbe = append(info.CapabilitiesProbe, formatArgv(bin, []string{"--version"}))
	if version.Err != nil || version.ExitCode != 0 {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "codex --version failed", probeError(version))
	}
	info.Version = firstNonEmptyLine(version.Stdout)

	help := runProbe(ctx, env, bin, []string{"exec", "--help"}, probeTimeout)
	info.CapabilitiesProbe = append(info.CapabilitiesProbe, formatArgv(bin, []string{"exec", "--help"}))
	if help.Err != nil || help.ExitCode != 0 {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "codex exec --help failed", probeError(help))
	}
	if !strings.Contains(string(help.Stdout), "-m, --model") {
		return info, newError(ExitPreflightFailed, "preflight_failed", "codex exec --help does not expose -m/--model; refusing to dispatch without an explicit model selector")
	}

	catalog := runProbe(ctx, env, bin, []string{"debug", "models"}, catalogTimeout)
	info.CatalogProbe = formatArgv(bin, []string{"debug", "models"})
	if catalog.Err != nil || catalog.ExitCode != 0 {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "codex debug models failed; cannot confirm the live catalog", probeError(catalog))
	}
	catalogModels, err := parseCodexCatalog(catalog.Stdout)
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "codex debug models returned invalid JSON", err)
	}
	if _, ok := catalogModels[model]; !ok {
		return info, newError(ExitUnsupportedModel, "unsupported_model", "model %q is not in the live codex catalog", model)
	}

	source, ok := codexCredentials(env)
	if !ok {
		return info, newError(ExitPreflightFailed, "preflight_failed", "codex provider credentials not found (checked OPENAI_API_KEY and $CODEX_HOME/auth.json)")
	}
	info.CredentialsSource = source
	return info, nil
}

func (a *CodexAdapter) Dispatch(ctx context.Context, env Env, req DispatchRequest) (DispatchResult, error) {
	result := DispatchResult{Agent: "codex"}
	bin, err := resolveBinary(env, "MINDFS_DISPATCH_CODEX_BIN", "codex")
	if err != nil {
		return result, wrapError(ExitPreflightFailed, "unsupported_on_node", "codex binary disappeared after preflight", err)
	}
	args := []string{"exec", "-m", req.Model, "--json", "--skip-git-repo-check", "--", req.Prompt}
	result.Invocation = formatArgv(bin, []string{"exec", "-m", req.Model, "--json", "--skip-git-repo-check", "--", "<prompt>"})
	run := env.Runner.Run(ctx, RunSpec{Path: bin, Args: args, Dir: req.Options.WorkDir})
	result.ExitCode = run.ExitCode

	parsed := parseCodexStreamJSON(run.Stdout)
	result.ChildSessionID = parsed.threadID
	result.ReplyText = parsed.reply
	if parsed.model != "" {
		result.ChildReportedModel = parsed.model
		result.ChildReportedModelSource = "codex.stream_json.event.model"
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result, newError(ExitDispatchFailed, "dispatch_timeout", "codex dispatch exceeded the timeout")
	}
	if run.Err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "codex dispatch failed to run", run.Err)
	}
	if run.ExitCode != 0 {
		return result, newError(ExitDispatchFailed, "dispatch_failed", "codex exited with code %d", run.ExitCode)
	}

	if result.ChildReportedModel == "" && result.ChildSessionID != "" {
		if model, source := codexRolloutModel(env, result.ChildSessionID); model != "" {
			result.ChildReportedModel = model
			result.ChildReportedModelSource = source
		}
	}
	if result.ChildReportedModel == "" {
		return result, newError(ExitPreflightFailed, "model_unverified", "codex did not record the model it used for thread %s; refusing to report success", result.ChildSessionID)
	}
	return result, nil
}

type codexCatalog struct {
	Models []struct {
		Slug string `json:"slug"`
	} `json:"models"`
}

func parseCodexCatalog(stdout []byte) (map[string]struct{}, error) {
	payload := extractJSONObject(stdout)
	var catalog codexCatalog
	if err := json.Unmarshal(payload, &catalog); err != nil {
		return nil, err
	}
	models := make(map[string]struct{}, len(catalog.Models))
	for _, m := range catalog.Models {
		if slug := strings.TrimSpace(m.Slug); slug != "" {
			models[slug] = struct{}{}
		}
	}
	return models, nil
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id,omitempty"`
	Item     *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item,omitempty"`
	Model string `json:"model,omitempty"`
}

type codexParse struct {
	threadID string
	reply    string
	model    string
}

func parseCodexStreamJSON(stdout []byte) codexParse {
	var parsed codexParse
	for _, line := range strings.Split(string(stdout), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event codexEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if event.ThreadID != "" {
			parsed.threadID = event.ThreadID
		}
		if event.Model != "" {
			parsed.model = event.Model
		}
		if event.Type == "item.completed" && event.Item != nil && event.Item.Type == "agent_message" && event.Item.Text != "" {
			parsed.reply = event.Item.Text
		}
	}
	return parsed
}

// codexRolloutModel reads codex's own session metadata for the thread. The
// provenance model is the model the executable actually used, not an echo of
// the requested value.
func codexRolloutModel(env Env, threadID string) (string, string) {
	home, _ := env.HomeDir()
	root := strings.TrimSpace(env.Getenv("CODEX_HOME"))
	if root == "" && home != "" {
		root = filepath.Join(home, ".codex")
	}
	if root == "" {
		return "", ""
	}
	sessions := filepath.Join(root, "sessions")
	var found string
	_ = filepath.WalkDir(sessions, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".jsonl") && strings.Contains(entry.Name(), threadID) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if found == "" {
		return "", ""
	}
	data, err := os.Open(found)
	if err != nil {
		return "", ""
	}
	defer data.Close()
	var first string
	buf := make([]byte, 64<<10)
	n, _ := data.Read(buf)
	first = string(buf[:n])
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	var meta struct {
		Payload struct {
			Model            string `json:"model"`
			BaseInstructions struct {
				Provenance struct {
					Model string `json:"model"`
				} `json:"provenance"`
			} `json:"base_instructions"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(first), &meta) != nil {
		return "", ""
	}
	if model := strings.TrimSpace(meta.Payload.BaseInstructions.Provenance.Model); model != "" {
		return model, "codex.rollout.session_meta.base_instructions.provenance.model"
	}
	if model := strings.TrimSpace(meta.Payload.Model); model != "" {
		return model, "codex.rollout.session_meta.model"
	}
	return "", ""
}

// extractJSONObject tolerates log lines around the JSON catalog.
func extractJSONObject(b []byte) []byte {
	start := -1
	for i, c := range b {
		if c == '{' {
			start = i
			break
		}
	}
	if start < 0 {
		return b
	}
	end := -1
	for i := len(b) - 1; i >= start; i-- {
		if b[i] == '}' {
			end = i
			break
		}
	}
	if end < start {
		return b
	}
	return b[start : end+1]
}
