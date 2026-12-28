package claude

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"

	agenttypes "mindfs/server/internal/agent/types"
)

func (s *session) SendMessage(ctx context.Context, content string) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	if s.stream == nil {
		return errors.New("claude session not initialized")
	}
	turnCtx, turnID := s.turn.Begin(ctx)
	defer s.turn.End(turnID)
	s.sawMessageText = false
	// 新回合开始即清尾：判据 A 只认「本轮流出的正文」。带着上一轮的尾进新回合，
	// 会让上一轮的收尾 result 在新回合开头被误认成边界（幽灵回合）。
	s.turnText.reset()
	log.Printf("[agent/claude] input session=%s bytes=%d", s.sessionKey, len(content))

	waiter := make(chan error, 1)
	s.enqueueChatTurn(waiter, turnCtx)
	if err := s.stream.Send(turnCtx, content); err != nil {
		s.dequeueTurn(waiter)
		log.Printf("[agent/claude] send.error session=%s err=%v", s.sessionKey, err)
		return err
	}

	s.turnMu.Lock()
	if len(s.turns) > 0 && s.turns[0] == waiter && !s.turnInterrupted {
		s.chatTurnReady = true
	}
	s.turnMu.Unlock()
	select {
	case err := <-waiter:
		if err != nil && !isTurnCanceledError(err) {
			log.Printf("[agent/claude] send.error session=%s err=%v", s.sessionKey, err)
		}
		return err
	case <-turnCtx.Done():
		s.dequeueTurn(waiter)
		log.Printf("[agent/claude] send.error session=%s err=%v", s.sessionKey, turnCtx.Err())
		return turnCtx.Err()
	}
}

func (s *session) enqueueChatTurn(waiter chan error, ctx context.Context) {
	s.turnMu.Lock()
	s.rejectChatSteerLocked()
	s.turns = append(s.turns, waiter)
	s.turnGen++
	s.chatTurnID = agenttypes.PromptTurnIDFromContext(ctx)
	s.chatTurnCtx = ctx
	s.chatTurnReady = false
	s.turnMu.Unlock()
}

func (s *session) enqueueTurn(waiter chan error) {
	s.turnMu.Lock()
	s.turns = append(s.turns, waiter)
	s.turnGen++
	s.turnMu.Unlock()
}

func (s *session) markTurnInterrupted() {
	s.turnMu.Lock()
	s.rejectChatSteerLocked()
	s.chatTurnReady = false
	s.turnInterrupted = true
	s.turnMu.Unlock()
}

func (s *session) consumeTurnInterruptedLocked() bool {
	interrupted := s.turnInterrupted
	s.turnInterrupted = false
	return interrupted
}

func (s *session) dequeueTurn(waiter chan error) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	for i, ch := range s.turns {
		if ch != waiter {
			continue
		}
		s.rejectChatSteerLocked()
		s.chatTurnReady = false
		s.chatTurnCtx = nil
		s.chatTurnID = ""
		s.turns = append(s.turns[:i], s.turns[i+1:]...)
		s.streamReset.Store(true)
		if s.unknownTimerWaiter == waiter {
			s.disarmUnknownTimerLocked()
		}
		if len(s.turns) == 0 {
			s.turnInterrupted = false
		}
		return
	}
}

func (s *session) completeTurn(err error) {
	s.streamReset.Store(true)
	s.turnMu.Lock()
	interrupted := s.consumeTurnInterruptedLocked()
	if len(s.turns) == 0 {
		s.disarmUnknownTimerLocked()
		s.turnMu.Unlock()
		s.turnText.reset()
		return
	}
	waiter := s.turns[0]
	s.rejectChatSteerLocked()
	s.chatTurnReady = false
	s.chatTurnCtx = nil
	s.chatTurnID = ""
	s.turns = s.turns[1:]
	if s.unknownTimerWaiter == waiter {
		s.disarmUnknownTimerLocked()
	}
	s.turnMu.Unlock()
	s.turnText.reset()

	if interrupted && err != nil {
		err = errors.New("turn canceled")
	}
	waiter <- err
}

