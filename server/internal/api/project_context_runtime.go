package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// Project Router 2a 项目上下文在 API 层的运行时（G-WTQ 2a）。
//
// 每个 (project_id, context_key) 使用独立、路径安全的 Router 会话 key 与工作
// 目录；工具绑定按会话键隔离，并在调用前校验 turn 与授权版本。项目主对话没有
// TaskID 也能运行，任务上下文仍可携带 TaskID 关联转录/归档。

func (s *AppContext) projectRouterToolBindings(rootID, sessionKey string) *routerToolBindings {
	key := projectContextBindingsKey(rootID, sessionKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.routerTools == nil {
		s.routerTools = make(map[string]*routerToolBindings)
	}
	bindings := s.routerTools[key]
	if bindings == nil {
		bindings = newRouterToolBindings()
		s.routerTools[key] = bindings
	}
	return bindings
}

func (s *AppContext) projectRouterToolHandles(rootID, sessionKey string) []kanban.RouterToolSpec {
	// SDK 的回调可能迟到。只保留 BeginTurn 包装过的当轮实现，不能按名称
	// 重新查找下一轮的同名工具，即使两轮业务 ID 相同。
	b := s.projectRouterToolBindings(rootID, sessionKey)
	b.mu.RLock()
	specs := b.specs
	b.mu.RUnlock()
	out := append([]kanban.RouterToolSpec(nil), specs...)
	for i, spec := range specs {
		out[i].Handler = func(ctx context.Context, args json.RawMessage) (string, error) {
			s.mu.RLock()
			active := s.routerTools[projectContextBindingsKey(rootID, sessionKey)] == b
			s.mu.RUnlock()
			if !active {
				return "", kanban.ErrProjectContextTurnInactive
			}
			if problem := routerToolArgsProblem(args, spec); problem != "" {
				return "", routerInvalidCallError(spec.Name, specs, problem)
			}
			return spec.Handler(ctx, args)
		}
	}
	return out
}

func projectContextBindingsKey(rootID, sessionKey string) string {
	return strings.TrimSpace(rootID) + "::" + strings.TrimSpace(sessionKey)
}

// 进程复用时不会重新加载启动指令。把已校验的封套随每次 Send 交给模型，
// 持久会话只记录用户正文和附件，背景不会变成下一轮的固定规则。
func projectRouterTurnInput(req kanban.RouterAgentRequest) (usecase.SendMessageInput, error) {
	content, _, structured, err := kanban.SplitRouterPromptForRuntime(req.Prompt, req.DeveloperInstructions)
	if err != nil {
		return usecase.SendMessageInput{}, err
	}
	in := usecase.SendMessageInput{Content: content, DeveloperInstructions: req.DeveloperInstructions}
	if structured {
		in.RouterTurnEnvelope = req.Prompt
	}
	return in, nil
}

func (s *AppContext) runProjectContextRouterTurn(ctx context.Context, req kanban.RouterAgentRequest,
	turn *kanban.ProjectContextTurn) (kanban.RouterAgentResult, error) {
	rootID := strings.TrimSpace(req.RootID)
	if rootID == "" && turn != nil {
		rootID = strings.TrimSpace(turn.RootID)
	}
	if rootID == "" || turn == nil || strings.TrimSpace(turn.SessionKey) == "" {
		return kanban.RouterAgentResult{}, errors.New("project context router turn requires root, turn and session key")
	}
	agentName := strings.TrimSpace(req.Agent)
	if agentName == "" {
		agentName = "claude"
	}
	if err := requireProjectReadSendEvidence(turn, agentName, req.Tools); err != nil {
		return kanban.RouterAgentResult{}, err
	}
	if turn.ContextKey == kanban.ProjectMainContextKey && agentName == "claude" && len(req.Tools) > 0 && (s.Kanban == nil || s.Kanban.ProjectRouterConfig(turn.Ref).Agent != "claude") {
		return kanban.RouterAgentResult{}, kanban.ErrRouterReadCapabilityUnverified
	}
	return s.sendProjectSDKTurn(ctx, req, turn, rootID, agentName)
}

// sendProjectSDKTurn is the transport layer after adapter admission.
// Production callers must first verify the current turn in runProjectContextRouterTurn.
func (s *AppContext) sendProjectSDKTurn(ctx context.Context, req kanban.RouterAgentRequest, turn *kanban.ProjectContextTurn, rootID, agentName string) (kanban.RouterAgentResult, error) {
	input, splitErr := projectRouterTurnInput(req)
	if splitErr != nil {
		return kanban.RouterAgentResult{}, splitErr
	}
	key, err := s.ensureProjectContextSession(ctx, rootID, turn, agentName, req.Model)
	if err != nil {
		return kanban.RouterAgentResult{}, err
	}
	configDir, workDir, err := s.projectContextDirs(turn.ProjectID, turn.RuntimeContextKey())
	if err != nil {
		return kanban.RouterAgentResult{}, err
	}
	bindings := s.projectRouterToolBindings(rootID, key)
	_, endTurn := bindings.BeginTurn(turn.TurnID, projectTurnHandlers(turn, s.projectTools.instrument(turn, req.Tools, s.Kanban)),
		func(callCtx context.Context, toolName string) error {
			return turn.ValidateToolCall(callCtx, toolName)
		})
	defer endTurn()
	tools := routerAgentToolSpecs(s.projectRouterToolHandles(rootID, key))
	policy := routerAgentToolPolicy(req.ToolPolicy)

	var text agenttypes.MessageText
	var usage *agenttypes.TokenUsage
	uc := &usecase.Service{Registry: s}
	planMode := false
	input.RootID = rootID
	input.RuntimeRootPath = workDir
	input.Key = key
	input.Agent = agentName
	input.Model = req.Model
	input.Effort = req.Effort
	if agentName == "codex" && turn.ContextKey == kanban.ProjectMainContextKey {
		input.FastService = s.projectFastService(req.FastService)
	}
	input.PlanMode = &planMode
	input.UserTimestamp = time.Now().UTC()
	input.ConfigDir = configDir
	input.Tools = tools
	input.TurnScopedTools = true
	input.ToolPolicy = policy
	input.OnUpdate = func(update agenttypes.Event) {
		turn.ObserveActivity()
		switch update.Type {
		case agenttypes.EventTypeRouterActivity:
			if phase, ok := update.Data.(agenttypes.RouterActivity); ok {
				turn.SetReplyActivity(phase)
			}
		case agenttypes.EventTypeThoughtChunk:
			if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok && chunk.ParentToolUseID == "" && chunk.TaskID == "" && (chunk.Start || chunk.Content != "") {
				turn.SetReplyActivity(agenttypes.RouterThinking)
			}
		case agenttypes.EventTypeToolCall, agenttypes.EventTypeToolUpdate:
			if call, ok := update.Data.(agenttypes.ToolCall); ok && call.Kind == agenttypes.ToolKindAskUser {
				if askUserToolStatusClosed(call.Status) {
					turn.SetReplyQuestion(call.CallID, false)
				} else if update.Type == agenttypes.EventTypeToolCall {
					turn.SetReplyQuestion(call.CallID, true)
				}
			}
		case agenttypes.EventTypeMessageCorrection:
			if c, ok := update.Data.(agenttypes.MessageCorrection); ok {
				text.Correct(c)
			}
		case agenttypes.EventTypeMessageChunk:
			if chunk, ok := update.Data.(agenttypes.MessageChunk); ok &&
				strings.TrimSpace(chunk.ParentToolUseID) == "" && strings.TrimSpace(chunk.TaskID) == "" {
				if chunk.Content != "" {
					turn.SetReplyActivity(agenttypes.RouterGenerating)
				}
				text.Append(chunk)
			}
		case agenttypes.EventTypeMessageDone:
			if done, ok := update.Data.(agenttypes.MessageDone); ok && done.ParentToolUseID == "" && done.TaskID == "" {
				turn.SetReplyActivity("")
				if done.TokenUsage != nil {
					usage = done.TokenUsage
				}
			}
		}
	}
	if turn.ContextKey == kanban.ProjectMainContextKey {
		if err := s.checkProjectSend(ctx, turn, req, &input); err != nil {
			return kanban.RouterAgentResult{}, kanban.ProjectSendRejected(fmt.Errorf("%w: %w", kanban.ErrRouterReadCapabilityUnverified, err), errors.Is(err, errProjectToolBinding))
		}
	}
	turn.MarkProjectSendStarted()
	if err := uc.SendMessage(ctx, input); err != nil {
		return kanban.RouterAgentResult{}, err
	}
	result := kanban.RouterAgentResult{
		SessionKey: key,
		FinalText:  text.String(),
		ConfigDir:  configDir,
		Cwd:        workDir,
		Meta: kanban.RouterTurnMeta{
			Model:      req.Model,
			PromptHash: req.PromptHash,
			FinalText:  text.String(),
		},
	}
	if usage != nil {
		result.Meta.UsageReported = true
		result.Meta.CacheReadTokens, result.Meta.CacheWriteTokens = usage.CacheReadTokens, usage.CacheWriteTokens
		result.Meta.PromptTokens = usage.InputTokens
		result.Meta.CompletionTokens = usage.OutputTokens
	}
	return result, nil
}

func (s *AppContext) ensureProjectContextSession(ctx context.Context, rootID string,
	turn *kanban.ProjectContextTurn, agentName, model string) (string, error) {
	key := strings.TrimSpace(turn.RuntimeSessionKey())
	if key == "" {
		return "", errors.New("project context turn requires a session key")
	}
	uc := &usecase.Service{Registry: s}
	if existing, _, err := uc.GetSession(ctx, usecase.GetSessionInput{RootID: rootID, Key: key}); err == nil && existing != nil {
		return key, nil
	}
	_, err := uc.CreateSession(ctx, usecase.CreateSessionInput{
		RootID: rootID,
		Input: session.CreateInput{
			Key:    key,
			Type:   session.TypeRouter,
			TaskID: strings.TrimSpace(turn.TaskID),
			Agent:  agentName,
			Model:  model,
			Name:   "项目调度",
		},
	})
	if err != nil {
		if existing, _, getErr := uc.GetSession(ctx, usecase.GetSessionInput{RootID: rootID, Key: key}); getErr == nil && existing != nil {
			return key, nil
		}
		return "", err
	}
	return key, nil
}

// projectContextDirs 给每个项目上下文独立 config/work 目录。目录名用 sha256
// 摘要，避免项目/上下文任意字符造成路径穿越或跨上下文共用工作目录。
func (s *AppContext) projectContextDirs(projectID, contextKey string) (configDir, workDir string, err error) {
	configDir, workDir, err = s.projectContextPaths(projectID, contextKey)
	if err != nil {
		return "", "", err
	}
	for _, dir := range []string{configDir, workDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", "", err
		}
	}
	return configDir, workDir, nil
}

func (s *AppContext) projectContextPaths(projectID, contextKey string) (configDir, workDir string, err error) {
	base := strings.TrimSpace(s.AccountDir)
	if base == "" {
		base = strings.TrimSpace(s.MetaRoot())
	}
	if base == "" {
		return "", "", errors.New("project context requires an account config directory")
	}
	projectToken := projectContextDirToken(projectID)
	contextToken := projectContextDirToken(contextKey)
	dir := filepath.Join(base, "router", "projects", projectToken, "contexts", contextToken)
	configDir = filepath.Join(dir, "claude")
	workDir = filepath.Join(dir, "work")
	return configDir, workDir, nil
}

func projectContextDirToken(value string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(value)))
	return hex.EncodeToString(sum[:8])
}
