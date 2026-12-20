package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

// workflowTurnRequest is one prompt turn for a workflow Agent node. It is the
// test seam boundary: production fills it from the node profile and a real
// session, tests capture it and answer with a fake assistant text.
type workflowTurnRequest struct {
	// DeliveryID is stable across retries of a queued workflow comment; empty
	// keeps the ordinary per-send session behavior.
	DeliveryID      string
	RootID          string
	RuntimeRootPath string
	SessionKey      string
	SessionName     string
	Agent           string
	Model           string
	Mode            string
	Effort          string
	FastService     string
	PlanMode        bool
	Prompt          string
	// SilentCompletion 表示这一轮是任务的内部步骤：跑完只更新指示灯，不对外推
	// 「完成」提醒（桌面 Web Push、安卓后台提醒、Web 提示音都不响）。
	//
	// 只有 RunWorkflowNode 置位。用户在这条会话里留言后的问答（SendWorkflowComment）
	// 是给人看的答复，仍然提醒。
	SilentCompletion bool
	// RunflowNodeID 标记这一轮属于哪个节点（RunWorkflowNode / SendWorkflowComment
	// 置位）。它作为回合 owner 登记进会话层：共享会话上取消按 owner 钉住，
	// 兄弟节点的取消打不到这一轮（I-1）。
	RunflowNodeID   string
	SettlementOwner *kanban.RunflowNode
	// OnToolCall 让调用方观察本轮流式上报的工具调用（含状态变化）。结果转换
	// 用它数写操作，核对「声称完成」是否有事实支撑；可为 nil。
	OnToolCall func(agenttypes.ToolCall)
}

// workflowNodeProfile returns the node's resolved agent selection. prepare
// already applied the tiers (node params.model > workflow defaults.model >
// harness default) and stored the result on exec.Profile; callers that build a
// WorkflowNodeExecution by hand never ran prepare, so fall back to the node
// params alone rather than silently dropping the node's own model.
func workflowNodeProfile(exec kanban.WorkflowNodeExecution) kanban.WorkflowNodeAgentProfile {
	if exec.Profile != (kanban.WorkflowNodeAgentProfile{}) {
		return exec.Profile
	}
	return kanban.WorkflowNodeAgentProfileOf(exec.Node)
}

