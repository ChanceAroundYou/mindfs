package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Usage is printed for every argument-count or flag error. It is also the
// authoritative contract for the three-argument entry.
const Usage = `Usage: mindfs dispatch <harness> <model> <prompt>

  harness   claude | codex | mindfs
  model     explicit model from the harness manifest (never a default)
  prompt    prompt text, or "-" to read stdin

Flags:
  --receipt <path>   write the same JSON receipt to a file
  --timeout <dur>    dispatch timeout (default 10m)

Exit codes:
  0 ok
  1 dispatch failed
  2 usage / wrong number of positional arguments
  3 unknown harness
  4 unsupported or unavailable model
  5 preflight probe failed
  6 harness ignored the explicit model selector`

// Options is the complete input for Run.
type Options struct {
	Args     []string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Adapter  AdapterOptions
	Registry map[string]Adapter // harness -> TurnAdapter; required
}

// Run parses, validates and dispatches. It returns the process exit code.
// Usage errors print Usage; every invocation that reaches Execute prints a
// JSON receipt to stdout (and --receipt, when requested).
func Run(ctx context.Context, opts Options) int {
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	inv, err := Parse(opts.Args, opts.Stdin)
	if err != nil {
		fmt.Fprintln(opts.Stderr, "dispatch:", err.Error())
		fmt.Fprintln(opts.Stderr)
		fmt.Fprintln(opts.Stderr, Usage)
		return ExitUsage
	}
	adapterOpts := opts.Adapter
	if adapterOpts.WorkDir == "" {
		adapterOpts.WorkDir, _ = os.Getwd()
	}
	receipt, execErr := Execute(ctx, inv, adapterOpts, opts.Registry)
	if receipt != nil {
		payload, marshalErr := json.MarshalIndent(receipt, "", "  ")
		if marshalErr != nil {
			fmt.Fprintln(opts.Stderr, "dispatch: marshal receipt:", marshalErr)
			return ExitDispatchFailed
		}
		fmt.Fprintln(opts.Stdout, string(payload))
		if inv.ReceiptPath != "" {
			if err := writeReceipt(inv.ReceiptPath, payload); err != nil {
				fmt.Fprintln(opts.Stderr, "dispatch: write receipt:", err)
				return ExitDispatchFailed
			}
		}
	}
	if execErr != nil {
		fmt.Fprintln(opts.Stderr, "dispatch error:", execErr.Error())
		return CodeOf(execErr)
	}
	return ExitOK
}

// Parse enforces exactly three positional arguments before reading stdin. The
// prompt "-" reads stdin only after the argument count is valid.
func Parse(args []string, stdin io.Reader) (Invocation, error) {
	inv := Invocation{Timeout: DefaultTimeout}
	var positional []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !flagsDone && arg == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone {
			switch {
			case arg == "--receipt":
				i++
				if i >= len(args) {
					return inv, usageError("--receipt requires a path")
				}
				inv.ReceiptPath = strings.TrimSpace(args[i])
				continue
			case strings.HasPrefix(arg, "--receipt="):
				inv.ReceiptPath = strings.TrimSpace(strings.TrimPrefix(arg, "--receipt="))
				continue
			case arg == "--timeout":
				i++
				if i >= len(args) {
					return inv, usageError("--timeout requires a duration")
				}
				timeout, err := parseTimeout(args[i])
				if err != nil {
					return inv, err
				}
				inv.Timeout = timeout
				continue
			case strings.HasPrefix(arg, "--timeout="):
				timeout, err := parseTimeout(strings.TrimPrefix(arg, "--timeout="))
				if err != nil {
					return inv, err
				}
				inv.Timeout = timeout
				continue
			case strings.HasPrefix(arg, "-") && arg != "-":
				return inv, usageError("unknown flag %q", arg)
			}
		}
		positional = append(positional, arg)
	}
	if len(positional) != 3 {
		return inv, usageError("expected exactly 3 positional arguments <harness> <model> <prompt>, got %d", len(positional))
	}
	inv.Harness = strings.TrimSpace(positional[0])
	inv.Model = positional[1]
	prompt := positional[2]
	if prompt == "-" {
		if stdin == nil {
			return inv, usageError("prompt is '-', but stdin is not readable")
		}
		data, err := io.ReadAll(io.LimitReader(stdin, MaxPromptBytes+1))
		if err != nil {
			return inv, usageError("read stdin: %v", err)
		}
		if len(data) > MaxPromptBytes {
			return inv, usageError("stdin prompt exceeds the %d byte limit", MaxPromptBytes)
		}
		prompt = string(data)
	}
	inv.Prompt = prompt
	inv.PromptSHA256 = sha256Hex(prompt)
	return inv, nil
}

