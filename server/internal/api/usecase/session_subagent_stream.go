package usecase

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

func (s *Service) ensureSubagentSessions(ctx context.Context, in subagentSessionInput) {
	if in.Parent == nil || in.Pool == nil || in.Manager == nil {
		return
	}
	for _, receiverThreadID := range subagentReceiverThreadIDs(in.ToolCall) {
		receiverThreadID = strings.TrimSpace(receiverThreadID)
		if receiverThreadID == "" {
			continue
		}
		child, err := s.ensureSubagentSession(ctx, in, receiverThreadID)
		if err != nil {
			log.Printf("[subagent] session.ensure.error root=%s parent=%s receiver=%s err=%v", in.RootID, in.Parent.Key, receiverThreadID, err)
			continue
		}
		if child == nil || subagentToolCallFinished(in.ToolCall) {
			// 收尾事件照样落子会话行（补记历史上没见过的子代理），但不再订阅：
			// 订阅是给还在跑的子线程用的，对已结束的线程只会空转。
			continue
		}
		s.startSubagentSubscription(in, child, receiverThreadID)
	}
}

// subagentReceiverThreadIDs 返回这次工具事件里应该挂进会话树的子线程。
//
// codex 0.172 把 spawnAgent 从 collabAgentToolCall 里拿掉了：父线程只剩
// tool=wait 且 receiverThreadIds 为空，子代理改由 subAgentActivity 下发，
// agentThreadId 才是真正的子线程 id。两条来源都要认，否则 live 派发链
// 对 codex 子代理整体失效。
func subagentReceiverThreadIDs(toolCall agenttypes.ToolCall) []string {
	switch strings.TrimSpace(toolCall.RawType) {
	case "collabToolCall":
		return stringSliceMeta(toolCall.Meta, "receiverThreadIds")
	case "subAgentActivity":
		if id := strings.TrimSpace(stringMeta(toolCall.Meta, "agentThreadId")); id != "" {
			return []string{id}
		}
	}
	return nil
}

func subagentToolCallFinished(toolCall agenttypes.ToolCall) bool {
	switch strings.ToLower(strings.TrimSpace(toolCall.Status)) {
	case "complete", "completed", "success", "failed", "error", "cancelled", "interrupted":
		return true
	}
	return false
}

func (s *Service) ensureSubagentSession(ctx context.Context, in subagentSessionInput, receiverThreadID string) (*session.Session, error) {
	if existing, err := in.Manager.FindAgentBindingByAgentSession(ctx, in.Agent, receiverThreadID); err != nil {
		return nil, err
	} else if existing != nil {
		child, err := in.Manager.Get(ctx, existing.SessionKey, 0)
		if err != nil || child == nil || child.ParentSessionKey != in.Parent.Key {
			return nil, err
		}
		// 首条活动可能不带模型，等该子线程明确上报后再修正已有绑定。
		if model := stringMeta(in.ToolCall.Meta, "model"); model != "" && child.Model != model && in.ToolCall.RawType == "subAgentActivity" {
			if err := in.Manager.UpdateModel(ctx, child, model); err != nil {
				return nil, err
			}
			child.Model = model
		}
		return child, nil
	}
	child, err := in.Manager.Create(ctx, session.CreateInput{
		Type:             session.TypeChat,
		ParentSessionKey: in.Parent.Key,
		ParentToolCallID: in.ToolCall.CallID,
		Agent:            in.Agent,
		Model:            stringMeta(in.ToolCall.Meta, "model"),
		PlanMode:         false,
		Name:             subagentSessionName(in.ToolCall, receiverThreadID),
	})
	if err != nil {
		return nil, err
	}
	if err := in.Manager.UpsertAgentBinding(ctx, session.AgentBinding{
		SessionKey:     child.Key,
		Agent:          in.Agent,
		AgentSessionID: receiverThreadID,
	}); err != nil {
		return nil, err
	}
	if in.OnCreated != nil {
		in.OnCreated(child)
	}
	return child, nil
}