func (s *session) failPendingTurns(err error) {
	s.turnMu.Lock()
	s.rejectChatSteerLocked()
	s.chatTurnReady = false
	s.chatTurnCtx = nil
	s.chatTurnID = ""
	pending := s.turns
	s.turns = nil
	s.turnInterrupted = false
	s.disarmUnknownTimerLocked()
	s.turnMu.Unlock()
	for _, ch := range pending {
		ch <- err
	}
}

func resultErr(msg claudeagent.ResultMessage) error {
	status := strings.ToLower(strings.TrimSpace(msg.Status))
	subtype := strings.ToLower(strings.TrimSpace(msg.Subtype))
	if !msg.IsError && (status == "success" || subtype == "success") && !strings.HasPrefix(subtype, "error") {
		return nil
	}
	err := errors.New("claude turn failed")
	if len(msg.Errors) > 0 {
		err = errors.New(strings.Join(msg.Errors, "; "))
	} else if strings.TrimSpace(msg.Result) != "" && (msg.IsError || strings.EqualFold(msg.Status, "error")) {
		err = errors.New(msg.Result)
	} else if strings.TrimSpace(msg.Subtype) != "" {
		err = errors.New("claude result: " + msg.Subtype)
	}
	return wrapTurnTerminalError(msg, err)
}

// wrapTurnTerminalError 把 terminal_reason 挂到错误上，供上层区分「重试也没用」。
// 成功结果不挂：terminal_reason=completed 是正常收尾，不是失败判据。
func wrapTurnTerminalError(msg claudeagent.ResultMessage, err error) error {
	if err == nil || msg.TerminalReason == nil {
		return err
	}
	reason := strings.TrimSpace(string(*msg.TerminalReason))
	if reason == "" {
		return err
	}
	return &agenttypes.TurnTerminalError{Reason: reason, Message: err.Error()}
}

// isTurnBoundaryResult 判定一条 ResultMessage 是否代表「人类发起的那一轮结束」。
//
// SDK 只在**非人类来源**的 result 上填 Origin；缺省（nil）即人类轮 —— 本机实测
// 1084 条真回合 result 全部不带 origin 字段，19 条非边界 result 全部带
// origin.kind="task-notification"。白名单而非黑名单：MessageOriginKind 有 6 个值
// （human / channel / peer / task-notification / coordinator / auto-continuation），
// 黑名单只挡今天碰巧出现的那一个，下一种 kind 出现时症状原样复发。
//
// 未知 kind 一律按「非边界」处理：宁可让那一轮继续跑（它仍在 activeTurns 里，
// 停止按钮可用），也不要提前广播 done —— 提前 done 会让 agent 在跑的同时灯灭、
// 停止失效、并把后续输出落到已经关闭的回合上。
func isTurnBoundaryResult(msg claudeagent.ResultMessage) bool {
	if msg.Origin == nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(string(msg.Origin.Kind)), string(claudeagent.MessageOriginKindHuman))
}

// turnTextTailLimit 是本轮正文尾部缓存的上限。终结 result 的正文是这一轮的收尾回答，
// 实测最长的命中样本 1538 字节；留 64KiB 覆盖绝大多数收尾正文，同时不让长回合把
// 整轮正文都攒在内存里。
const turnTextTailLimit = 64 * 1024

// turnTextTail 是回合级正文尾部缓存。写方是消息循环 goroutine（emitMessageChunkWithMeta），
// 清方是 SendMessage 与 completeTurn —— 不同 goroutine，必须自带锁。
type turnTextTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *turnTextTail) reset() {
	t.mu.Lock()
	t.buf = t.buf[:0]
	t.mu.Unlock()
}

func (t *turnTextTail) append(chunk string) {
	if chunk == "" {
		return
	}
	t.mu.Lock()
	t.buf = append(t.buf, chunk...)
	if len(t.buf) > turnTextTailLimit {
		// 重新分配：t.buf[n:] 与原数组共享底层内存，不复制会让后续 append 反复覆写。
		t.buf = append([]byte(nil), t.buf[len(t.buf)-turnTextTailLimit:]...)
	}
	t.mu.Unlock()
}

// correctSuffix keeps the boundary heuristic aligned when the corrected block is the tail.
func (t *turnTextTail) correctSuffix(previous, content string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.HasSuffix(string(t.buf), previous) {
		t.buf = append(t.buf[:len(t.buf)-len(previous)], content...)
		if len(t.buf) > turnTextTailLimit {
			t.buf = append([]byte(nil), t.buf[len(t.buf)-turnTextTailLimit:]...)
		}
	}
}

