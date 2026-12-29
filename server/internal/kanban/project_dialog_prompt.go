package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 2b：项目主对话的回合提示词构造与执行。
//
// 项目主对话直接复用 2a 的 ProjectContext (project-main) 和授权回合
// RunProjectContextTurn；不创建空 Task。业务开场只在首次出现，运行时重开后
// 只重建技术说明；其他时间线/来源的消息作为带来源背景，不复制成新指令。

type ProjectDialogPromptOptions struct {
	FirstTurn       bool
	LastTurnAt      time.Time
	IncludeOpening  bool
	Reopened        bool
	IncludeTechInfo bool
}

func projectDialogScopeKey(projectID, contextKey string) string {
	projectID = strings.TrimSpace(projectID)
	contextKey = strings.TrimSpace(contextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	return "project:" + projectID + ":" + contextKey
}

// BuildProjectDialogPromptEnvelope 把当前项目主对话消息构造成结构化回合封套。
// 当前消息的原文作为当前用户输入；其他来源/时间线的既有消息作为来源背景，
// 保留各自来源与顺序。当前消息若不是用户输入（例如来源背景），同样只作背景，
// 不冒充当前用户指令。prior 由调用方决定范围：正常续谈是游标之后的增量加仍未
// 答复的跨时间线原文，游标不可信时是完整历史（见 projectDialogPriorMessages）。
func BuildProjectDialogPromptEnvelope(msg ProjectDialogMessage, context ProjectContext, prior []ProjectDialogMessage, opts ProjectDialogPromptOptions) RouterPromptEnvelope {
	kind := RouterPromptKindUser
	if msg.Origin == ProjectDialogOriginEvent {
		kind = RouterPromptKindEvent
	}
	env := RouterPromptEnvelope{
		Version:      2,
		Kind:         kind,
		MessageID:    msg.ID,
		TurnID:       "dialog:" + msg.ID,
		ReplyID:      msg.ReplyID,
		ReplyToID:    msg.ReplyToID,
		Source:       msg.Source,
		Origin:       msg.Origin,
		Timeline:     msg.Timeline,
		Order:        msg.Sequence,
		CurrentScene: projectDialogScene(context),
	}
	if msg.Origin == ProjectDialogOriginUser || msg.Origin == "" {
		env.RawInput = msg.Body
		env.Attachments = msg.Attachments
	} else {
		env.Backgrounds = append(env.Backgrounds, RouterPromptBackground{
			Source: msg.Source, Origin: msg.Origin, Timeline: msg.Timeline,
			Ref: msg.ID, Order: msg.Sequence, Body: msg.Body,
		})
	}
	for _, prev := range prior {
		if prev.ID == msg.ID || (msg.Sequence > 0 && prev.Sequence > msg.Sequence) {
			continue
		}
		// 当前时间线的普通用户消息留在会话记忆里，不再复制进背景；跨时间线
		// 或非用户来源（系统、事件、来源背景）按来源和顺序显式关联。
		if prev.Origin == "" || prev.Origin == ProjectDialogOriginUser {
			if prev.Timeline == msg.Timeline {
				continue
			}
		}
		env.Backgrounds = append(env.Backgrounds, RouterPromptBackground{
			Source: prev.Source, Origin: prev.Origin, Timeline: prev.Timeline,
			Ref: prev.ID, Order: prev.Sequence, Body: prev.Body,
		})
	}
	if opts.IncludeOpening {
		env.BusinessOpening = fmt.Sprintf("【业务开场】这是项目 %s 的主对话业务开场（负责人 %s，上下文 %s）。\n业务开场只出现一次；技术重建单独给出。",
			context.ProjectID, context.OwnerID, context.ContextKey)
	}
	if opts.IncludeTechInfo {
		state := "首次建立"
		if opts.Reopened {
			state = "运行时重开：业务开场此前已提供，本轮只重建技术上下文"
		}
		env.TechnicalRebuild = fmt.Sprintf("【技术重建】上下文键 %s，会话键 %s，环境状态：%s。仅当前用户输入块含用户指令。事件回合可以没有用户输入。",
			context.ContextKey, context.SessionKey, state)
	}
	return env
}

func projectDialogScene(context ProjectContext) string {
	if strings.TrimSpace(context.ProjectID) == "" {
		return ""
	}
	return fmt.Sprintf("项目主对话上下文：project_id=%s context_key=%s owner=%s",
		context.ProjectID, context.ContextKey, context.OwnerID)
}

// ProjectDialogTurnPrompt 只读预览。执行时在上下文锁内重新渲染，成功后才确认开场。
func (s *Service) ProjectDialogTurnPrompt(ctx context.Context, msg ProjectDialogMessage) (RouterPromptEnvelope, string, error) {
	env, prompt, _, err := s.projectDialogTurnPrompt(ctx, msg)
	return env, prompt, err
}

func (s *Service) projectDialogTurnPrompt(ctx context.Context, msg ProjectDialogMessage) (RouterPromptEnvelope, string, int64, error) {
	if s == nil {
		return RouterPromptEnvelope{}, "", 0, errors.New("kanban service not initialized")
	}
	if strings.TrimSpace(msg.ProjectID) == "" || strings.TrimSpace(msg.RootID) == "" {
		return RouterPromptEnvelope{}, "", 0, errors.New("project dialog: message identity incomplete")
	}
	contextKey := strings.TrimSpace(msg.ContextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	context, found, err := s.ResolveProjectContext(ctx, msg.RootID, msg.ProjectID, contextKey)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	if !found {
		return RouterPromptEnvelope{}, "", 0, errors.New("project dialog: project context not found")
	}
	store, err := s.taskStore(msg.RootID)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	opened, _, err := projectDialogBusinessOpened(ctx, store, msg.RootID, msg.ProjectID, contextKey)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	var rec *RouterSessionRecord
	if opened {
		rec, err = s.RouterSessionForProjectContext(ctx, msg.RootID, msg.ProjectID, contextKey)
		if err != nil {
			return RouterPromptEnvelope{}, "", 0, err
		}
	}
	reopened := opened && (rec == nil || rec.Status != RouterSessionActive || rec.PromptHash != projectRouterPromptHash())
	var prior []ProjectDialogMessage
	if msg.Origin != ProjectDialogOriginEvent {
		prior, err = s.projectDialogPriorMessages(ctx, store, msg, contextKey, rec)
	}
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	prior = projectDialogLimitPriorEvents(prior)
	prior, err = projectTaskEventPriorProjection(ctx, store, context, prior)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	opts := ProjectDialogPromptOptions{FirstTurn: !opened, IncludeOpening: !opened && msg.Origin != ProjectDialogOriginEvent, Reopened: reopened, IncludeTechInfo: !opened || reopened || msg.Origin == ProjectDialogOriginEvent}
	env := BuildProjectDialogPromptEnvelope(msg, context, prior, opts)
	// A resumed Claude thread already holds the successful dialogue. Supply
	// unresolved inputs only; cold starts and isolated event turns need the handoff.
	resumed := msg.Origin == ProjectDialogOriginUser && opened && !reopened && rec != nil && rec.Agent == "claude" && s.ProjectRouterConfig(context.Ref).Normalized().Agent == "claude"
	continuity, watermark, err := projectDialogContinuity(ctx, store.db, msg, context, resumed)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	env.Backgrounds = append(env.Backgrounds, continuity...)
	handoff, err := projectDeferredEvents(ctx, store, context, msg)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	env.Backgrounds = append(env.Backgrounds, handoff...)
	env.CurrentScene += projectInstructionSelectionHint(ctx, store, msg)
	plan, err := store.ProjectPlan(ctx, context)
	if err != nil {
		return RouterPromptEnvelope{}, "", 0, err
	}
	if body := plan.background(); body != "" {
		env.Backgrounds = append(env.Backgrounds, RouterPromptBackground{Source: "project_plan", Origin: ProjectDialogOriginSourceBackground, Ref: fmt.Sprintf("%s/plan/%d", msg.ProjectID, plan.Version), Body: body})
	}
	if msg.Origin == ProjectDialogOriginUser && msg.Source == "workspace" && msg.Timeline == "project-main" {
		env.CurrentScene += `
当用户在对话中明确项目方向或调整计划时，在正常回复末尾追加以下独立结构化尾段，用于展示完整的当前目标、阶段和路线图；结合已有计划和对话，只填写已讨论内容，不推测。未明确方向时不要追加。它仅用于展示，不授权执行、路由或审批。格式必须为：
<project-workspace-plan>
{"goals":[{"title":"目标","status":"状态（可选）"}],"stages":[{"title":"阶段","status":"状态（可选）"}],"roadmap":"路线图"}
</project-workspace-plan>`
	}
	return env, RenderRouterPromptEnvelope(env), watermark, nil
}

// RunProjectDialogTurn 通过 2a 的项目上下文授权回合执行一条项目主对话消息。
// 项目主对话不创建空 Task；同一项目的用户回合和事件回合各自串行。
func (s *Service) RunProjectDialogTurn(ctx context.Context, msg ProjectDialogMessage, timeout time.Duration) (ProjectContextRunResult, error) {
	if s == nil {
		return ProjectContextRunResult{}, errors.New("kanban service not initialized")
	}
	contextKey := strings.TrimSpace(msg.ContextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	contextInfo, found, err := s.ResolveProjectContext(ctx, msg.RootID, msg.ProjectID, contextKey)
	if err != nil {
		return ProjectContextRunResult{}, err
	}
	if !found {
		return ProjectContextRunResult{}, errors.New("project dialog: project context not found")
	}
	rs := s.RouterServiceForRoot(msg.RootID)
	if rs == nil {
		return ProjectContextRunResult{}, ErrRouterUnavailable
	}
	return rs.runBoundDialogTurn(ctx, contextInfo, msg, timeout)
}

func (rs *RouterService) runBoundDialogTurn(ctx context.Context, contextInfo ProjectContext, msg ProjectDialogMessage, timeout time.Duration) (ProjectContextRunResult, error) {
	in := ProjectContextRunInput{
		RootID:     msg.RootID,
		Ref:        contextInfo.Ref,
		ContextKey: contextInfo.ContextKey,
		OwnerID:    contextInfo.OwnerID,
		TurnID:     "dialog:" + msg.ID,
		dialog:     &msg,
		Timeout:    timeout,
	}
	if opts := rs.projectDialogActionOptions(ctx, contextInfo, msg); opts != nil {
		in.ProjectAction = opts
	}
	return rs.RunProjectContextTurn(ctx, in)
}
