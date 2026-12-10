package dispatch

import "context"

// TurnRequest is one agent turn submitted to the session engine. The engine
// owns harness launch, streaming, cancellation and persistence; dispatch keeps
// parsing, preflight policy and the receipt.
//
// Agent and RootID are filled from PreflightTurn; RunTurn must not re-resolve
// them. An empty RootID means the engine failed to resolve a project root and
// RunTurn should fail closed.
type TurnRequest struct {
	Harness string
	Model   string
	Prompt  string
	Agent   string
	RootID  string
	// WorkDir is the caller's working directory, used only when RootID is empty
	// so the engine resolves a root the same way the legacy HTTP adapter does.
	WorkDir string
}

// TurnResult is the engine's terminal outcome. Status is "ok", "failed" or
// "canceled"; a non-ok status must be accompanied by a coded error so the
// receipt carries a stable status token.
//
// SelectedModel/ReportedModel are the session's recorded model, which is the
// acknowledgement the legacy HTTP adapter also reads back. Keeping the same
// source keeps receipts comparable across both execution paths.
type TurnResult struct {
	Status              string
	SelectedModel       string
	SelectedModelSource string
	ReportedModel       string
	ReportedModelSource string
	ChildSessionID      string
	TurnID              string
	Agent               string
	ReplyText           string
}

// TurnRunner is implemented by the in-process session engine. PreflightTurn
// must never create a session; dispatch adapters use it for evidence only.
type TurnRunner interface {
	PreflightTurn(ctx context.Context, req TurnRequest) (PreflightInfo, error)
	RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
}

// NewTurnError builds an error carrying a dispatch exit code and receipt
// status. Engines live outside this package, so the constructors are exported.
func NewTurnError(code int, status, message string) error {
	return &Error{Code: code, Status: status, Message: message}
}