// EnsureWorkflowNodeSession resolves D2 session reuse for one workflow node.
// It never synthesizes a StageRun; the session is the execution medium only.
func (s *AppContext) EnsureWorkflowNodeSession(ctx context.Context, exec kanban.WorkflowNodeExecution) (string, error) {
	if strings.TrimSpace(exec.RootID) == "" {
		return "", errors.New("root_id required")
	}
	if strings.TrimSpace(exec.Task.ID) == "" {
		return "", errors.New("task id required")
	}
	uc := &usecase.Service{Registry: s}
	reusable := func(key string) bool {
		key = strings.TrimSpace(key)
		if key == "" {
			return false
		}
		existing, _, err := uc.GetSession(ctx, usecase.GetSessionInput{RootID: exec.RootID, Key: key})
		return err == nil && existing != nil
	}
	// 显式 session_id 绑定解析到既有会话；会话不存在时显式拒绝——坏绑定
	// 不是静默新建会话的理由。
	if bound := strings.TrimSpace(exec.BoundSessionKey); bound != "" {
		if !reusable(bound) {
			return "", fmt.Errorf("session_id 绑定指向不存在的会话：%s", bound)
		}
		return bound, nil
	}
	policy := strings.TrimSpace(exec.SessionPolicy)
	if policy == "" {
		policy = kanban.WorkflowNodeSessionPolicy(exec.Node)
	}
	switch policy {
	case kanban.SessionReuseTaskMain:
		// D2: task_main is the only policy that deliberately joins the task's
		// main conversation; everything else must stay node-scoped.
		if reusable(exec.Task.MainSessionKey) {
			return strings.TrimSpace(exec.Task.MainSessionKey), nil
		}
	case kanban.SessionReuseSameStage:
		if reusable(exec.ReuseSessionKey) {
			return strings.TrimSpace(exec.ReuseSessionKey), nil
		}
		if reusable(exec.RunflowNode.SessionKey) {
			return strings.TrimSpace(exec.RunflowNode.SessionKey), nil
		}
	case kanban.SessionReuseAlwaysNew:
		// Explicitly never reuse.
	case kanban.SessionReuseRun:
		// 2026-11-20 起的默认：一轮 Run 一条会话。Run 已绑定的会话优先；没有
		// 时回落到这个 RunflowNode 自己已绑定的会话 —— 升级前创建的 Run 没有共享
		// 会话，恢复中的节点必须继续它原来那段对话，而不是被切到新对话。
		if reusable(exec.RunSessionKey) {
			return strings.TrimSpace(exec.RunSessionKey), nil
		}
		if reusable(exec.RunflowNode.SessionKey) {
			return strings.TrimSpace(exec.RunflowNode.SessionKey), nil
		}
	default: // per_node
		// A persisted RunflowNode session means this is a resume/re-claim, not a
		// fresh attempt; continue the conversation it already started.
		if reusable(exec.RunflowNode.SessionKey) {
			return strings.TrimSpace(exec.RunflowNode.SessionKey), nil
		}
	}
	profile := workflowNodeProfile(exec)
	base := kanban.TaskSessionName(strings.TrimSpace(exec.Task.Name), exec.Task.TaskNumber)
	if base == "" {
		base = strings.TrimSpace(exec.Task.TaskTemplateName)
	}
	if base == "" {
		base = strings.TrimSpace(exec.Node.Name)
	}
	if base == "" {
		base = strings.TrimSpace(exec.Node.ID)
	}
	if base == "" {
		base = usecase.BuildFallbackSessionName(exec.Prompt)
	}
	// 同一条任务每轮都会新建 worker 会话，名字只取任务名+编号会让它们在会话列表
	// 里完全一样。把节点名、重试/循环标记与触发这轮的用户留言拼进后缀，轮次之间
	// 才分得开。
	name := kanban.WorkflowNodeSessionName(base, exec.Node.Name, exec.UserInput, exec.RunflowNode)
	if policy == kanban.SessionReuseRun {
		// 共享会话不属于某个节点：名字里不出现节点名，只带这轮留言的片段。
		name = kanban.RunflowSessionName(base, exec.UserInput)
	}
	created, err := uc.CreateSession(ctx, usecase.CreateSessionInput{
		RootID: exec.RootID,
		Input: session.CreateInput{
			Type:     session.TypeChat,
			Agent:    profile.Agent,
			Model:    profile.Model,
			PlanMode: profile.PlanMode,
			Name:     name,
			TaskID:   exec.Task.ID,
		},
	})
	if err != nil {
		return "", err
	}
	s.BroadcastSessionMetaUpdated(exec.RootID, created)
	s.BroadcastSessionCreated(exec.RootID, created)
	return created.Key, nil
}

