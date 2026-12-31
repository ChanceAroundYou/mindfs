package mindfs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/types"
	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 2a 项目上下文的 turn 生命周期与授权版本绑定（G-WTQ）。
//
// 项目用户输入与内部事件各用一把 turnGate，同一类回合串行。每个 turn
// 捕获开始时的项目决定版本与活动身份，工具调用必须同时匹配活动 turn 与当前
// 版本，旧 turn / 旧版本回调拒绝；写动作走 WriteProjectDecision CAS。

var (
	ErrProjectContextTurnInactive     = errors.New("project context: turn is no longer active")
	ErrProjectContextTurnActive       = errors.New("project context: context already has an active turn")
	ErrProjectContextAuthVersionStale = errors.New("project context: authorization version stale")
)

type ProjectContextRunInput struct {
	RootID               string
	Ref                  projectref.ProjectRef
	ContextKey           string
	OwnerID              string
	TaskID               string
	TurnID               string
	Prompt               string
	PromptHash           string
	Tools                []RouterToolSpec
	ProjectAction        *ProjectActionTurnOptions
	ToolPolicy           RouterToolPolicy
	Timeout              time.Duration // 仅调用方明确设置的截止时长，零值无回合时限。
	dialog               *ProjectDialogMessage
	dialogPlan           *ProjectPlan
	dialogEventBody      string
	observationCheck     func() (*routerReadTarget, error)
	Agent, Model, Effort string
}
type ProjectContextRunResult struct {
	Context          ProjectContext
	SkippedTaskEvent bool
	Turn             *ProjectContextTurn
	Result           RouterAgentResult
	Session          *RouterSessionRecord
}

type ProjectContextAction struct {
	DecisionID  string
	RequestID   string
	Kind        string
	PayloadJSON string
}

type ProjectContextTurn struct {
	ProjectID           string
	ContextKey          string
	OwnerID             string
	SessionKey          string
	RootID              string
	TaskID              string
	TurnID              string
	Ref                 projectref.ProjectRef
	mu                  sync.RWMutex
	actionMu            sync.Mutex
	observedWorkers     map[string]observedWorker     // exact, single-agent snapshots only
	observedRuns        map[string]projectObservedRun // protected by mu
	authVersion         int64
	archive             *fold.TurnArchive
	ownerCheck          func() error
	gateHeld, canCreate bool
	holder              *RouterService
	laneKey             string
	background          bool
	userSequence        int64
	metrics             *types.ProjectMetrics
	lastActivity        time.Time
	reply               replyActivity
	quietReported       bool
	liveProjectTargets  bool
	dialogPilot         *ProjectDialogActionPilot
	dialogTargets       map[string]*ProjectDialogActionPilot
	done                <-chan struct{}
	cancel              context.CancelFunc
}

// AuthorizationVersion 返回本 turn 当前最新授权版本（成功提交后推进）。
func (t *ProjectContextTurn) AuthorizationVersion() int64 {
	if t == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.authVersion
}

type projectContextTurnCtxKey struct{}

// WithProjectContextTurn 把活动 turn 放进 agent/工具调用上下文；API 适配层据此
// 识别项目上下文回合并绑定工具守卫。
func WithProjectContextTurn(ctx context.Context, turn *ProjectContextTurn) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, projectContextTurnCtxKey{}, turn)
}

func ProjectContextTurnFromContext(ctx context.Context) (*ProjectContextTurn, bool) {
	if ctx == nil {
		return nil, false
	}
	turn, ok := ctx.Value(projectContextTurnCtxKey{}).(*ProjectContextTurn)
	return turn, ok && turn != nil
}

func (rs *RouterService) EnsureProjectContext(ctx context.Context, in EnsureProjectContextInput) (ProjectContext, error) {
	if rs == nil || rs.service == nil {
		return ProjectContext{}, errors.New("router service not initialized")
	}
	if strings.TrimSpace(in.RootID) == "" {
		in.RootID = rs.rootID
	}
	return rs.service.EnsureProjectContext(ctx, in)
}

