// Package dispatch implements the single validated, one-shot harness entry:
// `mindfs dispatch <harness> <model> <prompt>`.
//
// The invariant is fail-closed: argument validation, harness lookup, model
// allowlist validation and preflight probes all run before any child process
// or MindFS session is created. A missing explicit model can never reach a
// harness default.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// Process exit codes. 2-6 are the contract from the task; 0 and 1 follow the
// usual CLI convention.
const (
	ExitOK               = 0
	ExitDispatchFailed   = 1
	ExitUsage            = 2
	ExitUnknownHarness   = 3
	ExitUnsupportedModel = 4
	ExitPreflightFailed  = 5
	ExitModelMismatch    = 6
	// 7 and 8 are origin-side only: they describe the trip to the target node,
	// never the target's own verdict. The target still reports 0-6.
	ExitNodeUnreachable  = 7
	ExitNodeIncompatible = 8
)

// DefaultTimeout caps a single dispatch. Preflight probes use shorter,
// per-probe deadlines.
const DefaultTimeout = 10 * time.Minute

// MaxPromptBytes caps prompts read from stdin so a malformed pipe cannot
// exhaust memory or the argv channel.
const MaxPromptBytes = 8 << 20

// Error is a dispatch error carrying the process exit code and the receipt
// status. Status is a stable machine-readable token; Message is for humans.
type Error struct {
	Code    int
	Status  string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf returns the exit code carried by err, defaulting to a generic
// dispatch failure.
func CodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var de *Error
	if errors.As(err, &de) {
		return de.Code
	}
	return ExitDispatchFailed
}

// StatusOf returns the receipt status carried by err.
func StatusOf(err error) string {
	var de *Error
	if errors.As(err, &de) && de.Status != "" {
		return de.Status
	}
	return "dispatch_failed"
}

func newError(code int, status, format string, args ...any) *Error {
	return &Error{Code: code, Status: status, Message: fmt.Sprintf(format, args...)}
}

func wrapError(code int, status, msg string, err error) *Error {
	return &Error{Code: code, Status: status, Message: msg, Err: err}
}

// Receipt is the JSON object written to stdout (and optionally --receipt).
// Every dispatch attempt that reaches Execute produces one, including
// preflight failures and model mismatches.
type Receipt struct {
	Harness             string   `json:"harness"`
	RequestedModel      string   `json:"requested_model"`
	RequestedModelInput string   `json:"requested_model_input,omitempty"`
	SelectedModel       string   `json:"selected_model,omitempty"`
	SelectedModelSource string   `json:"selected_model_source,omitempty"`
	ReportedModel       string   `json:"reported_model,omitempty"`
	ReportedModelSource string   `json:"reported_model_source,omitempty"`
	GatewayAlias        bool     `json:"gateway_alias,omitempty"`
	ChildSessionID      string   `json:"child_session_id,omitempty"`
	UnderlyingAgent     string   `json:"underlying_agent,omitempty"`
	AdapterVersion      string   `json:"adapter_version,omitempty"`
	CapabilitiesProbe   []string `json:"capabilities_probe,omitempty"`
	CatalogProbe        string   `json:"catalog_probe,omitempty"`
	CredentialsSource   string   `json:"credentials_source,omitempty"`
	DispatchInvocation  string   `json:"dispatch_invocation,omitempty"`
	StartedAt           string   `json:"started_at"`
	EndedAt             string   `json:"ended_at"`
	ExitCode            int      `json:"exit_code"`
	PromptSHA256        string   `json:"prompt_sha256"`
	ModelMismatch       bool     `json:"model_mismatch,omitempty"`
	ModelMatchReason    string   `json:"model_match_reason,omitempty"`
	Status              string   `json:"status"`
	ReplyText           string   `json:"reply_text,omitempty"`
	Error               string   `json:"error,omitempty"`
}

// Invocation is the parsed CLI contract.
type Invocation struct {
	Harness      string
	Model        string
	Prompt       string
	ReceiptPath  string
	Timeout      time.Duration
	PromptSHA256 string
}

