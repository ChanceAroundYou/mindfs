package claude

import (
	"testing"
	"testing/synctest"
	"time"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// backgroundResult 构造一条「无法关联到当前 generation」的后台 result：
// origin.kind=task-notification 且正文为空 —— 既不是回合边界，内容判据也不命中，
// 因此在 handleResultMessage 里必落入 result.ignored。
func backgroundResult() claudeagent.ResultMessage {
	return claudeagent.ResultMessage{
		Type:    "result",
		Subtype: "success",
		Status:  "success",
		Result:  "",
		Origin:  &claudeagent.MessageOrigin{Kind: claudeagent.MessageOriginKindTaskNotification},
	}
}

// humanResult 构造一条人类回合的终结 result（无 origin ⇒ 边界）。
func humanResult(text string) claudeagent.ResultMessage {
	return claudeagent.ResultMessage{
		Type:    "result",
		Subtype: "success",
		Status:  "success",
		Result:  text,
	}
}

// TestIgnoredResultConvergesAfterBoundedGrace 钉住核心不变量：ignored 的后台 result
// 不能永久挂起当前回合，必须在有限窗口后经取消收口状态机收口（要求 2）。
func TestIgnoredResultConvergesAfterBoundedGrace(t *testing.T) {
	s, _ := newResultTestSession()
	// 覆盖为毫秒级窗口，避免测试等待包级默认的 2 分钟。
	s.unknownConvergeGrace = 60 * time.Millisecond
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	s.handleResultMessage(backgroundResult(), nil)

	// 刚 ignored 时回合仍应在跑：ignored 本身不立即收口。
	assertTurnStillRunning(t, waiter)

	// 窗口耗尽后必须收口，且判据是「取消收口」而非正常完成。
	err := assertTurnCompleted(t, waiter)
	if !isTurnCanceledError(err) {
		t.Fatalf("ignored result converged with %v, want turn canceled", err)
	}
	// 收口后兜底定时器必须停掉，不能残留到下一轮。
	s.turnMu.Lock()
	leftover := s.unknownTimer
	s.turnMu.Unlock()
	if leftover != nil {
		t.Fatal("unknown-result timer must be disarmed after convergence")
	}
}

// TestIgnoredResultGraceResetsOnActivity 钉住「真实进展顺延窗口」：助手持续产出时
// 后台通知不能把它误杀；停滞后窗口才重新开始计时。
func TestIgnoredResultGraceResetsOnActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := newResultTestSession()
		s.unknownConvergeGrace = 40 * time.Millisecond
		waiter := make(chan error, 1)
		s.enqueueTurn(waiter)

		s.handleResultMessage(backgroundResult(), nil)

		// 累计约 6 个窗口的时间里持续有真实进展，回合不能被收口。
		deadline := time.Now().Add(240 * time.Millisecond)
		for time.Now().Before(deadline) {
			s.touchTurnActivity()
			select {
			case err := <-waiter:
				t.Fatalf("turn converged while generation still active: %v", err)
			case <-time.After(8 * time.Millisecond):
			}
		}

		// 停止产出后，仍在有限窗口内收口（不会因反复 ignored 而无限续命）。
		err := assertTurnCompleted(t, waiter)
		if !isTurnCanceledError(err) {
			t.Fatalf("stalled ignored turn converged with %v, want turn canceled", err)
		}
	})
}

// TestIgnoredResultGraceExemptWhileQuestionPending 钉住「合法等待不误杀」：
// 有挂起提问时后台 result 的窗口耗尽也不能收口；提问收口后才恢复有限收口。
func TestIgnoredResultGraceExemptWhileQuestionPending(t *testing.T) {
	s, _ := newResultTestSession()
	s.unknownConvergeGrace = 40 * time.Millisecond
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	s.handleResultMessage(backgroundResult(), nil)

	s.questionMu.Lock()
	s.questionWaits = map[string]chan askUserAnswerResult{"call-q": make(chan askUserAnswerResult, 1)}
	s.questionMu.Unlock()

	// 远超一个窗口，提问挂起期间不得收口。
	select {
	case err := <-waiter:
		t.Fatalf("turn converged while a question was pending: %v", err)
	case <-time.After(160 * time.Millisecond):
	}

	// 提问收口（无挂起工作）后，有限窗口应重新生效并收口。
	s.questionMu.Lock()
	delete(s.questionWaits, "call-q")
	s.questionMu.Unlock()

	err := assertTurnCompleted(t, waiter)
	if !isTurnCanceledError(err) {
		t.Fatalf("converged after question cleared with %v, want turn canceled", err)
	}
}

// TestIgnoredThenBoundaryResultConvergesNormally 钉住「后续边界 result 正常收口」：
// ignored 武装了兜底，但真正的人类边界 result 到达时应按正常路径收口（err=nil），
// 且兜底定时器被正常收口停掉，不会二次误收。
func TestIgnoredThenBoundaryResultConvergesNormally(t *testing.T) {
	s, _ := newResultTestSession()
	s.unknownConvergeGrace = 60 * time.Millisecond
	waiter := make(chan error, 1)
	s.enqueueTurn(waiter)

	s.handleResultMessage(backgroundResult(), nil)
	s.handleResultMessage(humanResult("all done"), nil)

	if err := assertTurnCompleted(t, waiter); err != nil {
		t.Fatalf("boundary result returned %v, want nil", err)
	}
	s.turnMu.Lock()
	leftover := s.unknownTimer
	s.turnMu.Unlock()
	if leftover != nil {
		t.Fatal("unknown-result timer must be disarmed by normal completion")
	}

	// 再等超过一个窗口：不应出现二次收口（waiter 已消费，收到即异常）。
	select {
	case err := <-waiter:
		t.Fatalf("turn converged twice: %v", err)
	case <-time.After(120 * time.Millisecond):
	}
}