func (rs *RouterService) ResolveProjectContext(ctx context.Context, projectID, contextKey string) (ProjectContext, bool, error) {
	if rs == nil || rs.service == nil {
		return ProjectContext{}, false, errors.New("router service not initialized")
	}
	return rs.service.ResolveProjectContext(ctx, rs.rootID, projectID, contextKey)
}

func (rs *RouterService) ListProjectContexts(ctx context.Context, projectID string) ([]ProjectContext, error) {
	if rs == nil || rs.service == nil {
		return nil, errors.New("router service not initialized")
	}
	return rs.service.ListProjectContexts(ctx, rs.rootID, projectID)
}

// RunProjectContextTurn 在指定项目上下文里执行一轮：上下文 gate 串行、跨上下文
// 并行；turn/版本绑定贯穿 agent 调用；回合结束无论成败都撤销活动 turn。
func (rs *RouterService) RunProjectContextTurn(ctx context.Context, in ProjectContextRunInput) (ProjectContextRunResult, error) {
	if rs == nil || rs.service == nil || rs.store == nil {
		return ProjectContextRunResult{}, errors.New("router service not initialized")
	}
	rootID := strings.TrimSpace(in.RootID)
	if rootID == "" {
		rootID = rs.rootID
	}
	if err := validateProjectRef(in.Ref); err != nil {
		return ProjectContextRunResult{}, err
	}
	if strings.TrimSpace(in.Ref.RootID) != rootID {
		return ProjectContextRunResult{}, fmt.Errorf("%w: ref root %q does not match %q",
			ErrProjectInvalidRef, in.Ref.RootID, rootID)
	}
	if _, err := normalizeProjectContextKey(in.ContextKey); err != nil {
		return ProjectContextRunResult{}, err
	}
	background := in.dialog != nil && in.dialog.Origin == ProjectDialogOriginEvent && in.ContextKey == ProjectMainContextKey
	gate := rs.projectGate(projectRuntimeLane(in.Ref.ProjectID, in.ContextKey, background))
	if err := gate.acquire(ctx, rs.closed); err != nil {
		return ProjectContextRunResult{}, err
	}
	defer gate.release()
	in.RootID = rootID
	c, err := rs.resolveTurnContext(ctx, in)
	if err != nil {
		return ProjectContextRunResult{}, err
	}
	if skipped, err := rs.preparePilotTaskProposal(ctx, c, &in); err != nil || skipped {
		return ProjectContextRunResult{Context: c, SkippedTaskEvent: skipped}, err
	}
	if skipped, err := rs.prepareLateProjectTaskEvent(ctx, c, &in); err != nil || skipped {
		return ProjectContextRunResult{Context: c, SkippedTaskEvent: skipped}, err
	}
	turn, err := rs.beginProjectContextTurnInternal(ctx, c, in.TurnID, false, background)
	if err != nil {
		return ProjectContextRunResult{}, err
	}
	defer rs.finishProjectContextTurnInternal(turn)
	defer func() {
		if turn.archive != nil {
			turn.archive.Close()
		}
	}()
	config, err := rs.turnRouterConfig(c, in)
	if err != nil {
		return ProjectContextRunResult{}, err
	}
	promptHash := strings.TrimSpace(in.PromptHash)
	if promptHash == "" {
		promptHash = projectRouterPromptHash()
	}
	key := turn.RuntimeSessionKey()
	if background {
		// The project inbox is shared. Its foreground cursor and native
		// session belong exclusively to user turns.
		defer rs.closeEventRuntime(rootID, key)
	} else if rec, recErr := rs.store.ProjectContextSession(ctx, c.ProjectID, c.ContextKey); recErr != nil {
		return ProjectContextRunResult{}, recErr
	} else if rec != nil {
		if rec.PromptHash != "" && rec.PromptHash != promptHash && rec.SessionKey != "" {
			if agent := rs.agent(); agent != nil {
				closeCtx, stop := context.WithTimeout(ctx, 10*time.Second)
				closeErr := agent.CloseRouterSession(closeCtx, rootID, rec.SessionKey)
				stop()
				if closeErr != nil {
					return ProjectContextRunResult{}, fmt.Errorf("project context: close previous runtime: %w", closeErr)
				}
			}
		} else if rec.SessionKey != "" && rec.Status != RouterSessionClosed && rec.Status != RouterSessionFailed {
			key = rec.SessionKey
		}
	}
	agent := rs.agent()
	if agent == nil {
		rs.recordProjectContextSession(ctx, turn, c, config, promptHash, key, RouterAgentResult{},
			RouterSessionFailed, "router agent unavailable")
		return ProjectContextRunResult{Context: c, Turn: turn}, errors.New("router agent unavailable")
	}
	policy := in.ToolPolicy
	if len(policy.AllowedTools) == 0 && len(policy.DisallowedTools) == 0 && !policy.DenyByDefault {
		policy = DefaultRouterToolPolicy()
	}
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		taskID = c.TaskID
	}
	turnCtx, cancel := rs.projectRunContext(WithProjectContextTurn(ctx, turn), in.Timeout)
	defer cancel()
	turn.mu.Lock()
	turn.done, turn.cancel = turnCtx.Done(), cancel
	turn.mu.Unlock()
	var opening bool
	if in.dialog != nil {
		opening, err = rs.prepareProjectDialogTurn(turnCtx, turn, c, &in)
		if err != nil {
			return ProjectContextRunResult{}, err
		}
	}
	if err := prepareTurnAction(turnCtx, &in, turn, config.Agent); err != nil {
		return ProjectContextRunResult{}, rs.rejectDialogBeforeSend(ctx, c, in.dialog, dialogRejectedPreparation, err)
	}
	attachProjectCapabilities(&in, turn, config)
	started := time.Now()
	turnCtx, metrics := types.WithProjectMetrics(turnCtx, started)
	turn.metrics = metrics
	metered, calls := projectMeterTools(turn.guardBackgroundWrites(in.Tools), metrics)
	result, runErr := agent.RunRouterTurn(turnCtx, RouterAgentRequest{
		RootID:                rootID,
		TaskID:                taskID,
		SessionKey:            key,
		Agent:                 config.Agent,
		Model:                 config.Model,
		Effort:                config.Effort,
		FastService:           config.FastService,
		Prompt:                in.Prompt,
		DeveloperInstructions: projectRouterInstructions(),
		PromptHash:            promptHash,
		Tools:                 metered,
		ToolPolicy:            policy,
	})
	if runErr == nil && in.dialog != nil && in.dialog.Origin == ProjectDialogOriginUser {
		runErr = turnCtx.Err()
	}
	cancel()
	// 取消回合后仍须在独立的短时限内保存诊断，不能用已取消的 ctx 写库。
	persistCtx, finishPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finishPersist()
	if runErr == nil && in.dialog != nil && in.dialog.Origin == ProjectDialogOriginUser {
		if strings.TrimSpace(result.FinalText) == "" {
			result.FinalText, runErr = rs.finishEmptyDialog(persistCtx, c, *in.dialog, turn.projectSendStarted())
		} else {
			runErr = commitProjectDialogAnswerWithPlan(persistCtx, rs.taskStore(), *in.dialog, result.FinalText, c, in.dialogPlan, &result.FinalText)
		}
	}
	if in.dialog != nil && runErr != nil {
		// 未提交或已撤权的文本不能作为可交付答复返回。
		result.FinalText = ""
	}
	if runErr == nil && opening && !background {
		runErr = markProjectDialogBusinessOpened(persistCtx, rs.taskStore(), rootID, c.ProjectID, c.ContextKey)
	}
	status, errText := RouterSessionActive, ""
	if runErr != nil {
		status, errText = RouterSessionFailed, runErr.Error()
	}
	if errors.Is(runErr, types.ErrProjectProviderUnavailable) && in.dialog != nil && workspaceTaskRequest(*in.dialog) && turn.projectSendStarted() {
		if err := recordDialogProviderFailure(persistCtx, rs.taskStore(), c, *in.dialog); err != nil {
			log.Printf("[router] provider failure receipt message=%s: %v", in.dialog.ID, err)
		}
	}
	recordProjectUsage(persistCtx, rs.taskStore(), turn, config, result.Meta, status, started, calls.Load())
	rec := rs.recordProjectContextSession(persistCtx, turn, c, config, promptHash, key, result, status, errText)
	out := ProjectContextRunResult{Context: c, Turn: turn, Result: result, Session: rec}
	if rejected, ok := runErr.(*projectSendRejection); ok && calls.Load() == 0 && !turn.projectSendStarted() {
		return out, rs.rejectDialogBeforeSend(persistCtx, c, in.dialog, rejected.reason, runErr)
	}
	if runErr != nil {
		return out, runErr
	}
	return out, nil
}