// RunWorkflowNode runs the node's turn and hands its natural-language reply to
// the Router's result normalizer.
//
// The worker is not asked to emit a machine-readable envelope. A transport
// error (send failed) is returned as error. A completed turn is normalized to
// outcome/summary by the Router layer; an empty reply becomes silent so the
// driver parks as waiting_user instead of guessing success.
func (s *AppContext) RunWorkflowNode(ctx context.Context, exec kanban.WorkflowNodeExecution) (kanban.WorkflowNodeResult, error) {
	if strings.TrimSpace(exec.RootID) == "" {
		return kanban.WorkflowNodeResult{}, errors.New("root_id required")
	}
	if strings.TrimSpace(exec.RunflowNode.SessionKey) == "" {
		return kanban.WorkflowNodeResult{}, errors.New("session_key required")
	}
	if strings.TrimSpace(exec.Prompt) == "" {
		return kanban.WorkflowNodeResult{}, errors.New("agent prompt required")
	}
	profile := workflowNodeProfile(exec)
	started := time.Now().UTC()
	req := workflowTurnRequest{
		RootID:           exec.RootID,
		RuntimeRootPath:  exec.RuntimeRootPath,
		SessionKey:       strings.TrimSpace(exec.RunflowNode.SessionKey),
		SessionName:      s.sessionTitle(exec.RootID, exec.RunflowNode.SessionKey),
		Agent:            profile.Agent,
		Model:            profile.Model,
		Mode:             profile.Mode,
		Effort:           profile.Effort,
		FastService:      normalizeFastServiceValue(profile.FastService),
		PlanMode:         profile.PlanMode,
		Prompt:           exec.Prompt,
		SilentCompletion: true,
		RunflowNodeID:    strings.TrimSpace(exec.RunflowNode.ID),
		SettlementOwner:  &exec.RunflowNode,
	}
	// 写操作证据只从本轮流式工具事件里数（不看转录正文）：修复轮产出的 done
	// 要靠它核对「说做完了」与「真写过」是否一致。
	var writes workflowWriteCounter
	req.OnToolCall = writes.observe
	text, err := s.runWorkflowTurn(ctx, req)
	finished := time.Now().UTC()
	if err != nil {
		return kanban.WorkflowNodeResult{
			Outcome:    kanban.WorkflowNodeUnknown,
			SessionKey: req.SessionKey,
			Reason:     err.Error(),
			StartedAt:  started,
			FinishedAt: finished,
		}, err
	}
	result := s.normalizeWorkflowNodeOutput(ctx, exec, text, writes.writes())
	result.SessionKey = req.SessionKey
	result.StartedAt = started
	result.FinishedAt = finished
	return result, nil
}

// SendWorkflowComment delivers a queued user comment as a normal continuation
// turn. Unlike RunWorkflowNode it does not normalize the assistant text into a
// workflow result: the user is talking to the session, not asking the node for
// a work outcome.
func (s *AppContext) SendWorkflowComment(ctx context.Context, exec kanban.WorkflowNodeExecution, message string) error {
	if strings.TrimSpace(exec.RootID) == "" {
		return errors.New("root_id required")
	}
	if strings.TrimSpace(exec.RunflowNode.SessionKey) == "" {
		return errors.New("session_key required")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return errors.New("comment message required")
	}
	// The comment is a continuation turn in the node's session, so it must run
	// with the same agent profile as the node. Omitting it makes the turn layer
	// reject the send as "agent required" and the comment silently degrades into
	// a delivery-failed line.
	profile := workflowNodeProfile(exec)
	req := workflowTurnRequest{
		RootID:          exec.RootID,
		RuntimeRootPath: exec.RuntimeRootPath,
		SessionKey:      strings.TrimSpace(exec.RunflowNode.SessionKey),
		SessionName:     s.sessionTitle(exec.RootID, exec.RunflowNode.SessionKey),
		DeliveryID:      strings.TrimSpace(exec.DeliveryID),
		Agent:           profile.Agent,
		Model:           profile.Model,
		Mode:            profile.Mode,
		Effort:          profile.Effort,
		FastService:     normalizeFastServiceValue(profile.FastService),
		PlanMode:        profile.PlanMode,
		Prompt:          message,
		RunflowNodeID:   strings.TrimSpace(exec.RunflowNode.ID),
		SettlementOwner: &exec.RunflowNode,
	}
	_, err := s.runWorkflowTurn(ctx, req)
	return err
}

