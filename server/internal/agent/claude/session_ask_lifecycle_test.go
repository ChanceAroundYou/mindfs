package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	types "mindfs/server/internal/agent/types"

	claudeagent "github.com/roasbeef/claude-agent-sdk-go"
)

// 本文件钉住 AskUser 按 call ID 关联的生命周期（需求 3）：
// created→visible→answer_submitted→answer_accepted→tool_terminal，
// 以及早答、错 ID、重复答、取消、重启清理、历史终态不复活。

func TestAnswerSecondSubmissionRejectedKeepsFirst(t *testing.T) {
	s := newAskUserTestSession()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := startReplayAsk(ctx, s, "call_dup")
	first := types.AskUserAnswer{ToolUseID: "call_dup", Answers: map[string]string{"q_0": "first", "q_1": "备注"}}
	if err := s.AnswerQuestion(ctx, first); err != nil {
		t.Fatalf("首答被拒：%v", err)
	}
	retryCtx, stop := context.WithTimeout(ctx, 80*time.Millisecond)
	defer stop()
	second := types.AskUserAnswer{ToolUseID: "call_dup", Answers: map[string]string{"q_0": "second", "q_1": "备注"}}
	if err := s.AnswerQuestion(retryCtx, second); err == nil {
		t.Fatal("重复答案必须被拒，不能覆盖已接受的答案")
	}
	allow, ok := (<-done).(claudeagent.PermissionAllow)
	if !ok || allow.UpdatedInput["answers"].(map[string]string)["颜色？"] != "first" {
		t.Fatalf("已接受答案被覆盖：%#v", allow)
	}
}

func TestAnswerAfterToolTerminalRejected(t *testing.T) {
	shrinkAskUserWaiterGrace(t, 30*time.Millisecond)
	s := newAskUserTestSession()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := startReplayAsk(ctx, s, "call_term")
	answer := types.AskUserAnswer{ToolUseID: "call_term", Answers: map[string]string{"q_0": "蓝", "q_1": "明天"}}
	if err := s.AnswerQuestion(ctx, answer); err != nil {
		t.Fatalf("应答被拒：%v", err)
	}
	<-done

	// 终态之后的迟到答案必须按 call ID 被拒（历史完成不得复活）。
	err := s.AnswerQuestion(context.Background(), answer)
	if err == nil || !strings.Contains(err.Error(), "not pending") {
		t.Fatalf("迟到答案应被拒，实际：%v", err)
	}
}

func TestCancelPendingQuestionsByCallID(t *testing.T) {
	shrinkAskUserWaiterGrace(t, 30*time.Millisecond)
	s := newAskUserTestSession()
	waiter := make(chan askUserAnswerResult, 1)
	s.questionMu.Lock()
	s.questionWaits["call_cancel"] = waiter
	s.questionMu.Unlock()

	s.cancelPendingQuestions(errors.New("turn canceled"))

	select {
	case result := <-waiter:
		if result.err == nil {
			t.Fatal("取消必须给等待方投递错误")
		}
	default:
		t.Fatal("取消未投递到对应 call ID 的 waiter")
	}
	if s.HasPendingQuestion() {
		t.Fatal("取消后不应再有待答提问")
	}

	// 取消后对已收口的 call 再提交答案必须被拒。
	err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "call_cancel",
		Answers:   map[string]string{"q": "late"},
	})
	if err == nil {
		t.Fatal("取消收口后的答案必须被拒")
	}
}

func TestFreshSessionHasNoAnswerableQuestions(t *testing.T) {
	shrinkAskUserWaiterGrace(t, 30*time.Millisecond)
	s := newAskUserTestSession()
	if s.HasPendingQuestion() {
		t.Fatal("新建会话不应有待答提问")
	}
	err := s.AnswerQuestion(context.Background(), types.AskUserAnswer{
		ToolUseID: "call_none",
		Answers:   map[string]string{"q": "a"},
	})
	if err == nil || !strings.Contains(err.Error(), "not pending") {
		t.Fatalf("无对应提问的答案应被拒，实际：%v", err)
	}
}

func TestAskUserCardEmittedOncePerCallID(t *testing.T) {
	s := newAskUserTestSession()
	if !s.claimAskUserEmit("call_x") {
		t.Fatal("首次发射应放行")
	}
	// 历史完成/迟到事件不得让同一张卡复活（重复发射即重复渲染）。
	if s.claimAskUserEmit("call_x") {
		t.Fatal("同一 call ID 不得重复发射卡片")
	}
	if !s.claimAskUserEmit("call_y") {
		t.Fatal("新的 call ID 应放行")
	}
}