// matchesResultText 是**判据 A**：非人类来源的 result 若正文与本轮已流出的助手正文
// 尾部逐字节一致，它就是这一轮的终结 result。
//
// 为什么不能只看 origin：result 的 origin 抄的是**驱动这次 generation 的命令**
// （CLI 里 `origin:A.origin`，而 `commandMode==="task-notification"` 的入队命令一律被
// 打上 task-notification）。用户消息在 CLI 忙时会被 `absorbed_mid_turn` 折叠进正在跑的
// generation，于是人类回合也能以 task-notification origin 收尾（2026-12-10 pc-wsl
// 实测：result_len=1538 与助手收尾正文逐字节相同，白名单拒收 ⇒ 回合不收口，
// pending 灯亮 31 分 46 秒直到 30 分钟空闲看门狗兜底）。
//
// 判据选**内容**而非时间：origin 回答「谁喂了这次 generation」，不回答「用户这一轮
// 结束了没有」；静默时长则要把常数选错就会误杀长工具。内容比对只在「正文确实已经
// 流出且逐字对得上」时收口，判据失效时退回现状（继续等），不会更差。
func (t *turnTextTail) matchesResultText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.buf) == 0 {
		return false
	}
	tail := strings.TrimRight(string(t.buf), " \t\r\n")
	return strings.HasSuffix(tail, trimmed)
}

func isTurnCanceledError(err error) bool {
	if err == nil {
		return false
	}
	value := strings.ToLower(strings.TrimSpace(err.Error()))
	return value == "turn canceled" || value == "turn cancelled" || strings.Contains(value, "context canceled")
}

// currentTurnWaiter 返回当前排队中的 waiter（sendMu 保证至多一个）。
func (s *session) currentTurnWaiter() chan error {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if len(s.turns) == 0 {
		return nil
	}
	return s.turns[0]
}

// armCancelWatchdog 在 interrupt ACK 之后兜底：若 waiter 在 cancelConvergeTimeout 内
// 仍没被任何 result 收口（CLI 空闲、interrupt 为 no-op），直接以「turn canceled」收口。
// 显式捕获 waiter channel 并核对它是否仍在队列，避免与任何收口路径竞争时误收别的回合。
func (s *session) armCancelWatchdog(waiter chan error) {
	if waiter == nil {
		return
	}
	time.AfterFunc(cancelConvergeTimeout, func() {
		s.forceCompleteStalledTurn(waiter, "watchdog_no_result")
	})
}

