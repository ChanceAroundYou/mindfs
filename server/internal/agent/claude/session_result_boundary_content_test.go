package claude

import (
	"strings"
	"testing"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// 判据 A：非人类来源的 result 若正文与本轮已流出的助手正文尾部逐字节一致，
// 它就是这一轮的终结 result。
//
// 现象（2026-12-10 pc-wsl 实测，会话 1795153550-b2ba5c5c4723 / llm-deploy）：
// 任务 19:23:43 就跑完了，前端「运行中」一直亮到 19:55:29 空闲看门狗兜底，
// 多亮 31 分 46 秒。
//
// 根因：result 的 origin 抄的是**驱动这次 generation 的命令**，不是「这条 result
// 属于谁」。用户在 CLI 忙时发的消息会被折叠进正在跑的 generation
// （转录 `queue-operation remove reason="absorbed_mid_turn"`），那次 generation 由
// 后台任务通知驱动，收尾 result 因此带 origin.kind=task-notification —— 白名单拒收
// ⇒ waiter 永不收口 ⇒ pending 灯常亮。
//
// 实测命中样本：result_len=1538 字节，与转录里助手收尾回答的 856 个汉字逐字节相同。
//
// 为什么不用「静默 N 分钟」当判据：常数选不好会误杀长工具调用；内容比对只在
// 「正文确实已流出且逐字对得上」时收口，失效时退回现状，不会更差。

// 命中：本轮已流出收尾正文，随后到达的 task-notification result 正文与之一致 ⇒ 收口。
func TestResultBoundaryByContentConvergesTurn(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	const finalAnswer = "Windows 真机 UI 测试完成并已提交（b108764）。"
	s.emitMessageChunk(finalAnswer)

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Result:  finalAnswer,
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)

	if !hasMessageDone(*events) {
		t.Fatalf("no message_done: content-matched result did not converge the turn")
	}
	if err := assertTurnCompleted(t, waiter); err != nil {
		t.Fatalf("turn err = %v, want nil", err)
	}
}

// 不命中就继续等：幽灵通知（派发型短通知）的正文不是本轮正文，绝不收口。
// 这一条钉住 G-KG 的幽灵回合不回退。
func TestResultBoundaryByContentRequiresMatchingText(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	s.emitMessageChunk("正在跑 Windows 真机测试。")

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Result:  "Task 子代理已派发。",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)

	if hasMessageDone(*events) {
		t.Fatalf("emitted message_done for a non-matching notification result")
	}
	assertTurnStillRunning(t, waiter)
}

// 子代理正文不进比对尾：它是独立卡片，不是这一轮的收尾回答。
func TestResultBoundaryByContentIgnoresSubagentText(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	s.emitMessageChunkWithMeta("子代理的中间报告。", subagentMeta{TaskID: "task-1"})

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Result:  "子代理的中间报告。",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)

	if hasMessageDone(*events) {
		t.Fatalf("subagent text leaked into the boundary tail")
	}
	assertTurnStillRunning(t, waiter)
}

// 收口即清尾：上一轮的收尾正文不得让下一回合开头到达的同文通知收口。
func TestResultBoundaryByContentTailClearedAfterTurn(t *testing.T) {
	s, _ := newResultTestSession()
	first := make(chan error, 1)
	s.enqueueTurn(first)

	const answer = "本轮收尾正文。"
	s.emitMessageChunk(answer)
	s.handleResultMessage(claudeagent.ResultMessage{Subtype: "success", Result: answer}, nil)
	if err := assertTurnCompleted(t, first); err != nil {
		t.Fatalf("first turn err = %v, want nil", err)
	}

	second := make(chan error, 1)
	s.enqueueTurn(second)
	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Result:  answer,
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)
	assertTurnStillRunning(t, second)
}

// 空正文永不命中：没有正文就没有可比对的收尾。
func TestResultBoundaryByContentEmptyResultNeverMatches(t *testing.T) {
	s, events := newResultTestSession()
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)
	s.emitMessageChunk("本轮正文。")

	s.handleResultMessage(claudeagent.ResultMessage{
		Subtype: "success",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}, nil)

	if hasMessageDone(*events) {
		t.Fatalf("emitted message_done for an empty-content notification result")
	}
	assertTurnStillRunning(t, waiter)
}

// 尾部有界：长回合不把整轮正文攒在内存里，同时仍能比对收尾正文。
func TestTurnTextTailKeepsOnlyTail(t *testing.T) {
	var tail turnTextTail
	tail.append("AAAA")
	tail.append(strings.Repeat("B", turnTextTailLimit))

	if got := len(tail.buf); got > turnTextTailLimit {
		t.Fatalf("tail len = %d, want <= %d", got, turnTextTailLimit)
	}
	if !tail.matchesResultText(strings.Repeat("B", turnTextTailLimit-8)) {
		t.Fatalf("tail did not match its own suffix")
	}
	if tail.matchesResultText("AAAA") {
		t.Fatalf("evicted prefix still matches")
	}
}
