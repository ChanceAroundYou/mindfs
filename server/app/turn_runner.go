package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/claude"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// appTurnRunner implements dispatch.TurnRunner on top of this workspace's
// session engine. Dispatch keeps the protocol shell; this type is the one place
// where the harness is actually started.
type appTurnRunner struct {
	ctx *api.AppContext
}

func (r *appTurnRunner) PreflightTurn(ctx context.Context, req dispatch.TurnRequest) (dispatch.PreflightInfo, error) {
	info := dispatch.PreflightInfo{DispatchMode: "turn"}
	if r == nil || r.ctx == nil {
		return info, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "preflight_failed", "turn engine is not available")
	}
	_ = ctx
	entry, ok := resolveTurnModelEntry(req)
	if !ok {
		return info, dispatch.NewTurnError(dispatch.ExitUnsupportedModel, "unsupported_model",
			fmt.Sprintf("model %q is not in the manifest of agent %q", req.Model, turnAgentName(req)))
	}
	info.Agent = entry.Agent
	rootID, _, err := resolveTurnRoot(r.ctx, req.Harness, req.RootID, req.WorkDir)
	if err != nil {
		return info, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "preflight_failed", err.Error())
	}
	info.RootID = rootID
	status, ok := r.agentStatus(entry.Agent)
	if !ok {
		return info, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "unsupported_on_node",
			fmt.Sprintf("agent %q is not registered on this node", entry.Agent))
	}
	if !status.Installed || !status.Available {
		return info, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "unsupported_on_node",
			fmt.Sprintf("agent %q is installed=%v available=%v on this node", entry.Agent, status.Installed, status.Available))
	}
	if !catalogAllowsModel(entry.Agent, status, req.Model) {
		return info, dispatch.NewTurnError(dispatch.ExitUnsupportedModel, "unsupported_model",
			fmt.Sprintf("model %q is not in the live catalog of agent %q", req.Model, entry.Agent))
	}
	info.Version = status.Version
	info.CapabilitiesProbe = []string{"prober:agent:" + entry.Agent}
	info.CatalogProbe = "prober:agent:" + entry.Agent + ".models"
	info.CredentialsSource = "mindfs.agent." + entry.Agent + ".available"
	return info, nil
}

func (r *appTurnRunner) RunTurn(ctx context.Context, req dispatch.TurnRequest) (dispatch.TurnResult, error) {
	agentName := strings.TrimSpace(req.Agent)
	if agentName == "" {
		// Direct RunTurn callers skip PreflightTurn; resolve the agent from the
		// harness manifest so the session never opens with an empty agent.
		if entry, ok := dispatch.ResolveHarnessModel(req.Harness, req.Model); ok {
			agentName = entry.Agent
		}
	}
	result := dispatch.TurnResult{Agent: agentName}
	if r == nil || r.ctx == nil {
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed", "turn engine is not available")
	}
	rootID, runtimeRoot, err := resolveTurnRoot(r.ctx, req.Harness, req.RootID, req.WorkDir)
	if err != nil {
		return result, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "preflight_failed", err.Error())
	}
	root, ok := r.ctx.Dirs.Get(rootID)
	if !ok {
		return result, dispatch.NewTurnError(dispatch.ExitPreflightFailed, "preflight_failed",
			fmt.Sprintf("root %q is not registered", rootID))
	}
	if runtimeRoot == "" {
		runtimeRoot = root.RootPath
	}

	uc := &usecase.Service{Registry: r.ctx}
	created, err := uc.CreateSession(ctx, usecase.CreateSessionInput{
		RootID: rootID,
		Input: session.CreateInput{
			Type:  session.TypeDispatch,
			Name:  "dispatch-" + time.Now().UTC().Format("20060102T150405Z"),
			Agent: agentName,
			Model: req.Model,
		},
	})
	if err != nil {
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed",
			"MindFS session creation failed: "+err.Error())
	}
	result.ChildSessionID = created.Key
	model := strings.TrimSpace(created.Model)
	if model == "" {
		model = req.Model
	}

	var start usecase.MessageStart
	var complete usecase.MessageComplete
	// Canceling the turn context must also interrupt the harness turn: SendMessage
	// only closes its own read loop, the agent would keep generating otherwise.
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = uc.CancelSessionTurn(cancelCtx, usecase.CancelSessionTurnInput{RootID: rootID, Key: created.Key})
		case <-stopWatch:
		}
	}()
	sendErr := uc.SendMessage(ctx, usecase.SendMessageInput{
		RootID:          rootID,
		RuntimeRootPath: runtimeRoot,
		Key:             created.Key,
		Agent:           result.Agent,
		Model:           model,
		Content:         req.Prompt,
		OnStart:         func(s usecase.MessageStart) { start = s },
		OnComplete:      func(c usecase.MessageComplete) { complete = c },
	})
	close(stopWatch)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_timeout",
			"MindFS turn exceeded the dispatch timeout")
	case errors.Is(ctx.Err(), context.Canceled):
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed",
			"MindFS turn was canceled")
	case sendErr != nil:
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed",
			"MindFS turn failed: "+sendErr.Error())
	case complete.Cancelled:
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed",
			"MindFS turn was canceled")
	case complete.Err != nil:
		return result, dispatch.NewTurnError(dispatch.ExitDispatchFailed, "dispatch_failed",
			"MindFS turn failed: "+complete.Err.Error())
	}

	// Read the model back from the created session, exactly like the HTTP
	// adapter does, so receipts stay comparable across both execution paths.
	recorded := r.sessionModel(ctx, rootID, created.Key)
	if recorded == "" {
		recorded = start.Model
	}
	if recorded == "" {
		recorded = model
	}
	applyReceiptModel(&result, recorded, complete.ModelReport)
	result.TurnID = start.MindFSID
	result.ReplyText = complete.ReplyText
	result.Status = "ok"
	return result, nil
}