// CancelWorkflowNode is the bounded-cancel seam used by CancelRunflow. A
// RunflowNode that never bound a session has not sent anything, so there is no turn
// to cancel; every other case asks the session layer to cancel the active turn.
// The workflow driver owns the timeout; this adapter must not block forever.
func (s *AppContext) CancelWorkflowNode(ctx context.Context, rootID string, runflowNode kanban.RunflowNode) error {
	key := strings.TrimSpace(runflowNode.SessionKey)
	if key == "" {
		return nil
	}
	uc := &usecase.Service{Registry: s}
	return uc.CancelSessionTurn(ctx, workflowNodeCancelInput(rootID, runflowNode))
}

// workflowNodeCancelInput 把节点取消钉到它自己的回合上：共享会话上「此刻活跃的
// 那一轮」可能属于兄弟 RunflowNode，按会话取消会误伤它（I-1）。TargetOwner 与
// 回合登记时的 owner 对不上会被会话层按 stale 丢弃。
func workflowNodeCancelInput(rootID string, runflowNode kanban.RunflowNode) usecase.CancelSessionTurnInput {
	return usecase.CancelSessionTurnInput{
		RootID:      strings.TrimSpace(rootID),
		Key:         strings.TrimSpace(runflowNode.SessionKey),
		TargetOwner: strings.TrimSpace(runflowNode.ID),
	}
}

// CancelTaskSessionTurn 是「终止」用的会话打断口：把任务主会话里正在跑的回合
// 停掉。与 CancelWorkflowNode 走同一个 usecase 端口，区别只是调用方是操作员
// 动作而不是工作流收尾。会话层自带超时，这里不额外包一层。
func (s *AppContext) CancelTaskSessionTurn(ctx context.Context, rootID, sessionKey string) error {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return nil
	}
	uc := &usecase.Service{Registry: s}
	return uc.CancelSessionTurn(ctx, usecase.CancelSessionTurnInput{
		RootID: strings.TrimSpace(rootID),
		Key:    key,
	})
}

type workflowSessionID struct{ root, key string }

