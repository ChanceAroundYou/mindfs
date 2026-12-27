package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func (s *AppContext) AddFileChangeListener(listener func(fs.FileChangeEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.fileChangeListeners = append(s.fileChangeListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) AddFileChangeBatchListener(listener func(fs.FileChangeBatchEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.fileChangeBatchListeners = append(s.fileChangeBatchListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) AddRelatedFileListener(listener func(fs.RelatedFileEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.relatedFileListeners = append(s.relatedFileListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) emitFileChange(change fs.FileChangeEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.FileChangeEvent){}, s.fileChangeListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) emitFileChangeBatch(change fs.FileChangeBatchEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.FileChangeBatchEvent){}, s.fileChangeBatchListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) emitRelatedFile(change fs.RelatedFileEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.RelatedFileEvent){}, s.relatedFileListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) BroadcastSessionMetaUpdated(rootID string, sess *session.Session) {
	if sess != nil && session.Hidden(sess.Type) {
		// Router / dispatch 会话是隐藏控制面：任何 spread 到会话列表的 WS 事件都不能带上它。
		return
	}
	if sess == nil {
		s.GetSessionStreamHub().BroadcastAll(WSResponse{Type: "session.meta.updated"})
		return
	}
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    "session.meta.updated",
		Payload: map[string]any{"root_id": rootID, "session": sessionMetaPayload(sess)},
	})
}

// sessionMetaPayload 组装 session.meta.updated 的会话片段。
//
// 抽成纯函数是为了让「哪些字段会随广播一起流到前端」可被单测直接钉住 —— 这里漏掉
// 一个字段，前端对应的 merge 分支就永远等不到更新（`work_dir` 正是这么漏的：
// 前端 realtimeWsSessionMeta 早就按 `typeof work_dir === "string"` 合并，服务端却从不发，
// 于是 repoint 换完目录、选中会话的 cwd 停在旧值，只有重开会话才变）。
func sessionMetaPayload(sess *session.Session) map[string]any {
	return map[string]any{
		"key":                 sess.Key,
		"type":                sess.Type,
		"parent_session_key":  sess.ParentSessionKey,
		"parent_tool_call_id": sess.ParentToolCallID,
		"source":              sess.Source,
		"task_id":             sess.TaskID,
		"name":                sess.Name,
		"agent":               session.InferAgentFromSession(sess),
		"model":               sess.Model,
		"mode":                session.InferModeFromSession(sess),
		"effort":              session.InferEffortFromSession(sess),
		"fast_service":        session.InferFastServiceFromSession(sess),
		"plan_mode":           sess.PlanMode,
		// work_dir 是运行时 cwd（空串 = 项目主 checkout）。repoint 后必须随广播下发，
		// 否则前端只更新 related_worktree 的徽标、cwd 本身不变。
		"work_dir":         sess.WorkDir,
		"related_worktree": sess.RelatedWorktree,
		"worktree_missing": sess.RelatedWorktree.WorktreeMissing(),
		"worktree_active":  relatedWorktreeActive(sess.RelatedWorktree),
		"aux_flags":        sess.Aux.AuxFlagsPayload(),
		"updated_at":       sess.UpdatedAt,
	}
}

// BroadcastSessionCreated 广播「新会话出现了」。
//
// 为什么必须单列一个事件、而不能靠 session.meta.updated 顶替：前者的前端 handler
// 会把新会话**补进列表快照**（loadMultiProjectSessionGroups / scheduleSessionListReload），
// 后者只更新 sessionCacheRef 里**已经存在**的条目。两者对「列表里还没有这个会话」的
// 场合表现完全不同——发 meta.updated 只会让已缓存的条目更新元信息。
//
// 谁会建出会话：前端 WS 建会话（ws.go handleChatMessage 那条，那条紧接着会发
// session.created 之外的事件）、看板/定时任务（AppContext.EnsureAgentSession、
// scheduled/tasks.go）——它们过去只发 meta.updated，于是「用户不在这个项目页时
// 看板建的会话」永远进不了对话列表（实测：任务 #5 的会话在库里、在 API 返回里、
// 就是不在列表里）。所以凡是建会话的路径都统一走这个函数。
func (s *AppContext) BroadcastSessionCreated(rootID string, sess *session.Session) {
	if s == nil || sess == nil || session.Hidden(sess.Type) {
		return
	}
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: "session.created",
		Payload: map[string]any{
			"root_id": rootID,
			"session": sessionListResponse(sess, s.ResolveCommandShell()),
		},
	})
}