// applyReceiptModel fills the receipt model fields: selected = what the agent
// acknowledged, reported = what the provider or gateway actually served. A
// gateway rewrite surfaces as reported != requested with gateway_alias=true
// instead of being silently recorded as the request value. A run that reports
// nothing falls back to the session's recorded model.
func applyReceiptModel(result *dispatch.TurnResult, recorded string, report agenttypes.ModelReport) {
	if report.SelectedModel != "" || report.ReportedModel != "" {
		result.SelectedModel = report.SelectedModel
		result.SelectedModelSource = report.SelectedModelSource
		result.ReportedModel = report.ReportedModel
		result.ReportedModelSource = report.ReportedModelSource
		return
	}
	result.SelectedModel = recorded
	result.SelectedModelSource = "session.model"
	result.ReportedModel = recorded
	result.ReportedModelSource = "session.model"
}

// turnAgentName names the agent a dispatch request resolves through. The
// manifest is keyed by agent, so the harness name is only the fallback for
// callers that still name the agent as the harness.
func turnAgentName(req dispatch.TurnRequest) string {
	if agent := strings.TrimSpace(req.Agent); agent != "" {
		return agent
	}
	return strings.TrimSpace(req.Harness)
}

// resolveTurnModelEntry looks the requested model up in the agent's manifest.
// There is no merged manifest any more: a model belongs to exactly one agent,
// and an agent without a manifest carries no allowlist.
func resolveTurnModelEntry(req dispatch.TurnRequest) (dispatch.ManifestEntry, bool) {
	name := turnAgentName(req)
	if name == "" {
		return dispatch.ManifestEntry{}, false
	}
	return dispatch.ResolveHarnessModel(name, req.Model)
}

func (r *appTurnRunner) sessionModel(ctx context.Context, rootID, key string) string {
	manager, err := r.ctx.GetSessionManager(rootID)
	if err != nil || manager == nil {
		return ""
	}
	sess, err := manager.Get(ctx, key, 0)
	if err != nil || sess == nil {
		return ""
	}
	return strings.TrimSpace(sess.Model)
}

func (r *appTurnRunner) agentStatus(name string) (agent.Status, bool) {
	prober := r.ctx.GetProber()
	if prober == nil {
		return agent.Status{}, false
	}
	statuses := prober.GetInstalledStatuses()
	if prefs := r.ctx.GetPreferences(); prefs != nil {
		statuses = prefs.ApplyAgentDefaults(statuses)
	}
	for _, status := range statuses {
		if status.Name == name {
			return status, true
		}
	}
	return agent.Status{}, false
}