// BeginProjectContextTurn 为手动/上层编排开始一个项目上下文回合并取得上下文
// gate；必须由 FinishProjectContextTurn 结束（无论成功失败）。
func (rs *RouterService) BeginProjectContextTurn(ctx context.Context, c ProjectContext, turnID string) (*ProjectContextTurn, error) {
	if rs == nil || rs.service == nil {
		return nil, errors.New("router service not initialized")
	}
	gate := rs.projectGate(ProjectContextLaneKey(c.ProjectID, c.ContextKey))
	if err := gate.acquire(ctx, rs.closed); err != nil {
		return nil, err
	}
	turn, err := rs.beginProjectContextTurnInternal(ctx, c, turnID, true, false)
	if err != nil {
		gate.release()
		return nil, err
	}
	return turn, nil
}

func (rs *RouterService) beginProjectContextTurnInternal(ctx context.Context, c ProjectContext, turnID string, gateHeld, background bool) (*ProjectContextTurn, error) {
	if err := validateProjectRef(c.Ref); err != nil {
		return nil, err
	}
	store := rs.taskStore()
	if store == nil {
		return nil, errors.New("project context: task store unavailable")
	}
	version, err := NewProjectOwnership(store, c.Ref.NodeID, nil).ProjectDecisionVersion(ctx, c.ProjectID)
	if err != nil {
		return nil, err
	}
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		turnID = newID("pturn")
	}
	laneKey := projectRuntimeLane(c.ProjectID, c.ContextKey, background)
	turn := &ProjectContextTurn{
		ProjectID: c.ProjectID, ContextKey: c.ContextKey, OwnerID: c.OwnerID,
		SessionKey: c.SessionKey, RootID: c.RootID, TaskID: c.TaskID, TurnID: turnID,
		Ref: c.Ref, background: background, authVersion: version, gateHeld: gateHeld, holder: rs, laneKey: laneKey, lastActivity: time.Now(), done: ctx.Done(),
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.projectTurns == nil {
		rs.projectTurns = map[string]*ProjectContextTurn{}
	}
	if active := rs.projectTurns[laneKey]; active != nil {
		return nil, fmt.Errorf("%w: %s", ErrProjectContextTurnActive, laneKey)
	}
	rs.projectTurns[laneKey] = turn
	return turn, nil
}

