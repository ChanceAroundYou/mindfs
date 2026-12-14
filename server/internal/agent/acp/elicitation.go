package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// dshUserQuestionsMetaKey 是 openma 适配器在 elicitation/create 的 _meta 里携带题目的键名。
const dshUserQuestionsMetaKey = "dsh.userQuestions"

// elicitationBindWait 是等待 tool_call 通知落地的窗口。
//
// ACP SDK 对 request 立即开 goroutine 处理，session/update 通知却走队列由另一个
// goroutine 顺序处理（connection.go 的 receive/processNotifications），所以
// elicitation/create 可能比对应的 tool_call 通知先到。题目 id 与文本在两边
// 逐字相同，用这个窗口轮询就能稳定关联上。
//
// 是 var 而不是 const：测试要把它调短，否则每条「等不到就放弃」的用例都要真等 2s。
var (
	elicitationBindWait = 2 * time.Second
	// elicitationBindPoll 是轮询间隔。
	elicitationBindPoll = 20 * time.Millisecond
)

// pendingAskUser 是「已渲染成 ask_user 卡、正在等用户回答」的提问。
//
// CUSTOM(G-AS): ACP 侧没有上游对应实现。dsh 的 ask_user_question 走 ACP elicitation，
// mindfs 必须自己把工具卡、提问请求与答案回传接起来。
type pendingAskUser struct {
	callID     string // ACP toolCallId，也是前端 tool_use_id
	sessionKey string
	questions  []elicitationQuestion
	waiter     chan elicitationResult
	bound      bool
	// CUSTOM(G-ZJ): antigravity 没有 elicitation 通道，ask_question 走
	// session/request_permission 挂起。answerViaPermission 非 nil 时，waiter
	// 收到的是前端自由答案（q_<i> → label），由 permission handler 翻译成
	// agy 的 optionId 再应答；dsh 路径保持 elicitationResult.content。
	permissionOptions []acpsdk.PermissionOption
	permissionCtxDone <-chan struct{}
	permissionDone    chan struct{}
}

// elicitationQuestion 是归一化后的题目。Options 只存 Label，下标即 option_<j> 的 j。
type elicitationQuestion struct {
	ID          string
	Question    string
	Header      string
	Options     []string
	MultiSelect bool
}

func (q elicitationQuestion) hasOptions() bool { return len(q.Options) > 0 }

// elicitationResult 是答案或取消。content 为空表示 decline / cancel。
type elicitationResult struct {
	content map[string]any
	// CUSTOM(G-ZJ): 前端原始答案（q_<i> → label）。permission 路径靠它选 optionId；
	// elicitation 路径不用（content 已是编码好的表单）。
	answers map[string]string
}

// dshUserQuestionsPayload 是 _meta["dsh.userQuestions"] 的形状。
//
// 注意 multiSelect 是**驼峰**：_meta 里的题目来自 user-questions 这条 seam 的对象
// （`@deepseek-ai/dsh-tool-ask-user` 把工具参数 `multi_select` 转成 `multiSelect` 后再
// 交给 seam，openma 适配器原样塞进 _meta），而工具卡 rawInput 里是工具参数的
// 蛇形 `multi_select`。两个来源的大小写不同，别照抄。
type dshUserQuestionsPayload struct {
	Version   int                      `json:"version"`
	Questions []dshUserQuestionPayload `json:"questions"`
}

type dshUserQuestionPayload struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Header   string `json:"header"`
	Options  []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
	MultiSelect bool `json:"multiSelect"`
}

// registerPendingAskUser 把一张 ask_user 卡登记为「在等回答」。
//
// first-wins：同一 callID 的后续 tool_call_update 不覆盖已登记的条目，否则已经绑定到
// 该条目的 elicitation 会丢 waiter。
func (p *Process) registerPendingAskUser(callID, sessionKey string, questions []elicitationQuestion) {
	callID = strings.TrimSpace(callID)
	if callID == "" || len(questions) == 0 {
		return
	}
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	if _, exists := p.pendingAskUserByCallID[callID]; exists {
		return
	}
	p.pendingAskUserByCallID[callID] = &pendingAskUser{
		callID:     callID,
		sessionKey: sessionKey,
		questions:  questions,
		waiter:     make(chan elicitationResult, 1),
	}
}