func (s *Service) startSubagentSubscription(in subagentSessionInput, child *session.Session, receiverThreadID string) {
	key := in.RootID + ":" + child.Key + ":" + receiverThreadID
	if _, loaded := activeSubagentSubscriptions.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	go func() {
		// A completion handler can immediately start the next subscription.
		// Release the old turn and its deduplication key before notifying it.
		var turnID string
		defer func() {
			activeSubagentSubscriptions.Delete(key)
			if turnID != "" && in.OnSubAgentTurnFinished != nil {
				in.OnSubAgentTurnFinished(child.Key, turnID)
			}
		}()
		ctx, cancel := context.WithCancel(in.Pool.Context())
		activeTurnID := registerActiveTurn(in.RootID, child.Key, cancel, "")
		defer unregisterActiveTurn(in.RootID, child.Key, activeTurnID)
		defer cancel()
		in.Model = child.Model
		in.Effort = stringMeta(in.ToolCall.Meta, "reasoningEffort")
		in.FastService = stringMeta(in.ToolCall.Meta, "fastService")
		var runtime agenttypes.Session
		useKey := child.Key
		if parent, ok := in.ParentRuntime.(interface {
			SubagentObserver(threadID, model, effort string) agenttypes.Session
		}); ok {
			// 子线程属于父会话的 app-server。另起进程无法订阅已加载的 v2 子代理。
			useKey = in.Parent.Key
			runtime = parent.SubagentObserver(receiverThreadID, in.Model, in.Effort)
		} else {
			var err error
			runtime, err = in.Pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
				SessionKey: agentPoolSessionKey(child.Key, in.Agent), AgentName: in.Agent,
				Model: in.Model, Mode: in.Mode, Effort: in.Effort, FastService: in.FastService,
				RootPath: in.RootAbs, AgentSessionID: receiverThreadID, AgentCtxSeq: child.AgentCtxSeq[in.Agent],
			})
			if err != nil {
				log.Printf("[subagent] subscription.open.error root=%s session=%s receiver=%s err=%v", in.RootID, child.Key, receiverThreadID, err)
				return
			}
		}
		finishUse := in.Pool.BeginSessionUse(agentPoolSessionKey(useKey, in.Agent))
		defer finishUse()
		setActiveTurnSession(in.RootID, child.Key, runtime)
		subscriber, ok := runtime.(agenttypes.ThreadEventSubscriber)
		if !ok {
			log.Printf("[subagent] subscription.unsupported root=%s session=%s receiver=%s", in.RootID, child.Key, receiverThreadID)
			return
		}
		// receiver-thread 子会话与 Claude 合成子代理走同一张 pending 真相表：
		// 不登记的话服务端永远报 idle，前端只能按流事件本地点亮，5 秒轮询又按服务端
		// 真相把它抹掉 —— 同一轮里灯以轮询周期闪烁（事件回合 vs 用户回合互相覆盖）。
		turnID = subagentTurnID(child, activeTurnID)
		if in.OnSubAgentAttached != nil {
			in.OnSubAgentAttached(child, turnID)
		}
		markDone := attachBackgroundSessionUpdates(ctx, in, child, runtime)
		if err := subscriber.SubscribeThreadEvents(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[subagent] subscription.error root=%s session=%s receiver=%s err=%v", in.RootID, child.Key, receiverThreadID, err)
		}
		markDone()
	}()
}