func (s *AppContext) BroadcastAgentStatusChanged(agentName string) {
	agentName = strings.TrimSpace(agentName)
	if s == nil || agentName == "" || s.GetProber() == nil {
		return
	}
	status, ok := s.GetProber().GetStatus(agentName)
	if !ok {
		return
	}
	statuses := []agent.Status{status}
	if prefs := s.GetPreferences(); prefs != nil {
		statuses = prefs.ApplyAgentDefaults(statuses)
	}
	status = applyAgentAPIProviderCapabilities(statuses)[0]
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: "agent.status.changed",
		Payload: map[string]any{
			"name":                             status.Name,
			"protocol":                         status.Protocol,
			"installed":                        status.Installed,
			"available":                        status.Available,
			"version":                          status.Version,
			"error":                            status.Error,
			"last_probe":                       status.LastProbe,
			"current_model_id":                 status.CurrentModelID,
			"current_mode_id":                  status.CurrentModeID,
			"default_model_id":                 status.DefaultModelID,
			"default_model_source":             status.DefaultModelSource,
			"default_effort":                   status.DefaultEffort,
			"default_fast_service":             status.DefaultFastService,
			"supports_api_provider_switch":     status.SupportsAPIProviderSwitch,
			"supported_api_provider_protocols": status.SupportedAPIProviderProtocols,
			"supports_fast_service":            status.SupportsFastService,
			"efforts":                          status.Efforts,
			"models":                           status.Models,
			"modes":                            status.Modes,
			"models_error":                     status.ModelsError,
			"modes_error":                      status.ModesError,
			"commands":                         status.Commands,
			"commands_error":                   status.CommandsError,
		},
	})
}

// SetSessionPendingReply 置子会话/看板会话的 pending，返回该条目的回合 mindfs_id。
// 收尾时必须把同一个 id 交给 EndSessionTurn，否则清理退化成无条件清。
func (s *AppContext) SetSessionPendingReply(rootID, sessionKey, sessionTitle, mindfsID string) string {
	return s.GetSessionStreamHub().SetPendingReply(rootID, sessionKey, sessionTitle, mindfsID)
}

// BroadcastSessionUserMessageAt 广播用户消息并置该会话 pending，返回回合 mindfs_id。
// 与 SetSessionPendingReply 同理：返回的 id 是收尾时唯一能定位「这一轮」的凭据。
func (s *AppContext) BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, modelDisplayName, mode, effort, fastService string, planMode bool, content string, timestamp time.Time, userExchangeSeq int, userTurnID string, sender ...*session.ExchangeSender) string {
	s.ClearTaskAuxFlagsForSession(rootID, sessionKey)
	turnID := s.GetSessionStreamHub().BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, modelDisplayName, mode, effort, fastService, planMode, content, timestamp, userExchangeSeq, userTurnID, "", false, sender...)
	s.SetSessionTurnOrigin(rootID, sessionKey, turnID)
	return turnID
}

// SetSessionTurnOrigin 按会话元数据给**当前这一轮**补上「子代理 / 看板任务会话」身份。
// 所有置入用户留言 pending 的入口都必须调用它：ws 直连发送、HTTP 跨会话消息都
// 直接走 StreamHub 的置 pending 方法，绕过了 BroadcastSessionUserMessageAt 的补标。
func (s *AppContext) SetSessionTurnOrigin(rootID, sessionKey, turnID string) {
	subSession, taskSession := s.sessionTurnOrigin(rootID, sessionKey)
	s.GetSessionStreamHub().SetPendingTurnOrigin(sessionKey, turnID, subSession, taskSession)
}