// FinishProjectContextTurn 撤销活动 turn 并释放 BeginProjectContextTurn 持有的
// 上下文 gate。重复调用/旧 turn 结束不会影响新 turn。
func (rs *RouterService) FinishProjectContextTurn(ctx context.Context, turn *ProjectContextTurn) error {
	if turn == nil {
		return nil
	}
	holder := turn.holder
	if holder == nil {
		holder = rs
	}
	if holder == nil {
		return nil
	}
	if holder.finishProjectContextTurnInternal(turn) {
		turn.mu.RLock()
		held := turn.gateHeld
		laneKey := turn.laneKey
		turn.mu.RUnlock()
		if held {
			gate := holder.projectGate(laneKey)
			gate.release()
		}
	}
	return nil
}

func (rs *RouterService) finishProjectContextTurnInternal(turn *ProjectContextTurn) bool {
	if rs == nil || turn == nil {
		return false
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.projectTurns == nil || rs.projectTurns[turn.laneKey] != turn {
		return false
	}
	delete(rs.projectTurns, turn.laneKey)
	return true
}

// ValidateToolCall 校验工具调用所属 turn 仍是当前活动 turn，且捕获的授权版本
// 仍等于项目最新决定版本。负责人读取可在重新核实身份及绑定后继续。
func (t *ProjectContextTurn) ValidateToolCall(ctx context.Context, toolName string) error {
	if t == nil || t.holder == nil {
		return fmt.Errorf("%w: %s", ErrProjectContextTurnInactive, toolName)
	}
	holder := t.holder
	t.mu.RLock()
	done := t.done
	t.mu.RUnlock()
	select {
	case <-holder.closed:
		return ErrProjectContextTurnInactive
	case <-done:
		return ErrProjectContextTurnInactive
	default:
	}
	holder.mu.Lock()
	active := holder.projectTurns[t.laneKey]
	holder.mu.Unlock()
	if active != t {
		return fmt.Errorf("%w: tool %s belongs to turn %s", ErrProjectContextTurnInactive, toolName, t.TurnID)
	}
	store := holder.taskStore()
	if store == nil {
		return errors.New("project context: task store unavailable")
	}
	current, err := NewProjectOwnership(store, t.Ref.NodeID, nil).ProjectDecisionVersion(ctx, t.ProjectID)
	if err != nil {
		return err
	}
	t.mu.RLock()
	captured := t.authVersion
	t.mu.RUnlock()
	if current != captured {
		if current > captured && t.liveProjectTargets && t.LiveProjectOwner(ctx) {
			return verifyProjectTurnBindingForReplay(ctx, store, t, true)
		}
		if _, write := types.ProjectToolClass(toolName); t.background && write && current > captured {
			return t.deferEventWrite(ctx, store)
		}
		return fmt.Errorf("%w: tool %s captured version %d, current %d",
			ErrProjectContextAuthVersionStale, toolName, captured, current)
	}
	return nil
}

// CommitProjectContextAction 把本 turn 的动作按捕获版本 CAS 落为项目决定：
// 两个上下文都以旧版本改同一项目时只有一个成功，另一个得到版本冲突/过期拒绝。
func (rs *RouterService) CommitProjectContextAction(ctx context.Context, turn *ProjectContextTurn,
	action ProjectContextAction) (ProjectDecision, error) {
	if rs == nil || turn == nil {
		return ProjectDecision{}, ErrProjectContextTurnInactive
	}
	if err := turn.ValidateToolCall(ctx, "commit_project_action"); err != nil {
		return ProjectDecision{}, err
	}
	expected := turn.AuthorizationVersion()
	req := ProjectDecisionWrite{
		RequestID: strings.TrimSpace(action.RequestID), DecisionID: strings.TrimSpace(action.DecisionID),
		ExpectedVersion: expected, Kind: strings.TrimSpace(action.Kind),
		PayloadJSON: strings.TrimSpace(action.PayloadJSON),
	}
	if req.RequestID == "" && req.DecisionID != "" {
		req.RequestID = turn.TurnID + ":" + req.DecisionID
	}
	if req.PayloadJSON == "" {
		req.PayloadJSON = "{}"
	}
	store := rs.taskStore()
	if store == nil {
		return ProjectDecision{}, errors.New("project context: task store unavailable")
	}
	own := NewProjectOwnership(store, turn.Ref.NodeID, nil)
	var decision ProjectDecision
	var err error
	if turn.liveProjectTargets && turn.LiveProjectOwner(ctx) {
		decision, err = own.appendProjectDecision(ctx, turn.Ref, req)
	} else {
		decision, err = own.WriteProjectDecision(ctx, turn.Ref, req)
	}
	if err != nil {
		return decision, err
	}
	turn.mu.Lock()
	if decision.Version > turn.authVersion {
		turn.authVersion = decision.Version
	}
	turn.mu.Unlock()
	return decision, nil
}