// forceCompleteStalledTurn 是共享的「强制收口」终态：显式移除指定 waiter，避免与任何
// 收口路径竞争时误收别的回合。调用方负责先把 turnInterrupted 置位（显式取消经
// markTurnInterrupted，未知-result 兜底在定时器里置位）。outcome 只用于日志判别。
func (s *session) forceCompleteStalledTurn(waiter chan error, outcome string) {
	s.turnMu.Lock()
	if !s.turnInterrupted {
		// 取消标志已被 result / 其他取消路径消费：这一轮已经按正常路径收口过，
		// 兜底不再动作，避免误收后续排队的回合。
		s.turnMu.Unlock()
		return
	}
	idx := -1
	for i, ch := range s.turns {
		if ch == waiter {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.turnMu.Unlock()
		return
	}
	s.rejectChatSteerLocked()
	s.chatTurnReady = false
	s.chatTurnCtx = nil
	s.chatTurnID = ""
	s.turns = append(s.turns[:idx], s.turns[idx+1:]...)
	if s.unknownTimerWaiter == waiter {
		s.disarmUnknownTimerLocked()
	}
	if len(s.turns) == 0 {
		s.turnInterrupted = false
	}
	s.turnMu.Unlock()
	log.Printf("[agent/claude] turn.cancel_converged session=%s outcome=%s", s.sessionKey, outcome)
	s.streamReset.Store(true)
	waiter <- errors.New("turn canceled")
}

// disarmUnknownTimerLocked 停掉未知-result 兜底定时器（调用方须持 turnMu）。
func (s *session) disarmUnknownTimerLocked() {
	if s.unknownTimer != nil {
		s.unknownTimer.Stop()
	}
	s.unknownTimer = nil
	s.unknownTimerWaiter = nil
	s.unknownTimerGen = 0
}

// armUnknownResultConvergence 为「无法关联到当前 generation 的 result」武装有限兜底收口。
//
// 只在 result 落入 result.ignored 时调用：此时既不是边界 result、内容判据也没命中，当前
// 回合的 waiter 仍在队首。此后若助手继续产出（touchTurnActivity 顺延窗口）或仍有挂起工具/
// 提问，定时器不会收口；只有彻底静默且无在途工作时，才判定为「这一代已被忽略的收尾」，
// 经取消收口状态机把 waiter 收掉 —— 把「永久 ignored」收敛成「有限窗口后收口」。
//
// 同一回合反复到达的 ignored result 不重复武装、也不顺延窗口 —— 后台通知不能无限续命。
func (s *session) armUnknownResultConvergence(waiter chan error) {
	if waiter == nil {
		return
	}
	s.turnMu.Lock()
	defer s.turnMu.Unlock()
	if s.turnInterrupted {
		return // 已武装取消：收口归 CancelCurrentTurn / armCancelWatchdog
	}
	if s.unknownTimer != nil && s.unknownTimerWaiter == waiter {
		return // 本回合已武装
	}
	s.disarmUnknownTimerLocked()
	s.unknownTimerWaiter = waiter
	s.unknownTimerGen = s.turnGen
	s.unknownLastActivity = time.Now()
	grace := unknownResultConvergeGrace
	if s.unknownConvergeGrace > 0 {
		grace = s.unknownConvergeGrace
	}
	s.unknownGrace = grace
	s.unknownTimer = time.AfterFunc(grace, func() { s.unknownResultFire(waiter) })
	log.Printf("[agent/claude] turn.unknown_result_armed session=%s gen=%d grace=%s", s.sessionKey, s.turnGen, grace)
}

// touchTurnActivity 记录一次助手真实进展（正文/工具/进度），顺延兜底收口窗口。
// 后台通知 result 不调用它 —— 它们不属于当前 generation 的进展，不能用来续命。
func (s *session) touchTurnActivity() {
	s.turnMu.Lock()
	s.unknownLastActivity = time.Now()
	if s.unknownTimer != nil {
		grace := s.unknownGrace
		if grace <= 0 {
			grace = unknownResultConvergeGrace
		}
		s.unknownTimer.Reset(grace)
	}
	s.turnMu.Unlock()
}

// unknownResultFire 是兜底定时器回调：只有在目标 waiter 仍待收口、未武装取消、无挂起
// 工具/提问、且自上次真实进展起静默满一个窗口时，才判定为「被忽略的收尾 result」并强制收口。
func (s *session) unknownResultFire(waiter chan error) {
	// 先读各自带锁的「是否仍在合法等待」，避免在 turnMu 下嵌套其它锁。
	legitWait := s.HasPendingQuestion() || s.hasAnyPendingToolCall()

	s.turnMu.Lock()
	idx := -1
	for i, w := range s.turns {
		if w == waiter {
			idx = i
			break
		}
	}
	if idx < 0 || s.turnInterrupted {
		s.disarmUnknownTimerLocked()
		s.turnMu.Unlock()
		return
	}
	if legitWait || time.Since(s.unknownLastActivity) < s.unknownGrace {
		// 合法等待（提问/工具在途）或窗口内还有进展：顺延再观察。
		s.unknownLastActivity = time.Now()
		if s.unknownTimer != nil {
			grace := s.unknownGrace
			if grace <= 0 {
				grace = unknownResultConvergeGrace
			}
			s.unknownTimer.Reset(grace)
		}
		s.turnMu.Unlock()
		return
	}
	gen := s.unknownTimerGen
	s.disarmUnknownTimerLocked()
	// 复用取消收口状态机：置武装后由共享的 forceCompleteStalledTurn 收掉这个 waiter。
	s.turnInterrupted = true
	s.turnMu.Unlock()
	log.Printf("[agent/claude] turn.cancel_converged session=%s gen=%d outcome=unknown_result_terminal", s.sessionKey, gen)
	s.forceCompleteStalledTurn(waiter, "unknown_result_terminal")
}
