package dispatch

import (
	"context"
	"fmt"
	"strings"
)

// TurnAdapter runs a harness through the in-process session engine instead of
// its own argv/HTTP client. The registry key stays the harness name so the
// external contract, manifest and exit codes do not change.
//
// The legacy adapters (ClaudeAdapter, CodexAdapter, MindFSAdapter) remain the
// fallback for processes without an engine, for MINDFS_DISPATCH_ENGINE rollback
// and for the CLI's daemon-less path.
type TurnAdapter struct {
	Harness string
	Runner  TurnRunner
}

func (a *TurnAdapter) Name() string { return a.harness() }

func (a *TurnAdapter) Manifest() Manifest {
	if m, ok := manifestFor(a.harness()); ok {
		return m
	}
	return Manifest{Harness: a.harness()}
}

func (a *TurnAdapter) Preflight(ctx context.Context, _ Env, model string, opts AdapterOptions) (PreflightInfo, error) {
	if a == nil || a.Runner == nil {
		return PreflightInfo{}, NewTurnError(ExitPreflightFailed, "preflight_failed",
			a.harness()+" turn engine is not available in this process")
	}
	info, err := a.Runner.PreflightTurn(ctx, TurnRequest{Harness: a.harness(), Model: model, WorkDir: opts.WorkDir})
	if err != nil {
		return info, err
	}
	if info.DispatchMode == "" {
		info.DispatchMode = "turn"
	}
	return info, nil
}

func (a *TurnAdapter) Dispatch(ctx context.Context, _ Env, req DispatchRequest) (DispatchResult, error) {
	result := DispatchResult{Agent: req.Agent}
	if a == nil || a.Runner == nil {
		return result, NewTurnError(ExitDispatchFailed, "dispatch_failed",
			a.harness()+" turn engine is not available in this process")
	}
	harness := a.harness()
	turn, err := a.Runner.RunTurn(ctx, TurnRequest{
		Harness: harness,
		Model:   req.Model,
		Prompt:  req.Prompt,
		Agent:   req.Agent,
		RootID:  req.RootID,
		WorkDir: req.Options.WorkDir,
	})
	result.SelectedModel = turn.SelectedModel
	result.SelectedModelSource = turn.SelectedModelSource
	result.ReportedModel = turn.ReportedModel
	result.ReportedModelSource = turn.ReportedModelSource
	result.ChildSessionID = turn.ChildSessionID
	result.ReplyText = turn.ReplyText
	if turn.Agent != "" {
		result.Agent = turn.Agent
	}
	if turn.ChildSessionID != "" {
		result.Invocation = "turn://" + harness + "/" + turn.ChildSessionID
	} else {
		result.Invocation = "turn://" + harness
	}
	if err != nil {
		return result, err
	}
	if turn.Status != "" && turn.Status != "ok" {
		return result, NewTurnError(ExitDispatchFailed, "dispatch_failed",
			fmt.Sprintf("%s turn finished with status %q", harness, turn.Status))
	}
	return result, nil
}

func (a *TurnAdapter) harness() string {
	if a == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(a.Harness))
}
