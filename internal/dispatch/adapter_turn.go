package dispatch

import (
	"context"
	"fmt"
)

// MindFSTurnAdapter runs the mindfs harness through the in-process session
// engine instead of its own HTTP client. The registry key stays "mindfs" so the
// external harness contract, manifest and exit codes do not change.
//
// The legacy MindFSAdapter remains the fallback for processes without an
// engine (the CLI dispatching without a daemon in-process).
type MindFSTurnAdapter struct {
	Runner TurnRunner
}

func (a *MindFSTurnAdapter) Name() string { return "mindfs" }

func (a *MindFSTurnAdapter) Manifest() Manifest { return mindfsManifest }

func (a *MindFSTurnAdapter) Preflight(ctx context.Context, _ Env, model string, opts AdapterOptions) (PreflightInfo, error) {
	if a == nil || a.Runner == nil {
		return PreflightInfo{}, NewTurnError(ExitPreflightFailed, "preflight_failed",
			"mindfs turn engine is not available in this process")
	}
	info, err := a.Runner.PreflightTurn(ctx, TurnRequest{Harness: "mindfs", Model: model, WorkDir: opts.WorkDir})
	if err != nil {
		return info, err
	}
	if info.DispatchMode == "" {
		info.DispatchMode = "turn"
	}
	return info, nil
}

func (a *MindFSTurnAdapter) Dispatch(ctx context.Context, _ Env, req DispatchRequest) (DispatchResult, error) {
	result := DispatchResult{Agent: req.Agent}
	if a == nil || a.Runner == nil {
		return result, NewTurnError(ExitDispatchFailed, "dispatch_failed",
			"mindfs turn engine is not available in this process")
	}
	turn, err := a.Runner.RunTurn(ctx, TurnRequest{
		Harness: "mindfs",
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
		result.Invocation = "turn://mindfs/" + turn.ChildSessionID
	} else {
		result.Invocation = "turn://mindfs"
	}
	if err != nil {
		return result, err
	}
	if turn.Status != "" && turn.Status != "ok" {
		return result, NewTurnError(ExitDispatchFailed, "dispatch_failed",
			fmt.Sprintf("mindfs turn finished with status %q", turn.Status))
	}
	return result, nil
}