// reapPendingAskUser 在工具卡进入终态时清理条目。
//
// 已绑定的条目也要清：工具卡进终态说明 agent 已经不再等这个答案了（正常路径下
// AnswerElicitation 早就把条目删掉了，能在这里还看到 bound 条目，就是「提问被放弃」
// 或「handler 的 ctx 先被取消」）。同时要往 waiter 投一个空结果把它放出来 ——
// 否则 handler 会一直阻塞到连接关闭。
func (p *Process) reapPendingAskUser(callID, status string) {
	switch status {
	case "completed", "failed":
	default:
		return
	}
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return
	}
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	entry, ok := p.pendingAskUserByCallID[callID]
	if !ok {
		return
	}
	delete(p.pendingAskUserByCallID, callID)
	if entry.bound {
		// waiter 容量 1，且「先删后投」保证这里不会阻塞。
		entry.waiter <- elicitationResult{}
	}
}

// releasePendingAskUser 由 handler 自己释放条目（它已经在读了，不需要再投递）。
//
// 只在表里还是**同一个**条目时才删：first-wins 保证条目在表期间不会被换掉，
// 但比较指针能把「已经删过又重新登记」这种未来改动也挡住。
func (p *Process) releasePendingAskUser(entry *pendingAskUser) {
	if entry == nil {
		return
	}
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	if current, ok := p.pendingAskUserByCallID[entry.callID]; ok && current == entry {
		delete(p.pendingAskUserByCallID, entry.callID)
	}
}

// bindElicitation 把一次 elicitation/create 关联到一张在等的 ask_user 卡。
//
// 关联键是题目 id + 题目文本（两边逐字相同）。
//
// 刻意**不做**「只剩一张卡就绑它」的兜底：并发提问时，A 的卡已登记、B 的 elicitation
// 先到，兜底会把 B 的答案投给 A —— 答错题比答不上更糟。等待窗口已经覆盖了
// 「tool_call 通知还在 SDK 队列里」这个真正的时序问题；窗口内等不到就返回 nil，
// 由调用方回 Decline（fail-safe，agent 收到的是「用户取消提问」）。
func (p *Process) bindElicitation(questions []elicitationQuestion) *pendingAskUser {
	deadline := time.Now().Add(elicitationBindWait)
	for {
		if entry := p.matchAndBindPendingAskUser(questions); entry != nil {
			return entry
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(elicitationBindPoll)
	}
}

// matchAndBindPendingAskUser 在**同一把锁**里完成匹配与占位。
//
// 拆成「先匹配、再置 bound」两步会让两个并发的 elicitation（不同会话问了同一道题）
// 同时匹配到同一条目、一起等同一个 waiter —— 一个拿到答案，另一个只能等到 ctx 取消。
func (p *Process) matchAndBindPendingAskUser(questions []elicitationQuestion) *pendingAskUser {
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	for _, entry := range p.pendingAskUserByCallID {
		if entry.bound {
			continue
		}
		if elicitationQuestionsMatch(entry.questions, questions) {
			entry.bound = true
			return entry
		}
	}
	return nil
}

func elicitationQuestionsMatch(a, b []elicitationQuestion) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Question != b[i].Question {
			return false
		}
	}
	return true
}