func attachBackgroundSessionUpdates(ctx context.Context, in subagentSessionInput, child *session.Session, runtime agenttypes.Session) func() {
	var responseText string
	var responseParts agenttypes.MessageText
	// 子会话是三条服务端发起的轮次路径之一（方案 C2）：它没有 user 行
	// （子会话的转录就是子代理自己的），所以 TurnSeq 留 0，只 mint mindfs_id。
	// 一个订阅 = 一条助手行 = 一轮；mindfs_id 在分配真实 seq 时 mint。
	auxBuffer := make([]session.ExchangeAux, 0, 8)
	var thoughtBuffer strings.Builder
	var doneMu sync.Mutex
	doneSent := false
	currentThoughtID := ""
	thoughtOffset := 0
	thoughtStarted := false
	flushThought := func() {
		thought := thoughtBuffer.String()
		if strings.TrimSpace(thought) == "" {
			thoughtBuffer.Reset()
			currentThoughtID = ""
			return
		}
		thoughtID := currentThoughtID
		thoughtBuffer.Reset()
		currentThoughtID = ""
		thoughtStarted = false
		auxBuffer = append(auxBuffer, session.ExchangeAux{
			Line:      currentAssistantLine(responseText[:thoughtOffset]),
			Offset:    thoughtOffset,
			OffsetSet: true,
			Thought:   thought,
			ThoughtID: thoughtID,
		})
	}
	finish := func(emit bool) {
		doneMu.Lock()
		if doneSent {
			doneMu.Unlock()
			return
		}
		doneSent = true
		doneMu.Unlock()
		// 终帧先挂成 defer：它必须**无论落盘成败**都发出去。落盘失败时早退会把
		// 灯永久留在"在回复"上，而用户看到的是"卡死"——比丢一段正文更难查。
		if emit && in.OnUpdate != nil {
			defer in.OnUpdate(child.Key, agenttypes.Event{Type: agenttypes.EventTypeMessageDone, Data: agenttypes.MessageDone{}})
		}
		ctx = session.WithExchangeSource(ctx, session.ExchangeSourceLive)
		defer in.Manager.ClearPendingExchangeAux(context.Background(), child.Key)
		// 落盘一律走**脱离订阅取消**的上下文。子代理订阅上下文是从父回合 turnCtx
		// 派生的（session_subagents.go:189），父回合一结束它就被掐 —— 而 FinishAll
		// 正是 defer 在父回合尾部跑的。用订阅上下文落盘会整段撞上 context canceled：
		// 正文/aux/块表写不进去，而 finish 对这些失败只 log 不返回，丢失是静默的
		// （线上形态：[subagent] persist.blocks.error err=context canceled）。
		// ClearPendingExchangeAux 早就用 Background 了，这里补齐其余四处。
		// 只影响"写不写得进 DB"，不影响订阅本身什么时候断。
		persistCtx := session.WithExchangeSource(context.Background(), session.ExchangeSourceLive)
		flushThought()
		// 订阅失败或只收到结束帧时仍要清灯，但不能落下一条没有内容的回复。
		if in.ParentRuntime != nil && strings.TrimSpace(responseText) == "" && len(auxBuffer) == 0 {
			return
		}
		if in.ClaudeRef != nil {
			in.resolveChildModel(persistCtx, child)
		}
		var subTurnID string
		subAgentSeq, err := in.Manager.AddExchangeForAgentAtWithIdentityFactory(
			persistCtx, child, "agent", responseText, in.Agent, in.Mode, in.Effort, in.FastService, time.Time{},
			func(seq int) session.ExchangeIdentity {
				subTurnID = newMindFSID("", fmt.Sprintf("%s|agent|%d", child.Key, seq))
				return session.ExchangeIdentity{MindFSID: subTurnID}
			},
		)
		if err != nil {
			log.Printf("[subagent] persist.agent.error root=%s session=%s err=%v", in.RootID, child.Key, err)
			return
		}
		subAux := dedupeExchangeAuxBuffer(auxBuffer)
		for i := range subAux {
			subAux[i].Seq = subAgentSeq
			subAux[i] = hydratePendingToolCallAux(persistCtx, in.Manager, child.Key, subAux[i])
			if err := in.Manager.AddExchangeAux(persistCtx, child.Key, subAux[i]); err != nil {
				log.Printf("[subagent] persist.aux.error root=%s session=%s err=%v", in.RootID, child.Key, err)
				return
			}
		}
		// 双写块流（方案 S2a）。子代理块带 parentToolUseId / taskId / subagentType（D16）由
		// aux 的既有归属字段承载，S2c 接线；这里先保证正文不丢。
		if err := persistTurnBlocks(persistCtx, in.Manager, child.Key, subAgentSeq, subTurnID, responseText, subAux); err != nil {
			log.Printf("[subagent] persist.blocks.error root=%s session=%s seq=%d err=%v", in.RootID, child.Key, subAgentSeq, err)
		}
		if err := in.Manager.UpdateAgentState(persistCtx, child, in.Agent, contextLineCount(child.Exchanges), runtime.SessionID()); err != nil {
			log.Printf("[subagent] persist.agent_state.error root=%s session=%s err=%v", in.RootID, child.Key, err)
		}
	}
	runtime.OnUpdate(func(update agenttypes.Event) {
		switch update.Type {
		case agenttypes.EventTypeThoughtChunk:
			if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok {
				if chunk.Start {
					if !thoughtStarted {
						thoughtOffset = len(responseText)
						thoughtStarted = true
					}
					return
				}
				if chunk.Content == "" {
					break
				}
				if currentThoughtID == "" {
					currentThoughtID = "thought-" + randomHex(8)
					if !thoughtStarted {
						thoughtOffset = len(responseText)
						thoughtStarted = true
					}
				}
				chunk.ID = currentThoughtID
				update.Data = chunk
				thoughtBuffer.WriteString(chunk.Content)
			}
		case agenttypes.EventTypeToolCall, agenttypes.EventTypeToolUpdate, agenttypes.EventTypeTodoUpdate, agenttypes.EventTypePlanUpdate, agenttypes.EventTypeCompact, agenttypes.EventTypeMessageChunk, agenttypes.EventTypeMessageDone:
			flushThought()
		}
		clientUpdate := compactAgentUpdate(update)
		if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
			if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
				if shouldPersistToolCallAux(toolCall) && toolCallHasDisplayContent(toolCall) {
					toolCallCopy := toolCall
					auxBuffer = append(auxBuffer, session.ExchangeAux{
						Line:   currentAssistantLine(responseText),
						Offset: len(responseText), OffsetSet: true,
						ToolCall: &toolCallCopy,
					})
					_ = in.Manager.UpsertPendingExchangeAux(context.Background(), child.Key, session.ExchangeAux{ToolCall: &toolCallCopy})
				}
			}
		}
		if update.Type == agenttypes.EventTypePlanUpdate {
			if plan, ok := update.Data.(agenttypes.PlanUpdate); ok && strings.TrimSpace(plan.Content) != "" {
				planCopy := plan
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Line:   currentAssistantLine(responseText),
					Offset: len(responseText), OffsetSet: true,
					Plan: &planCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeTodoUpdate {
			if todo, ok := update.Data.(agenttypes.TodoUpdate); ok && len(todo.Items) > 0 {
				todoCopy := todo
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Line:   currentAssistantLine(responseText),
					Offset: len(responseText), OffsetSet: true,
					Todo: &todoCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeCompact {
			if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
				compactCopy := compact
				auxBuffer = append(auxBuffer, session.ExchangeAux{
					Line:   currentAssistantLine(responseText),
					Offset: len(responseText), OffsetSet: true,
					Compact: &compactCopy,
				})
			}
		}
		if update.Type == agenttypes.EventTypeMessageChunk {
			if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
				// 与主会话一致：正文按字节原样累积，分隔空行由渲染层处理。
				responseText += chunk.Content
				responseParts.Append(chunk)
			}
		} else if update.Type == agenttypes.EventTypeMessageCorrection {
			correction, ok := update.Data.(agenttypes.MessageCorrection)
			if !ok {
				return
			}
			remap, ok := responseParts.Correct(correction)
			if !ok {
				return
			}
			responseText = responseParts.String()
			for i := range auxBuffer {
				if auxBuffer[i].OffsetSet {
					auxBuffer[i].Offset = remap(auxBuffer[i].Offset)
					auxBuffer[i].Line = currentAssistantLine(responseText[:auxBuffer[i].Offset])
				}
			}
			if thoughtStarted {
				thoughtOffset = remap(thoughtOffset)
			}
			correction.TurnContent = responseText
			clientUpdate.Data = correction
		}
		if update.Type != agenttypes.EventTypeMessageDone {
			if in.OnUpdate != nil {
				in.OnUpdate(child.Key, clientUpdate)
			}
			return
		}
		finish(false)
		if in.OnUpdate != nil {
			in.OnUpdate(child.Key, clientUpdate)
		}
	})
	return func() { finish(true) }
}