func agentHasModel(status agent.Status, model string) bool {
	for _, m := range status.Models {
		if m.ID == model {
			return true
		}
	}
	return false
}

// catalogAllowsModel mirrors each legacy adapter's preflight model check.
// Other agents require an exact live-catalog entry. The claude CLI has no
// catalog command, so its manifest stays the allowlist and the live probe is
// consulted only when it advertises models; that check accepts both the family
// match (sonnet ↔ claude-sonnet-5) and the legacy short aliases (os/ok/op/of)
// the probe used to advertise, mirroring how the session engine resolves them.
func catalogAllowsModel(agentName string, status agent.Status, model string) bool {
	if agentName != "claude" {
		return agentHasModel(status, model)
	}
	if len(status.Models) == 0 {
		return true
	}
	want := claude.TierKey(model)
	for _, m := range status.Models {
		if matched, _ := dispatch.ModelsMatch(agentName, model, m.ID); matched {
			return true
		}
		if claude.TierKey(m.ID) == want {
			return true
		}
	}
	return false
}

// resolveTurnRoot mirrors the legacy HTTP adapter's /api/dirs resolution:
// an explicit root id or path wins; otherwise the working directory must match
// a registered root. It returns both the root that hosts the session record and
// the runtime working directory handed to the harness.
//
// The legacy claude/codex adapters ran the harness in the daemon's working
// directory and never required a registered root. Remote dispatches carry no
// workdir, so the turn still needs *some* root to host the session; for those
// harnesses the nearest ancestor root is used (first root as last resort) while
// the harness keeps running in workDir, restoring the old cwd semantics. The
// mindfs harness genuinely needs its target root registered, so it stays strict.
func resolveTurnRoot(ctx *api.AppContext, harness, want, workDir string) (string, string, error) {
	if ctx == nil || ctx.Dirs == nil {
		return "", "", errors.New("no project registry available")
	}
	dirs := ctx.Dirs.List()
	want = strings.TrimSpace(want)
	if want != "" {
		for _, dir := range dirs {
			if dir.ID == want || sameTurnPath(dir.RootPath, want) {
				return dir.ID, dir.RootPath, nil
			}
		}
		return "", "", fmt.Errorf("root %q is not registered; known ids: %s", want, turnRootIDs(dirs))
	}
	if strings.TrimSpace(workDir) == "" {
		workDir, _ = os.Getwd()
	}
	workDir, _ = filepath.Abs(workDir)
	for _, dir := range dirs {
		if sameTurnPath(dir.RootPath, workDir) {
			return dir.ID, workDir, nil
		}
	}
	if harness == "mindfs" {
		return "", "", fmt.Errorf("working directory %q is not a registered MindFS root; pass --root (known ids: %s)", workDir, turnRootIDs(dirs))
	}
	host, found := fs.RootInfo{}, false
	for _, dir := range dirs {
		if dir.RootPath == "" || !turnPathWithin(dir.RootPath, workDir) {
			continue
		}
		if !found || len(dir.RootPath) > len(host.RootPath) {
			host, found = dir, true
		}
	}
	if !found && len(dirs) > 0 {
		host, found = dirs[0], true
	}
	if found && host.ID != "" {
		return host.ID, workDir, nil
	}
	return "", "", fmt.Errorf("working directory %q is not a registered MindFS root; pass --root (known ids: %s)", workDir, turnRootIDs(dirs))
}

// turnPathWithin reports whether workDir is rootPath itself or lives under it.
func turnPathWithin(rootPath, workDir string) bool {
	rootAbs, errA := filepath.Abs(filepath.Clean(rootPath))
	workAbs, errB := filepath.Abs(filepath.Clean(workDir))
	if errA != nil || errB != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		rootAbs = strings.ToLower(rootAbs)
		workAbs = strings.ToLower(workAbs)
	}
	if sameTurnPath(rootAbs, workAbs) {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(workAbs, strings.TrimRight(rootAbs, sep)+sep)
}

func turnRootIDs(dirs []fs.RootInfo) string {
	ids := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir.ID != "" {
			ids = append(ids, dir.ID)
		}
	}
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

func sameTurnPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	cleanA, errA := filepath.Abs(filepath.Clean(a))
	cleanB, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(cleanA, cleanB)
	}
	return cleanA == cleanB
}