// Globals carries the Meta-Harness CLI global flags that dispatch reuses.
type Globals struct {
	Root        string
	Addr        string
	CallerToken string
}

// AdapterOptions carries environment-specific adapter settings. The CLI
// wrapper resolves the MindFS loopback endpoint from the local daemon store.
type AdapterOptions struct {
	MindFSBaseURL string
	MindFSRoot    string
	MindFSToken   string
	CallerToken   string
	WorkDir       string
}

// Env is the injectable process/network environment used by adapters. Tests
// replace Runner and HTTPClient to prove that rejected invocations never
// start a child process.
type Env struct {
	Runner     Runner
	HTTPClient *http.Client
	Getenv     func(string) string
	LookupEnv  func(string) (string, bool)
	HomeDir    func() (string, error)
	Now        func() time.Time
}

// DefaultEnv returns the real process environment.
func DefaultEnv() Env {
	return Env{
		Runner:     ExecRunner{},
		HTTPClient: &http.Client{},
		Getenv:     os.Getenv,
		LookupEnv:  os.LookupEnv,
		HomeDir:    os.UserHomeDir,
		Now:        time.Now,
	}
}

func (e Env) normalized() Env {
	d := DefaultEnv()
	if e.Runner == nil {
		e.Runner = d.Runner
	}
	if e.HTTPClient == nil {
		e.HTTPClient = d.HTTPClient
	}
	if e.Getenv == nil {
		e.Getenv = d.Getenv
	}
	if e.LookupEnv == nil {
		e.LookupEnv = d.LookupEnv
	}
	if e.HomeDir == nil {
		e.HomeDir = d.HomeDir
	}
	if e.Now == nil {
		e.Now = d.Now
	}
	return e
}

// RunSpec is one child process invocation.
type RunSpec struct {
	Path  string
	Args  []string
	Dir   string
	Stdin string
	Env   []string
}

// RunResult is the captured result of a child process.
type RunResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Err      error
}

// Runner runs a child process. The stub runner used in tests records calls and
// returns fixtures without starting anything.
type Runner interface {
	Run(ctx context.Context, spec RunSpec) RunResult
}

// PreflightInfo is the auditable evidence gathered before dispatch.
type PreflightInfo struct {
	Version           string
	Binary            string
	CapabilitiesProbe []string
	CatalogProbe      string
	CredentialsSource string
	Agent             string
	RootID            string
	DispatchMode      string
}

// DispatchRequest is the validated model and prompt handed to an adapter.
// Agent and RootID are filled from preflight for the MindFS adapter.
type DispatchRequest struct {
	Model   string
	Prompt  string
	Agent   string
	RootID  string
	Options AdapterOptions
}

// DispatchResult is what the harness acknowledged and reported after dispatch.
// SelectedModel is the harness's own record of the model selector it received;
// ReportedModel is the downstream model the provider/API actually reported.
type DispatchResult struct {
	SelectedModel       string
	SelectedModelSource string
	ReportedModel       string
	ReportedModelSource string
	ChildSessionID      string
	Agent               string
	Invocation          string
	ExitCode            int
	ReplyText           string
}

// Adapter is one harness integration. Preflight must never create a child
// session; Dispatch is the only method allowed to start the harness.
type Adapter interface {
	Name() string
	Manifest() Manifest
	Preflight(ctx context.Context, env Env, model string, opts AdapterOptions) (PreflightInfo, error)
	Dispatch(ctx context.Context, env Env, req DispatchRequest) (DispatchResult, error)
}

// Registry returns the supported harness adapters. This is the only place
// harness names are resolved; unknown names exit 3 before any probe.
func Registry() map[string]Adapter {
	return map[string]Adapter{
		"claude": &ClaudeAdapter{},
		"codex":  &CodexAdapter{},
		"mindfs": &MindFSAdapter{},
	}
}

// truncateForError keeps child stderr out of receipts by default. Only the
// first line and a bounded length are returned for diagnostics.
func truncateForError(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
