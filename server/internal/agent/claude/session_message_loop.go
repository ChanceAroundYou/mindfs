package claude

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

func (s *session) consumeMessages() {
	if s.stream == nil {
		return
	}

	// Claude SDK multiplexes several logical message types onto one channel:
	// - PartialAssistantMessage: incremental tokens for visible text or thinking
	// - AssistantMessage: a finalized assistant payload, including tool_use blocks
	// - UserMessage: a local echo that primarily carries tool_use_result here
	// - ToolProgressMessage: intermediate progress for a running tool call
	// - ResultMessage: the completion or error boundary for the current turn
	//
	// This function normalizes them into our internal session event stream.
	s.sawDelta = false
	s.pendingText.Reset()
	s.pendingThinking.Reset()
	for msg := range s.stream.Messages() {
		if gate := s.projectGate; gate != nil && !gate.ready.Load() {
			done, err := gate.observe(msg)
			if err != nil {
				gate.result <- err
				return
			}
			if done {
				gate.ready.Store(true)
				gate.result <- nil
			}
			continue
		}
		if init, ok := msg.(claudeagent.SystemMessage); ok && init.Subtype == "init" && s.projectGate != nil {
			if err := s.projectGate.checkInit(init); err != nil {
				s.projectGate.ready.Store(false)
				s.failPendingTurns(err)
				s.cancelStream()
				return
			}
		}
		s.dispatchMessage(msg)
	}

	if gate := s.projectGate; gate != nil && !gate.ready.Load() {
		gate.result <- errors.New("Claude closed before project init")
	}
	s.failPendingTurns(errors.New("response stream ended unexpectedly"))
}

// dispatchMessage 处理 SDK 多路复用通道上的一条消息。单独成函数是为了让取消收口的
// 竞态回归测试能驱动真实分发路径（ResultMessage 与 interrupt ACK 的到达顺序），而不是
// 绕过 switch 直接调 handleResultMessage。
func (s *session) dispatchMessage(msg claudeagent.Message) {
	if s.streamReset.Swap(false) {
		s.flushAllDeltas()
		s.streamLanes = nil
		s.seenFinals = nil
	}
	raw, _ := json.Marshal(msg)
	s.updateSessionID(msg)
	// 助手真实进展顺延「未知-result 兜底收口」窗口。后台任务族与 result 本身不算这一代
	// 的进展 —— 尤其被忽略的后台收尾 result 不能用于无限续命。
	switch msg.(type) {
	case claudeagent.ResultMessage,
		claudeagent.TaskNotificationMessage,
		claudeagent.TaskProgressMessage,
		claudeagent.TaskUpdatedMessage,
		claudeagent.TaskStartedMessage,
		claudeagent.SubagentResultMessage:
	default:
		s.touchTurnActivity()
	}

	switch m := msg.(type) {
	case claudeagent.PartialAssistantMessage:
		// Incremental text / thinking tokens. Buffer and coalesce them into
		// larger readable chunks before emitting UI updates.
		s.handlePartialAssistantMessage(m.Event, subagentMetaFromPartial(m))
	case claudeagent.StreamEvent:
		s.handleStreamEvent(m)
	case claudeagent.AssistantMessage:
		// Finalized assistant message. Flush pending deltas first so finalized
		// blocks do not interleave with previously buffered streaming output.
		s.flushAllDeltas()
		s.handleAssistantMessage(m)
	case toolResultBatch:
		s.flushAllDeltas()
		s.logRawToolResult(m.UserMessage)
		s.handleToolResultBatch(m)
	case claudeagent.UserMessage:
		// Legacy frames without structured result blocks.
		s.flushAllDeltas()
		s.logRawToolResult(m)
		s.handleUserMessage(m)
	case claudeagent.TodoUpdateMessage:
		s.flushAllDeltas()
		s.handleTodoUpdateMessage(m)
	case claudeagent.ToolProgressMessage:
		// Lightweight progress heartbeat for a tool call that is still running.
		s.flushAllDeltas()
		s.emitToolUpdate(m.ToolUseID, m.ToolName, subagentMetaFromToolProgress(m))
	case claudeagent.CompactBoundaryMessage:
		s.flushAllDeltas()
		s.handleCompactBoundaryMessage(m)
	case claudeagent.AuthStatusMessage:
		s.flushAllDeltas()
		s.handleAuthStatusMessage(m)
	case claudeagent.SubagentResultMessage:
		s.flushAllDeltas()
		s.handleSubagentResultMessage(m)
	case claudeagent.TaskStartedMessage:
		s.flushAllDeltas()
		s.handleTaskStartedMessage(m)
	case claudeagent.TaskProgressMessage:
		s.flushAllDeltas()
		s.handleTaskProgressMessage(m)
	case claudeagent.TaskUpdatedMessage:
		s.flushAllDeltas()
		s.handleTaskUpdatedMessage(m)
	case claudeagent.TaskNotificationMessage:
		s.flushAllDeltas()
		s.handleTaskNotificationMessage(m)
	case claudeagent.ThinkingTokensMessage:
		// Live estimate for redacted thinking token progress. It is useful
		// telemetry for clients that render token counters, but MindFS does
		// not currently expose it in the session timeline.
	case claudeagent.SystemMessage:
		// init 消息的 model 是 CLI 实际接受的选择器；一次性派发的回执拿它当
		// selected_model（与旧 adapter 的 system.init.model 同源）。
		s.logRawMessage(raw)
		if model := strings.TrimSpace(m.Model); model != "" {
			s.mu.Lock()
			s.initModel = model
			s.mu.Unlock()
		}
	case claudeagent.ResultMessage:
		s.handleResultMessage(m, raw)
	default:
		s.logRawMessage(raw)
	}
}

