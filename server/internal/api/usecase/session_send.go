package usecase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

func (s *Service) SendMessage(ctx context.Context, in SendMessageInput) (retErr error) {
	completion := newTurnCompletion(in)
	defer func() { retErr = completion.finish(retErr) }()
	if err := s.ensureRegistry(); err != nil {
		return err
	}
	userTimestamp := sendMessageUserTimestamp(in, time.Now().UTC())
	sendLock := getSessionSendLock(in.Key)
	sendLock.Lock()
	defer sendLock.Unlock()
	turnCtx, turnCancel := context.WithCancel(ctx)
	activeTurnID := registerActiveTurn(in.RootID, in.Key, turnCancel, in.TurnOwner)
	defer unregisterActiveTurn(in.RootID, in.Key, activeTurnID)
	s.applyMessageRuntimeDefaults(&in)
	manager, err := s.Registry.GetSessionManager(in.RootID)
	if err != nil {
		return err
	}
	current, err := manager.Get(ctx, in.Key, 0)
	if err != nil {
		return err
	}
	s = s.forRuntimeTurn(current, in.TurnOwner)
	if replay, err := completion.claimDelivery(ctx, manager, current.Key, in.DeliveryID); err != nil || replay {
		return err
	}
	defer s.bindInboundTurnHop(in.Key, in.Sender)()
	s.observeHygieneTurnStart(in, current)
	if in.PlanMode != nil && current.PlanMode != *in.PlanMode {
		if err := manager.UpdatePlanMode(ctx, current, *in.PlanMode); err != nil {
			return err
		}
	}
	root := manager.Root()
	managedRootAbs, _ := root.RootDir()
	rootAbs := managedRootAbs
	if runtimeRootPath := strings.TrimSpace(in.RuntimeRootPath); runtimeRootPath != "" {
		rootAbs = filepath.Clean(runtimeRootPath)
	}
	resolvedMode := resolveRuntimeMode(current, in.Mode)
	resolvedFastService := resolveRuntimeFastService(in.Agent, current, in.FastService)
	// 可在任何东西落盘之前就知道它会失败的校验，必须先跑。模型不被支持时本轮压根不会
	// 开始，user 行也就没有存在过——否则会留下一条用户没等到任何回复的孤立消息。
	if current.Type != session.TypeCommand {
		if err := s.validateAgentModel(in.Agent, in.Model); err != nil {
			log.Printf("[session/model] validate.error root=%s session=%s agent=%s model=%q err=%v", in.RootID, in.Key, strings.TrimSpace(in.Agent), strings.TrimSpace(in.Model), err)
			return err
		}
		// 先持久化所选模型，避免流式回合中刷新还原旧模型。结束时再核对实际模型。
		if requestedModel := strings.TrimSpace(in.Model); requestedModel != "" {
			if err := manager.UpdateModel(ctx, current, requestedModel); err != nil {
				return err
			}
		}
	}
	// 用户消息必须在回合开始前落盘，广播 seq 才是已落库的真值。
	// 新用户回合使溢出重发失效；压缩与重发回合保留待办。
	s.maybeDropOverflowResumeForUserTurn(in)
	// Read the previous exchange before persisting the new user row.
	justCompacted := sessionJustCompacted(turnCtx, manager, current)
	// 溢出重发（OverflowResume）复用原回合身份：正文接在原来那条用户消息下面，
	// 不再新增一条一模一样的 user 行。落盘点保持在同一处也是契约：user 行必须先于
	// runtime.SendMessage 落盘，否则整轮执行期间窗口读不到它。
	var userExchangeSeq int
	var turnID string
	if seq, reuseID, ok := reuseUserTurnIdentity(in); ok {
		userExchangeSeq, turnID = seq, reuseID
	} else {
		userExchangeSeq, turnID, err = persistDeliveryExchange(ctx, manager, current, in.Content, in.Agent, resolvedMode, resolveRuntimeEffort(in.Agent, current, in.Effort), resolvedFastService, userTimestamp, in.Sender, completion.deliveryID)
	}
	if err != nil {
		log.Printf("[session] persist.user.error root=%s session=%s agent=%s err=%v", in.RootID, in.Key, in.Agent, err)
		return err
	}
	// persistUserTurnExchange refreshes the caller snapshot and either finds or
	// appends this turn's user row. Count by its actual seq so an importer duplicate
	// found before later rows still gets the correct prompt history boundary.
	linesBeforeThisTurn := promptHistoryLength(current, userExchangeSeq)
	isInitial := linesBeforeThisTurn == 0
	// 将 canonical turn id 放进上下文。ACP 会把它作为 PromptRequest.MessageId 发送；
	// 如果转录原样回显，导入判重会把它与 user 行 MindFSID 对齐。它仍是 MindFS 的
	// turn 身份，不写入 agent_id；协议不回显时，继续使用各自真实可用的原生身份判重。
	turnCtx = agenttypes.WithPromptTurnID(turnCtx, turnID)
	// 中途换 agent 时，新 agent 的绑定要等本轮跑完才由 UpdateAgentState 写——这中间徽标
	// 会落回「AI」占位。这里补一条，已存在绑定则跳过，不碰已有转录 id。
	if err := manager.EnsureAgentBinding(ctx, current.Key, in.Agent); err != nil {
		log.Printf("[session] ensure.binding.error root=%s session=%s agent=%s err=%v", in.RootID, in.Key, in.Agent, err)
	}
	if in.OnStart != nil {
		in.OnStart(MessageStart{
			Model:            in.Model,
			ModelDisplayName: s.resolveExchangeModelDisplayName(in.Agent, in.Model, rootAbs),
			Mode:             resolvedMode,
			Effort:           in.Effort,
			FastService:      resolvedFastService,
			MindFSID:         turnID,
			UserExchangeSeq:  userExchangeSeq,
		})
	}
	if current.Type == session.TypeCommand {
		return s.sendCommandMessage(turnCtx, in, manager, current, turnID, userExchangeSeq)
	}
	agentPool := s.Registry.GetAgentPool()
	if agentPool == nil {
		return nil
	}
	watcher := s.registerActiveSessionWatcher(in.RootID, manager, current.Key)
	planMode := current != nil && current.PlanMode

	developerInstructions := ""
	includeReplyTipsInUserMessage := isInitial
	if err := s.prepareTurnBoundary(turnCtx, current, in.RootID, rootAbs, in.Agent); err != nil {
		return err
	}
	supportsDevInstr := agentPool.SupportsDeveloperInstructions(in.Agent)
	runtimeTokenRefreshed := s.needsRuntimeTokenRefresh(current, manager, supportsDevInstr, isInitial, in.Agent)
	if current != nil && current.Type == session.TypeRouter {
		developerInstructions = in.DeveloperInstructions
		includeReplyTipsInUserMessage = false
		if strings.TrimSpace(developerInstructions) == "" || in.ToolPolicy == nil {
			return errors.New("router session requires developer instructions and tool policy")
		}
		// SDK 只在启动时注册工具。持有当轮回调的进程独用，仍按原转录续谈。
		if in.TurnScopedTools && len(in.Tools) > 0 {
			key := agentPoolSessionKey(current.Key, in.Agent)
			agentPool.Close(key)
			defer agentPool.Close(key)
		}
	} else if supportsDevInstr {
		developerInstructions = s.UserAgentDeveloperInstructions(current.Key, manager.Root().ID, current.TaskID, in.Agent)
		includeReplyTipsInUserMessage = false
	}
	sess, agentCtxSeq, err := s.ensureAgentSession(turnCtx, agentPool, manager, current, in.Agent, in.Model, in.Mode, in.Effort, in.FastService, rootAbs, developerInstructions, in.ConfigDir, in.Tools, in.ToolPolicy)
	if err != nil {
		return err
	}
	defer s.releaseWorkerRuntime(agentPool, current, in.Agent, sess)()
	setActiveTurnSession(in.RootID, current.Key, sess)
	prompt := s.BuildPrompt(BuildPromptInput{
		Session:                       current,
		Manager:                       manager,
		Agent:                         in.Agent,
		Message:                       in.Content,
		RouterTurnEnvelope:            in.RouterTurnEnvelope,
		TurnScopedTools:               in.TurnScopedTools,
		ClientContext:                 in.ClientCtx,
		AgentCtxSeq:                   agentCtxSeq,
		IsInitial:                     isInitial,
		IncludeReplyTipsInUserMessage: includeReplyTipsInUserMessage,
		LinesBeforeThisTurn:           &linesBeforeThisTurn,
		JustCompacted:                 justCompacted,
		RuntimeInUserPrompt:           !supportsDevInstr || runtimeTokenRefreshed || justCompacted,
		RuntimeTokenRefreshed:         runtimeTokenRefreshed,
		Sender:                        in.Sender,
	})
	recordRuntime := s.runtimePromptReceipt(current, manager, in.Agent)
	var compactSeen atomic.Bool
	turnState := &turnStreamState{}
	// tail 在首轮落盘之后安装：它把这之后到达的续跑更新追加进同一轮的块流。
	// 用 atomic.Pointer 是因为写入方是 SendMessage 线程、读取方是 OnUpdate 回调线程。
	var tail atomic.Pointer[turnTailWriter]
	provisional := newProvisionalStreamWriter(manager, current.Key, userExchangeSeq, turnID)
	sawAssistantChunk := false
	var lastContextWindow agenttypes.ContextWindow
	var compactPostTokens int
	var turnTokenUsage *agenttypes.TokenUsage
	// turnAgentMessageID 是本轮最后一个 agent 原生消息 id（ACP `messageId`，
	// claude 是转录 uuid），回合结束时写进助手行的 `agent_id`。没有它，导入器重放
	// 同一轮时只能靠内容认领 —— 而导入器会把相邻同角色条目合并，内容必然不同
	// （实测 2026-10-07 某 live-owned 会话 Full 同步写出 9 对重复轮次）。
	var turnAgentMessageID string
	defer manager.ClearPendingExchangeAux(context.Background(), current.Key)
	thought := &thoughtAnchor{}
	flushThought := func() {
		content, line, offset, thoughtID, ok := thought.take()
		if !ok {
			return
		}
		turnState.addAux(session.ExchangeAux{
			Line:      line,
			Thought:   content,
			ThoughtID: thoughtID,
			Offset:    offset,
			OffsetSet: true,
		})
	}
	claudeSubagents := newClaudeSubagentRouter(in.claudeChildInput(turnCtx, current, rootAbs, manager))
	// 收尾必须是 defer：本轮任何一条提前返回/panic 的路径漏掉它，都会留下一盏
	// 永远亮着的子代理灯（用户看到"卡死"）。
	defer claudeSubagents.FinishAll()
	attachSessionUpdates := func(runtime agenttypes.Session) {
		claudeSubagents.in.ParentRuntime = runtime
		// claude 的转录 id 只在第一条流消息之后才可见（打开时为空），所以打开后立刻落库
		// 对它是 no-op；这里在回合进行中补写，id 一出现就写进绑定，避免「首轮中途重启 →
		// 绑定永远为空 → 既 resume 不了也同步不回来」。true 之后不再查库。
		learnedBinding := false
		runtime.OnUpdate(func(update agenttypes.Event) {
			// 回合边界之后 CLI 还会在这条流上继续输出（后台任务结果回注，origin.kind=
			// task-notification，实测能再跑一整段循环）。旧做法只标记「该补录」，
			// 让下一次同步从转录导入 —— 导入的碎片没有工具卡，还会变成一堆独立气泡
			// （实测 seq 50–73）。现在只要首轮已经落盘，就由 tail writer 实时追加到
			// 本轮块流；tail 还没装（首轮落盘失败/走的是别的收尾路径）才退回标记。
			if !learnedBinding {
				if persistLearnedAgentSessionID(context.Background(), manager, current, in.Agent, runtime) {
					learnedBinding = true
				}
			}
			update = normalizeAgentUpdatePaths(root, update)
			update = claudeSubagents.in.withClaudeTaskModel(update)
			if claudeSubagents.Handle(context.Background(), update) {
				return
			}
			switch update.Type {
			case agenttypes.EventTypeThoughtChunk:
				if chunk, ok := update.Data.(agenttypes.ThoughtChunk); ok {
					if chunk.Start {
						// 只记录真实起点，不落内容、不转发：内容稍后才完整
						// （Codex 在 item.completed 给 summary）。
						line, offset := turnState.position()
						thought.note(chunk.ID, line, offset)
						return
					}
					if chunk.Content != "" {
						line, offset := turnState.position()
						thought.add(chunk.ID, chunk.Content, line, offset)
						chunk.ID = thought.thoughtID()
						update.Data = chunk
					}
				}
			case agenttypes.EventTypeToolCall, agenttypes.EventTypeToolUpdate, agenttypes.EventTypeTodoUpdate, agenttypes.EventTypePlanUpdate, agenttypes.EventTypeCompact, agenttypes.EventTypeMessageChunk, agenttypes.EventTypeMessageDone:
				flushThought()
			}
			clientUpdate := compactAgentUpdate(update)
			recordRouterStepsFromAgentEvent(ctx, in, current.Key, turnID, managedRootAbs, rootAbs, update)
			if update.Type == agenttypes.EventTypeToolCall || update.Type == agenttypes.EventTypeToolUpdate {
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok && toolCall.IsWriteOperation() {
					for _, path := range toolCall.GetAffectedPaths() {
						if watcher == nil {
							continue
						}
						recordPath := relatedFileRecordPath(managedRootAbs, rootAbs, path)
						if update.Type == agenttypes.EventTypeToolCall && toolCall.Status == "running" {
							watcher.RecordPendingWrite(current.Key, recordPath)
						}
						if update.Type == agenttypes.EventTypeToolUpdate || toolCall.Status == "complete" {
							watcher.RecordSessionFile(current.Key, recordPath)
						}
					}
				}
				if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
					if (update.Type == agenttypes.EventTypeToolCall && toolCall.Status == "running") || toolCall.IsAnsweredAsk() {
						provisional.toolCall(toolCall)
					}
					s.ensureSubagentSessions(context.Background(), subagentSessionInput{
						RootID:                 in.RootID,
						Parent:                 current,
						Agent:                  in.Agent,
						Model:                  in.Model,
						Mode:                   in.Mode,
						Effort:                 in.Effort,
						FastService:            in.FastService,
						RootAbs:                rootAbs,
						Pool:                   agentPool,
						ParentRuntime:          runtime,
						OnSubAgentAttached:     in.OnSubAgentAttached,
						OnSubAgentTurnFinished: in.OnSubAgentTurnFinished,
						Manager:                manager,
						ToolCall:               toolCall,
						OnCreated:              in.OnSubSessionCreated,
						OnUpdate:               in.OnSubSessionUpdate,
					})
					if aux, ok := turnState.appendToolAux(toolCall); ok {
						_ = manager.UpsertPendingExchangeAux(context.Background(), current.Key, session.ExchangeAux{ToolCall: aux.ToolCall})
					}
				}
			}
			if update.Type == agenttypes.EventTypePlanUpdate {
				if plan, ok := update.Data.(agenttypes.PlanUpdate); ok && strings.TrimSpace(plan.Content) != "" {
					planCopy := plan
					turnState.addAnchoredAux(session.ExchangeAux{Plan: &planCopy})
				}
			}
			if update.Type == agenttypes.EventTypeTodoUpdate {
				if todo, ok := update.Data.(agenttypes.TodoUpdate); ok && len(todo.Items) > 0 {
					todoCopy := todo
					turnState.addAnchoredAux(session.ExchangeAux{Todo: &todoCopy})
				}
			}
			if update.Type == agenttypes.EventTypeCompact {
				if compact, ok := update.Data.(agenttypes.CompactNotice); ok {
					compactCopy := compact
					turnState.addAnchoredAux(session.ExchangeAux{Compact: &compactCopy})
					compactPostTokens = compact.PostTokens
					if compactPostTokens > 0 {
						// Claude 从转录补到了 postTokens：这就是新的上下文大小。
						lastContextWindow.TotalTokens = compactPostTokens
						s.clearHygieneContextStale(in)
					} else {
						// Codex 的 compact item 没有 token 数；等 token_count，
						// 在此之前不许拿旧值再触发一次自动压缩。
						s.markHygieneContextStale(in)
					}
				}
				// 任何一次压缩（harness 自己的或我们自动触发的）都清掉提示与计数。
				compactSeen.Store(true)
				s.markHygieneCompacted(in)
				if in.onCompactSeen != nil {
					in.onCompactSeen()
				}
			}
			if update.Type == agenttypes.EventTypeMessageChunk {
				if chunk, ok := update.Data.(agenttypes.MessageChunk); ok {
					sawAssistantChunk = true
					provisional.text(chunk.Content)
					// 记住**最后一个**带 messageId 的文本块的 id（方案 S2c）：一轮里
					// agent 会发多条原生消息，块流按它切 step；行级身份取**最后一条** ——
					// 与导入侧取法一致（ACP importer 的 append 同样在 messageId 变化时
					// 开新行）。两端取法必须一样，否则同一轮永远「对不上」。
					if strings.TrimSpace(chunk.MessageID) != "" {
						turnAgentMessageID = strings.TrimSpace(chunk.MessageID)
					}
					turnState.appendMessageChunk(chunk)
				}
			} else if update.Type == agenttypes.EventTypeMessageCorrection {
				if !applyTurnCorrection(turnState, thought, provisional, &clientUpdate) {
					return
				}
			} else if update.Type == agenttypes.EventTypeMessageDone {
				if done, ok := update.Data.(agenttypes.MessageDone); ok {
					if compactPostTokens == 0 && done.ContextWindow.TotalTokens > 0 {
						// Codex 在压缩后靠 token_count 拿到新的上下文大小。
						s.clearHygieneContextStale(in)
					}
					lastContextWindow = contextWindowAfterCompact(done.ContextWindow, compactPostTokens)
					turnTokenUsage = done.TokenUsage
				}
			}
			if watcher != nil {
				watcher.MarkSessionActive(current.Key)
			}
			if in.OnUpdate != nil {
				in.OnUpdate(clientUpdate)
			}
			// 回合已经收尾（SendMessage 返回、EndSessionTurn 播过 done）之后的更新
			// 属于 agent 的自发续跑：首轮已落盘时实时追加到本轮块流，否则退回
			// 「标记补录」。放在最后是因为要包含本条更新本身。
			if !SessionTurnActive(in.RootID, in.Key) {
				if w := tail.Load(); w != nil {
					if update.Type != agenttypes.EventTypeThoughtChunk {
						flushThought()
					}
					w.note()
				} else {
					markSessionContinuationTail(in.RootID, in.Key)
				}
			}
		})
	}
	sendWithAttachedUpdates := func(runtime agenttypes.Session, content string) error {
		attachSessionUpdates(runtime)
		finishUse := agentPool.BeginSessionUse(agentPoolSessionKey(current.Key, in.Agent))
		defer finishUse()
		defer s.bindSessionChannel(turnCtx, agentPool, manager, current, in.Agent, runtime)()
		return runtime.SendMessage(turnCtx, content)
	}
	sendErr := sendWithAttachedUpdates(sess, prompt)
	recordRuntime(sendErr == nil && !compactSeen.Load() && !in.hygieneCompact && !runtimeCompactCommand(in.Content))
	// A structured review is one shot. Never append a recovery turn to its output.
	review := current.Type == session.TypeRouter && agenttypes.RouterOutputSchemaFromContext(turnCtx) != nil
	if sendErr != nil && !review && !isCanceledTurnError(sendErr) {
		sess, sendErr = s.applySendFailure(sendFailureContext{
			Err:                sendErr,
			TurnCtx:            turnCtx,
			RootID:             in.RootID,
			SessionKey:         current.Key,
			AgentName:          in.Agent,
			Model:              in.Model,
			Mode:               in.Mode,
			Effort:             in.Effort,
			FastService:        in.FastService,
			Manager:            manager,
			Current:            current,
			CurrentSession:     sess,
			AgentPool:          agentPool,
			PlanMode:           planMode,
			RootAbs:            rootAbs,
			Prompt:             prompt,
			SawAssistantChunk:  sawAssistantChunk,
			HygieneCompact:     in.hygieneCompact,
			OverflowResume:     in.OverflowResume,
			Content:            in.Content,
			UserTimestamp:      userTimestamp,
			ClientCtx:          in.ClientCtx,
			TurnSeq:            userExchangeSeq,
			TurnID:             turnID,
			SendWithAttachment: sendWithAttachedUpdates,
			OnUpdate:           in.OnUpdate,
		})
	}
	flushThought()
	if sendErr != nil && !isCanceledTurnError(sendErr) {
		log.Printf("[session] turn.send.error root=%s session=%s agent=%s err=%v", in.RootID, current.Key, in.Agent, sendErr)
	}
	// 终端错误翻成用户能照做的下一步；%w 保留原始错误供详情与日志查看。
	sendErr = explainTerminalTurnError(sendErr)
	// 落盘不能被回合死线连坐：这里的 ctx 带的是**模型调用**上限（Router 回合
	// 生产 180s），超时后它已经过期。继续用它写库会把「回合超时」错报成
	// "persist turn blocks: context deadline exceeded"，助手行还会只剩元数据，
	// prober 也收不到运行时失败（线上 llmux task_260f5740cced704f 的 run_settled
	// 事件就是这样被吞的）。落盘用自己的短上限，与模型调用解耦。
	persistCtx, persistCancel := turnPersistenceContext(ctx)
	defer persistCancel()
	resolvedModel := normalizeAgentModel(in.Agent, resolveRuntimeModel(current, sess, in.Model))
	resolvedEffort := resolveRuntimeEffort(in.Agent, current, in.Effort)
	resolvedFastService = resolveRuntimeFastService(in.Agent, current, in.FastService)
	modelDisplayName := s.resolveExchangeModelDisplayName(in.Agent, resolvedModel, rootAbs)
	exchangeCtx := session.WithExchangeModelDisplayName(persistCtx, modelDisplayName)
	exchangeCtx = session.WithExchangeSource(exchangeCtx, session.ExchangeSourceLive)
	// 助手行复用本轮 user 行 mint 的 mindfs_id（方案 §3.3「mindfs_id 落盘即定」）：
	// 两行必须同身份，块流才能把正文挂回轮次。
	exchangeCtx = session.WithExchangeIdentity(exchangeCtx, session.ExchangeIdentity{
		MindFSID: turnID,
		TurnSeq:  userExchangeSeq,
		// agent_id = 本轮最后一个 agent 原生消息 id。它是助手行在 agent 侧的桥梁键，
		// 导入器重放同一条消息时读回的就是它 —— 两个写入者由此对上（方案 S2c/D3）。
		// ACP 有 messageId；claude 侧的转录 uuid 由 handleAssistantMessage 补读后
		// 经 MessageChunk 带回（见 claude/session.go）。
		AgentID: turnAgentMessageID,
	})
	agentExchangeCtx := session.WithExchangeTokenUsage(exchangeCtx, turnTokenUsage)
	if strings.TrimSpace(current.Model) != resolvedModel {
		if err := manager.UpdateModel(persistCtx, current, resolvedModel); err != nil {
			return err
		}
	}
	// 用户行已在回合开始前落盘（persistUserTurnExchange），这里只补助手行。
	// S2d-2：主日志不要再带正文（块流是唯一载体，见下面 persistTurnBlocks）。
	agentSeq, err := manager.AddExchangeForAgentAndGetSeq(agentExchangeCtx, current, "agent", "", in.Agent, resolvedMode, resolvedEffort, resolvedFastService)
	if err != nil {
		log.Printf("[session] persist.agent.error root=%s session=%s agent=%s err=%v", in.RootID, current.Key, in.Agent, err)
		return err
	}
	if agentSeq <= 0 {
		return errors.New("agent exchange was not appended")
	}
	if err := manager.UpdateLastContextWindow(persistCtx, current, lastContextWindow); err != nil {
		return err
	}
	turnContent, rawAux := turnState.snapshot()
	completion.record(agentSeq, turnContent, sess)
	persistedAux := dedupeExchangeAuxBuffer(rawAux)
	for i := range persistedAux {
		persistedAux[i].Seq = agentSeq
		persistedAux[i] = hydratePendingToolCallAux(persistCtx, manager, current.Key, persistedAux[i])
		if err := manager.AddExchangeAux(persistCtx, current.Key, persistedAux[i]); err != nil {
			return err
		}
	}
	// 块流是正文的**唯一**载体（D1，S2d-2）。顺序仍是先主日志再块：块要 mindfs_id，
	// 而它随 AddExchangeForAgent 才定下来。失败**必须**返回 err —— 主日志那一行现在
	// 只剩元数据，块丢了就等于这一轮没有正文，而用户看得出来。
	initialBlocks, err := persistTurnBlocksReturning(persistCtx, manager, current.Key, agentSeq, turnID, turnContent, persistedAux)
	if err != nil {
		return fmt.Errorf("persist turn blocks: %w", err)
	}
	// 首轮落盘之后安装续跑 writer：之后到达的更新（ACP 回合边界后的自发续跑）
	// 追加进同一轮的块流，而不是散成 provisional 流水或独立的转录补录行。
	tail.Store(newTurnTailWriter(manager, current.Key, agentSeq, turnID, turnState, len(turnContent), len(rawAux), initialBlocks).withCommit(in.OnTailCommit))
	// AgentCtxSeq 记的是「agent 已经看到多少行会话历史」，口径是**已落盘的总行数**
	// （与 external_sessions.go:415 的 len(latest.Exchanges)、
	// 子会话的 contextLineCount(child.Exchanges) 一致）。此刻 user 行（persistUserTurnExchange）
	// 与助手行（AddExchangeForAgent）都已落盘，所以是 linesBeforeThisTurn+2。
	// 早先只记 linesBeforeThisTurn，两行都漏：下一轮 prependSwitchHint 的
	// total=linesBeforeThisTurn、last=上一轮记的值，delta 恒为 2 > 0，切 agent 提示
	// 于是在每个正常回合都被重复注入（日志实测 12 小时 140 次），而不是只在真切换时出现。
	if err := manager.UpdateAgentState(persistCtx, current, in.Agent, linesBeforeThisTurn+2, sess.SessionID()); err != nil {
		return err
	}
	if current.Type == session.TypeRouter && (review || in.TurnScopedTools) && isCanceledTurnError(sendErr) {
		return sendErr // A cancelled Router turn cannot attest a reply, even if it emitted partial text.
	}
	return s.finishSendTurn(in, current, sendErr, lastContextWindow)
}