// Node executions and queued messages use the same session. Drop idle entries
// on release; waiters must still compete for ownership after waking up.
func (s *AppContext) acquireWorkflowSession(ctx context.Context, id workflowSessionID) (func(), error) {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		owner, loaded := s.workflowSessions.LoadOrStore(id, done)
		if !loaded {
			return func() { s.workflowSessions.Delete(id); close(done) }, nil
		}
		select {
		case <-owner.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *AppContext) runWorkflowTurn(ctx context.Context, req workflowTurnRequest) (string, error) {
	if key := strings.TrimSpace(req.SessionKey); key != "" {
		release, err := s.acquireWorkflowSession(ctx, workflowSessionID{strings.TrimSpace(req.RootID), key})
		if err != nil {
			return "", err
		}
		defer release()
	}
	if s.workflowTurnOverride != nil {
		return s.workflowTurnOverride(ctx, req)
	}
	return s.executeWorkflowTurn(ctx, req)
}

// executeWorkflowTurn mirrors the turn lifecycle in RunAgentStage (same
// pending/turn-identity discipline) but has no legacy stage marker matching:
// workflow outcomes come from the JSON envelope, not stage tags.
func (s *AppContext) executeWorkflowTurn(ctx context.Context, req workflowTurnRequest) (string, error) {
	uc := &usecase.Service{Registry: s}
	sessionKey := req.SessionKey
	sessionName := req.SessionName
	updateTracker := newTurnUpdateTracker()
	userTimestamp := time.Now().UTC()
	planMode := req.PlanMode

	var assistantText string
	var subSessionKeys []string
	var subMu sync.Mutex
	var turnMu sync.Mutex
	turnIDs := map[string]string{}

	defer func() {
		turnMu.Lock()
		mainID := turnIDs[sessionKey]
		subs := append([]string(nil), subSessionKeys...)
		subIDs := make(map[string]string, len(subs))
		for _, k := range subs {
			subIDs[k] = turnIDs[k]
		}
		turnMu.Unlock()
		s.endSessionTurn(req.RootID, sessionKey, "", mainID, req.SettlementOwner)
		for _, subKey := range subs {
			s.EndSessionTurn(req.RootID, subKey, "", subIDs[subKey])
		}
	}()

	err := uc.SendMessage(ctx, usecase.SendMessageInput{
		RootID:          req.RootID,
		RuntimeRootPath: req.RuntimeRootPath,
		Router:          s.Kanban,
		Key:             sessionKey,
		DeliveryID:      req.DeliveryID,
		Agent:           req.Agent,
		Model:           req.Model,
		Mode:            req.Mode,
		Effort:          req.Effort,
		FastService:     req.FastService,
		PlanMode:        &planMode,
		Content:         req.Prompt,
		TurnOwner:       req.RunflowNodeID,
		UserTimestamp:   userTimestamp,
		OnStart: func(start usecase.MessageStart) {
			id := s.BroadcastSessionUserMessageAt(req.RootID, sessionKey, session.TypeChat, sessionName, req.Agent, start.Model, start.ModelDisplayName, start.Mode, start.Effort, start.FastService, planMode, req.Prompt, userTimestamp, start.UserExchangeSeq, start.MindFSID)
			turnMu.Lock()
			turnIDs[sessionKey] = id
			turnMu.Unlock()
			if req.SilentCompletion {
				// 必须在置入 pending 之后立刻标：收尾时 notifySessionDone / 完成账本都读这一位。
				s.MarkPendingCompletionSilent(req.RootID, sessionKey, id)
			}
		},
		OnUpdate: func(update agenttypes.Event) {
			updateTracker.Begin()
			defer updateTracker.End()
			if update.Type == agenttypes.EventTypeMessageChunk {
				if chunk, ok := update.Data.(agenttypes.MessageChunk); ok &&
					strings.TrimSpace(chunk.ParentToolUseID) == "" && strings.TrimSpace(chunk.TaskID) == "" {
					// 正文按字节原样累积：分隔空行由渲染层处理，落盘与聊天流同源。
					assistantText += chunk.Content
				}
			}
			if req.OnToolCall != nil &&
				(update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate) {
				if call, ok := update.Data.(agenttypes.ToolCall); ok {
					req.OnToolCall(call)
				}
			}
			s.BroadcastSessionUpdate(req.RootID, sessionKey, update)
		},
		OnSubSessionCreated: func(created *session.Session) {
			s.BroadcastSessionMetaUpdated(req.RootID, created)
		},
		OnSubAgentAttached: func(child *session.Session, turnID string) {
			if child == nil || turnID == "" {
				return
			}
			id := s.SetSessionPendingReply(req.RootID, child.Key, child.Name, turnID)
			turnMu.Lock()
			turnIDs[child.Key] = id
			subMu.Lock()
			subSessionKeys = append(subSessionKeys, child.Key)
			subMu.Unlock()
			turnMu.Unlock()
		},
		OnSubAgentTurnFinished: func(sessionKey, id string) {
			if sessionKey == "" || id == "" {
				return
			}
			s.EndSessionTurn(req.RootID, sessionKey, "", id)
		},
		OnSubSessionUpdate: func(sessionKey string, update agenttypes.Event) {
			updateTracker.Begin()
			defer updateTracker.End()
			s.BroadcastSessionUpdate(req.RootID, sessionKey, update)
			if update.Type == agenttypes.EventTypeMessageDone {
				turnMu.Lock()
				id := turnIDs[sessionKey]
				turnMu.Unlock()
				s.EndSessionTurn(req.RootID, sessionKey, "", id)
			}
		},
	})
	if err != nil {
		s.BroadcastSessionError(req.RootID, sessionKey, err.Error())
	}
	if ok := updateTracker.WaitIdle(ctx, sessionDoneSettleWindow, sessionDoneMaxWait); !ok {
		log.Printf("[workflow] session.done.wait_timeout root=%s session=%s node=%s", req.RootID, sessionKey, req.SessionName)
	}
	if err != nil {
		return "", err
	}
	return assistantText, nil
}