// sessionTurnOrigin 只从会话元数据取身份：这是**续轮**也能拿到的真值。
// 首轮子代理 attach 另走 SetPendingReply；但从第二轮起所有消息都走
// BroadcastSessionUserMessageAt，那里只能靠这里的 DB 元数据补标。
func (s *AppContext) sessionTurnOrigin(rootID, sessionKey string) (bool, bool) {
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return false, false
	}
	meta, err := manager.GetMeta(context.Background(), sessionKey)
	if err != nil || meta == nil {
		return false, false
	}
	return strings.TrimSpace(meta.ParentSessionKey) != "", strings.TrimSpace(meta.TaskID) != ""
}

// MarkPendingCompletionSilent 把当前这一轮标成「完成不提醒」（见 StreamHub 同名方法）。
// turnID 必须是 BroadcastSessionUserMessageAt / SetSessionPendingReply 的返回值 ——
// 带身份才能保证标记落在本轮，不会把下一轮的提醒也关掉。
func (s *AppContext) MarkPendingCompletionSilent(rootID, sessionKey, turnID string) {
	s.GetSessionStreamHub().MarkPendingCompletionSilent(sessionKey, turnID)
}

func (s *AppContext) BroadcastSessionUpdate(rootID, sessionKey string, update agenttypes.Event) {
	s.broadcastSessionUpdateForExecution(rootID, sessionKey, "", update)
}

func (s *AppContext) broadcastSessionUpdateForExecution(rootID, sessionKey, executionID string, update agenttypes.Event) {
	event := updateToEvent(update)
	if event == nil {
		return
	}
	event.executionID = executionID
	s.updateSessionAwaitingFromEvent(rootID, sessionKey, event)
	s.updateTaskAuxFlagsFromEvent(rootID, sessionKey, event)
	s.notifyAskUserIfNeeded(rootID, sessionKey, event)
	s.markTurnAwaitingUserFromEvent(rootID, sessionKey, event)
	s.recordTaskQuestionFromEvent(rootID, sessionKey, event)
	// 输出水位（W3-1）：这个函数是所有 harness 帧的必经之路，也是唯一能证明
	// 「这一轮真的还在产出」的地方（会话探针只能证明进程还在回包）。
	s.noteSessionTurnOutput(rootID, sessionKey)
	s.GetSessionStreamHub().BroadcastSessionStream(rootID, sessionKey, event)
}

// markTurnAwaitingUserFromEvent wakes any request_id waiting on this session
// when an ask_user question arrives, so `session send --wait` returns
// status:awaiting_user with the question instead of blocking the whole slice.
func (s *AppContext) markTurnAwaitingUserFromEvent(rootID, sessionKey string, event *StreamEvent) {
	if s == nil || event == nil {
		return
	}
	toolCall, ok := event.Data.(agenttypes.ToolCall)
	if !ok || toolCall.Kind != agenttypes.ToolKindAskUser {
		return
	}
	if _, awaiting, ok := askUserStreamEvent(event); !ok || !awaiting {
		return
	}
	s.GetSessionStreamHub().MarkTurnAwaitingUser(rootID, sessionKey, askUserSummary(toolCall))
}

func (s *AppContext) BroadcastSessionError(rootID, sessionKey, message string) {
	s.UpdateTaskSessionErrorForSession(rootID, sessionKey, message)
	s.GetSessionStreamHub().BroadcastSessionStream(rootID, sessionKey, &StreamEvent{
		Type: "error",
		Data: map[string]string{"message": normalizeAgentErrorMessage(errors.New(message))},
	})
}

func (s *AppContext) BroadcastScheduledTaskDone(rootID, taskID, taskName, sessionKey, summary string) {
	s.notifyScheduled(rootID, taskID, taskName, sessionKey, summary, "", true)
}

func (s *AppContext) BroadcastScheduledTaskFailed(rootID, taskID, taskName, sessionKey, message string) {
	s.notifyScheduled(rootID, taskID, taskName, sessionKey, "", message, false)
}