// handleResultMessage 处理一条 ResultMessage。
//
// SDK 的 Stream.Messages() 是**长驻迭代器**（只有一次性的 Query() 才在 result 上停），
// 所以同一条流里会出现不止一条 result：真回合结束时的那条，以及 CLI 插进来的
// 非人类来源 result（后台任务完成时 origin.kind=task-notification，实测会插在
// **下一轮的开头**）。只有人类发起的那一轮结束才是用户看到的回合边界；把后者也当
// 边界，就会在 agent 还在跑的时候广播 session.done 并清掉 pending —— 灯只在有
// chunk 时亮（静默期必灭），且回合已出列 ⇒ 停止按钮取到 target_turn=0 被
// staleCancelTarget 恒丢弃（2026-10-27 幽灵会话实测）。
//
// 判定口径是**白名单**（见 isTurnBoundaryResult）：SDK 的 MessageOriginKind 有 6 个值，
// 黑名单只挡今天碰巧出现的那一个，下一种 kind 一出现就原样复发。
func (s *session) handleResultMessage(msg claudeagent.ResultMessage, raw []byte) {
	s.logRawMessage(raw)
	// result 的 modelUsage 是自报模型的兜底来源：单模型回合里它的 key 就是 CLI
	// 实际计费的模型（网关改写后是改写名，未改写时是 canonical 名）。一次性派发的
	// 回执照旧 adapter 的口径优先读转录里的 assistant.message.model，读不到才用它。
	if len(msg.ModelUsage) == 1 {
		for name := range msg.ModelUsage {
			if name = strings.TrimSpace(name); name != "" {
				s.mu.Lock()
				s.resultModel = name
				s.mu.Unlock()
			}
		}
	}
	origin := ""
	if msg.Origin != nil {
		origin = string(msg.Origin.Kind)
	}
	if !isTurnBoundaryResult(msg) {
		// 取消已武装：用户点了停止，被取消的那一代无论 origin 是什么，它的 result
		// 就是这一代的收尾 —— 必须收口当前回合，否则 waiter 永远挂着（pending 灯常亮、
		// 停止按钮取到同一个死 target_turn、停止不掉）。
		//
		// 为什么不能等 markTurnInterrupted：它在 stream.Interrupt 的 ACK 回来后才置位，
		// 而 ACK 与被中断 generation 的 ResultMessage 走 SDK 的两条通道（pendingReqs vs
		// msgCh），到达顺序不定 —— result 先到时标志还没武装，会被当幽灵忽略（2026-12-09
		// pc-wsl 实测：interrupt 已生效、result.ignored origin=task-notification、回合 100
		// 永不收口）。配套修复是 CancelCurrentTurn 在发 interrupt 前就武装。
		//
		// 武装只消费一次（completeTurn 消费）：收口后到达的非边界通知 result 仍被忽略，
		// 不回退 G-KG 的幽灵回合问题。
		s.turnMu.Lock()
		armed := s.turnInterrupted
		s.turnMu.Unlock()
		if armed {
			log.Printf("[agent/claude] turn.cancel_converged session=%s origin=%q subtype=%q",
				s.sessionKey, origin, msg.Subtype)
			s.flushAllDeltas()
			s.streamLanes = nil
			s.seenFinals = nil
			s.completeTurn(errors.New("turn canceled"))
			return
		}
		// 判据 A（内容比对）：非人类来源的 result 若正文与本轮已流出的助手正文尾部
		// 逐字节一致，它就是这一轮的终结 result。
		//
		// 为什么 origin 不够：result 的 origin 抄的是**驱动这次 generation 的命令**
		// （CLI 的 `origin:A.origin`；`commandMode==="task-notification"` 的入队命令
		// 一律被 `dut()` 打上 task-notification）。用户消息在 CLI 忙时会被
		// `absorbed_mid_turn` 折叠进正在跑的 generation，人类回合因此也能以
		// task-notification origin 收尾 —— 2026-12-10 pc-wsl 实测 result_len=1538
		// 与助手收尾正文逐字节相同，白名单拒收 ⇒ 回合不收口，pending 灯亮 31 分 46 秒。
		//
		// 只在「正文确实已流出且逐字对得上」时收口；对不上就退回现状（继续等），
		// 判据失效不会比修之前更差。
		if s.turnText.matchesResultText(msg.Result) {
			log.Printf("[agent/claude] turn.boundary_by_content session=%s origin=%q subtype=%q result_len=%d",
				s.sessionKey, origin, msg.Subtype, len(msg.Result))
		} else {
			// 非边界且未取消：不补正文、不发 MessageDone、不推进 context window、不结束本轮。
			// 子任务输出本来就走 TaskNotificationMessage → tool_call_update 卡片；
			// 当正文润出去会被 persistTurnBlocks 落成孤立句并插进用户这一轮的回答里。
			// 也不动 sawDelta/sawMessageText —— 否则真回合结束时会被误判成「已出过正文」。
			//
			// 定向日志：logRawMessage 在 1024 字节处截断，而 origin 序列化在 JSON 末尾，
			// 实测 987/1103 条 result 的 origin 在日志里根本看不到。
			log.Printf("[agent/claude] result.ignored session=%s origin=%q subtype=%q result_len=%d",
				s.sessionKey, origin, msg.Subtype, len(msg.Result))
			// 不能永久 ignored：为当前 generation 的 waiter 武装有限兜底收口。健康回合里
			// 助手随后继续产出会顺延窗口；只有当这条 result 其实是这一代的收尾、此后彻底
			// 静默且无在途工具/提问时，兜底才会经取消收口状态机把它收掉。
			s.armUnknownResultConvergence(s.currentTurnWaiter())
			return
		}
	}
	// 回合边界。Claude may place the final text here when no incremental tokens
	// were streamed, so emit it as a last fallback —— 只在**成功**回合发。
	//
	// 失败 result 的 Result 是 harness 错误文案（如 `Prompt is too long`），
	// 不是这一轮的助手正文。照原样发出去会落成可见正文；上一轮失败后补发
	// `continue` 再失败一次，同一句就被 MessageChunk 拼成
	// `Prompt is too longPrompt is too long`。失败本身由 completeTurn 的错误
	// 通道交给上层展示。
	turnErr := resultErr(msg)
	s.flushAllDeltas()
	if turnErr == nil && !s.sawMessageText && strings.TrimSpace(msg.Result) != "" {
		s.emitMessageChunk(msg.Result)
	}
	s.updateContextWindow(msg)
	contextWindow, _ := s.ContextWindow(context.Background())
	tokenUsage := claudeTokenUsage(msg)
	s.emit(types.Event{
		Type:      types.EventTypeMessageDone,
		SessionID: s.SessionID(),
		Data:      types.MessageDone{ContextWindow: contextWindow, TokenUsage: tokenUsage},
	})
	// 唤醒发送方前清理本轮状态，下一次 SendMessage 可能立即开始。
	s.sawDelta = false
	s.sawMessageText = false
	s.streamLanes = nil
	s.seenFinals = nil
	s.completeTurn(turnErr)
}