func parseTimeout(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, usageError("--timeout requires a duration")
	}
	timeout, err := time.ParseDuration(value)
	if err != nil {
		seconds, convErr := strconv.Atoi(value)
		if convErr != nil {
			return 0, usageError("--timeout %q is not a Go duration or a number of seconds", raw)
		}
		timeout = time.Duration(seconds) * time.Second
	}
	if timeout < time.Second || timeout > 6*time.Hour {
		return 0, usageError("--timeout must be between 1s and 6h")
	}
	return timeout, nil
}

func usageError(format string, args ...any) *Error {
	return &Error{Code: ExitUsage, Status: "usage", Message: fmt.Sprintf(format, args...)}
}

// Execute performs the fail-closed pipeline: harness lookup, explicit model
// allowlist, preflight, dispatch, and child-reported model verification.
func Execute(ctx context.Context, inv Invocation, opts AdapterOptions, registry map[string]Adapter) (*Receipt, error) {
	if inv.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, inv.Timeout)
		defer cancel()
	}
	started := time.Now().UTC()
	receipt := &Receipt{
		Harness:             inv.Harness,
		RequestedModel:      inv.Model,
		RequestedModelInput: inv.Model,
		StartedAt:           started.Format(time.RFC3339Nano),
		PromptSHA256:        inv.PromptSHA256,
		ExitCode:            ExitDispatchFailed,
	}
	finish := func(err error) (*Receipt, error) {
		receipt.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err != nil {
			receipt.ExitCode = CodeOf(err)
			receipt.Status = StatusOf(err)
			receipt.Error = err.Error()
		}
		return receipt, err
	}

	if len(registry) == 0 {
		return finish(newError(ExitPreflightFailed, "preflight_failed", "dispatch engine is not available on this node"))
	}
	adapter, ok := registry[inv.Harness]
	if !ok {
		return finish(newError(ExitUnknownHarness, "unknown_harness", "unknown harness %q (supported: %s)", inv.Harness, registryNames(registry)))
	}

	manifest := adapter.Manifest()
	canonical, _, err := manifest.Validate(inv.Model)
	if err != nil {
		return finish(err)
	}
	receipt.RequestedModel = canonical

	pre, preflightErr := adapter.Preflight(ctx, canonical, opts)
	receipt.AdapterVersion = pre.Version
	receipt.CapabilitiesProbe = pre.CapabilitiesProbe
	receipt.CatalogProbe = pre.CatalogProbe
	receipt.CredentialsSource = pre.CredentialsSource
	receipt.UnderlyingAgent = pre.Agent
	if preflightErr != nil {
		return finish(preflightErr)
	}

	result, dispatchErr := adapter.Dispatch(ctx, DispatchRequest{
		Model:   canonical,
		Prompt:  inv.Prompt,
		Agent:   pre.Agent,
		RootID:  pre.RootID,
		Options: opts,
	})
	receipt.SelectedModel = result.SelectedModel
	receipt.SelectedModelSource = result.SelectedModelSource
	receipt.ReportedModel = result.ReportedModel
	receipt.ReportedModelSource = result.ReportedModelSource
	receipt.ChildSessionID = result.ChildSessionID
	receipt.DispatchInvocation = result.Invocation
	receipt.ReplyText = result.ReplyText
	if result.Agent != "" {
		receipt.UnderlyingAgent = result.Agent
	}
	if dispatchErr != nil {
		return finish(dispatchErr)
	}

	// Success means the harness honored the explicit selector. The harness's own
	// acknowledgment (Claude init event, Codex rollout provenance, MindFS session
	// model) is what we can attribute to it; the assistant/API model may differ
	// because a gateway rewrote an alias, which is recorded but is not a failure.
	if result.SelectedModel != "" {
		matched, reason := ModelsMatch(inv.Harness, receipt.UnderlyingAgent, canonical, result.SelectedModel)
		receipt.ModelMatchReason = reason
		if !matched {
			receipt.ModelMismatch = true
			return finish(newError(ExitModelMismatch, "model_mismatch", "harness ignored the explicit model selector: requested %q but selected %q (%s)", canonical, result.SelectedModel, reason))
		}
		if result.ReportedModel != "" && result.ReportedModel != result.SelectedModel {
			if reportedMatch, _ := ModelsMatch(inv.Harness, receipt.UnderlyingAgent, canonical, result.ReportedModel); !reportedMatch {
				receipt.GatewayAlias = true
			}
		}
	} else {
		receipt.ModelMatchReason = "unverified_selection"
	}
	receipt.ExitCode = ExitOK
	receipt.Status = "ok"
	return finish(nil)
}

func registryNames(registry map[string]Adapter) string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func writeReceipt(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, append(payload, '\n'), 0o644)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