// CUSTOM(G-ZJ): antigravity 的 ask_question 没有 elicitation 通道，它在
// session/request_permission 里挂起，等客户端选中一个 permission option 后
// 才继续（optionId 即答案序号的载体，name 是选项原文）。这里把 permission
// 请求绑到工具卡登记的 pending 条目上，真正的答案等 AnswerElicitation 到达
// 后再翻译：答案不在选项里则 reject，ctx 结束则 cancel，两条都让 agy 收尾
// 而不是挂死。
func (p *Process) waitPermissionAskUser(ctx context.Context, callID string, options []acpsdk.PermissionOption) acpsdk.RequestPermissionResponse {
	cancelled := acpsdk.RequestPermissionResponse{Outcome: acpsdk.RequestPermissionOutcome{Cancelled: &acpsdk.RequestPermissionOutcomeCancelled{}}}
	p.elicitationMu.Lock()
	entry, ok := p.pendingAskUserByCallID[callID]
	if !ok {
		p.elicitationMu.Unlock()
		return cancelled
	}
	entry.permissionOptions = options
	entry.permissionCtxDone = ctx.Done()
	closeOnce := make(chan struct{})
	entry.permissionDone = closeOnce
	sessionKey := entry.sessionKey
	p.elicitationMu.Unlock()
	defer func() {
		p.elicitationMu.Lock()
		cur := p.pendingAskUserByCallID[callID]
		if cur == entry {
			cur.permissionOptions = nil
			cur.permissionCtxDone = nil
			cur.permissionDone = nil
		}
		p.elicitationMu.Unlock()
		close(closeOnce)
	}()
	p.logElicitation("permission_bind", sessionKey, callID)

	select {
	case res := <-entry.waiter:
		answer := res.answers["q_0"]
		for _, opt := range options {
			if opt.Name == answer && (opt.Kind == acpsdk.PermissionOptionKindAllowOnce || opt.Kind == acpsdk.PermissionOptionKindAllowAlways) {
				return acpsdk.RequestPermissionResponse{Outcome: acpsdk.RequestPermissionOutcome{Selected: &acpsdk.RequestPermissionOutcomeSelected{OptionId: opt.OptionId, Outcome: "selected"}}}
			}
		}
		p.logElicitation("permission_unmatched", sessionKey, callID, "answer=", answer)
		return acpsdk.RequestPermissionResponse{Outcome: acpsdk.RequestPermissionOutcome{Selected: &acpsdk.RequestPermissionOutcomeSelected{OptionId: acpsdk.PermissionOptionId(""), Outcome: "selected"}}}
	case <-ctx.Done():
		p.logElicitation("permission_context_done", sessionKey, callID)
		return cancelled
	}
}

// AnswerElicitation 把前端提交的答案编码成 elicitation content，投递给挂起的提问。
func (p *Process) AnswerElicitation(ctx context.Context, callID string, answers map[string]string) error {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return errors.New("toolUseId required")
	}
	normalized := make(map[string]string, len(answers))
	for key, value := range answers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key != "" && value != "" {
			normalized[key] = value
		}
	}
	if len(normalized) == 0 {
		return errors.New("answers required")
	}

	p.elicitationMu.Lock()
	entry, ok := p.pendingAskUserByCallID[callID]
	if ok {
		delete(p.pendingAskUserByCallID, callID)
	}
	p.elicitationMu.Unlock()
	if !ok {
		// CUSTOM(G-ZJ): permission 绑定期间条目被 waitPermissionAskUser
		// 的 defer 影子引用持有者仍在表里等 waiter —— 删表条目后 waiter
		// 仍可达，答案能送达正在挂起的 permission handler。
		return fmt.Errorf("question is not pending: %s", callID)
	}

	select {
	case entry.waiter <- elicitationResult{content: elicitationContent(entry.questions, normalized), answers: normalized}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cancelPendingAskUser 把某会话名下所有挂起的提问按「用户取消」回给 agent。
func (p *Process) cancelPendingAskUser(sessionKey string) {
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	for callID, entry := range p.pendingAskUserByCallID {
		if entry.sessionKey != sessionKey {
			continue
		}
		delete(p.pendingAskUserByCallID, callID)
		entry.waiter <- elicitationResult{}
	}
}

// dropAllPendingAskUser 在进程收尾时清空所有挂起的提问，避免 goroutine 泄漏。
func (p *Process) dropAllPendingAskUser() {
	p.elicitationMu.Lock()
	defer p.elicitationMu.Unlock()
	for callID, entry := range p.pendingAskUserByCallID {
		delete(p.pendingAskUserByCallID, callID)
		entry.waiter <- elicitationResult{}
	}
}

// acpAskUserQuestions 从 ACP 工具卡的 rawInput 里认出 dsh 的 ask_user_question。
//
// 判定只看结构（questions 是非空数组、每项有 question），不看 title/kind ——
// 适配器把 ask_user_question 归成 facts("other","ask_user_question")，title 就是工具名，
// 但 presentCall 在 mindfs-acp profile 里没接线，所以 title 稳定；不依赖它更稳。
