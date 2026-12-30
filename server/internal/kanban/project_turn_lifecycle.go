package kanban

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"log"
	"strings"
	"time"

	"mindfs/internal/agentskills"
	"mindfs/internal/brand"
	"mindfs/server/internal/agent/types"
)

//go:embed project_router_prompt.md
var projectRouterPrompt string

// Read only the compiled skill. The materialized copies belong to CLI clients.
// Hash the same assembled text that both foreground and event turns receive.
var projectRouterSkill = func() string {
	raw, err := agentskills.Get("mindfs-project-router")
	_, body, ok := strings.Cut(raw, "\n---\n")
	if err != nil || !ok || strings.TrimSpace(body) == "" {
		panic("missing built-in mindfs-project-router skill body")
	}
	return strings.TrimSpace(body)
}()

func projectRouterInstructions() string {
	return strings.TrimSpace(strings.ReplaceAll(projectRouterPrompt, "{appName}", brand.Name())) + "\n\n" + projectRouterSkill
}

func projectRouterPromptHash() string {
	sum := sha256.Sum256([]byte(projectRouterInstructions()))
	return hex.EncodeToString(sum[:6])
}

// 等待同一上下文的调用可独立撤回。只有成功取得执行权的调用才能释放它。
type projectTurnGate chan struct{}

func (rs *RouterService) projectGate(key string) projectTurnGate {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.projectGates == nil {
		rs.projectGates = make(map[string]projectTurnGate)
	}
	gate := rs.projectGates[key]
	if gate == nil {
		gate = make(projectTurnGate, 1)
		rs.projectGates[key] = gate
	}
	return gate
}

func (g projectTurnGate) acquire(ctx context.Context, closed <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-closed:
		return context.Canceled
	case g <- struct{}{}:
	}
	// 当锁同时可用且取消信号已到达，不能继续创建回合。
	select {
	case <-ctx.Done():
		g.release()
		return ctx.Err()
	case <-closed:
		g.release()
		return context.Canceled
	default:
		return nil
	}
}

func (g projectTurnGate) release() { <-g }

// 只接受调用方明确给出的时限。服务退出与上游取消同样终止回合。
func (rs *RouterService) projectRunContext(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	var ctx context.Context
	var cancel context.CancelFunc
	if limit > 0 {
		ctx, cancel = context.WithTimeout(parent, limit)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	go func() {
		select {
		case <-rs.closed:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// ObserveActivity 只记录运行信号，不推断任务进展、交付或失败。
func (t *ProjectContextTurn) ObserveActivity() {
	t.mu.Lock()
	t.lastActivity = time.Now()
	t.quietReported = false
	t.mu.Unlock()
}

// Only the active dialog owns this transient state. Never infer it from
// previous messages, queued deliveries, or questions on managed tasks.
type replyActivity struct {
	phase       types.RouterActivity
	running     int
	question    string
	sendStarted bool
}

// MarkProjectSendStarted marks entry into SendMessage, not proof of delivery.
func (t *ProjectContextTurn) MarkProjectSendStarted() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reply.sendStarted = true
}
func (t *ProjectContextTurn) projectSendStarted() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.reply.sendStarted
}

func (t *ProjectContextTurn) SetReplyActivity(phase types.RouterActivity) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reply.phase = phase
}

// Count the actual handlers. A parallel call may still be running after
// another finishes, and a prior text delta cannot describe the next step.
func (t *ProjectContextTurn) BeginReplyTool() func() {
	t.mu.Lock()
	t.reply.running++
	t.reply.phase = ""
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		t.reply.running--
		t.mu.Unlock()
	}
}

func (t *ProjectContextTurn) SetReplyQuestion(id string, awaiting bool) {
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if awaiting {
		t.reply.question = id
		t.reply.phase = ""
	} else if t.reply.question == id {
		t.reply.question = ""
	}
}

func (s *Service) WorkspaceActivity(c ProjectContext, messageID string) string {
	if c.ContextKey != ProjectMainContextKey || messageID == "" {
		return ""
	}
	turn := s.workspaceTurn(c)
	if turn == nil || turn.TurnID != "dialog:"+messageID {
		return ""
	}
	turn.mu.RLock()
	defer turn.mu.RUnlock()
	select {
	case <-turn.done:
		return ""
	default:
	}
	return turn.reply.activity()
}

func (r replyActivity) activity() string {
	switch {
	case r.question != "":
		return "awaiting"
	case r.running > 0:
		return "tool"
	default:
		return string(r.phase)
	}
}

// 空闲检查只做诊断，每个无事件区间只报告一次。不能取消回合、调用模型或重派。
func (rs *RouterService) checkQuietProjectTurns(now time.Time) {
	rs.mu.Lock()
	turns := make([]*ProjectContextTurn, 0, len(rs.projectTurns))
	for _, t := range rs.projectTurns {
		turns = append(turns, t)
	}
	rs.mu.Unlock()
	for _, t := range turns {
		t.mu.Lock()
		quiet := now.Sub(t.lastActivity)
		report := !t.quietReported && quiet >= 5*time.Minute
		if report {
			t.quietReported = true
		}
		t.mu.Unlock()
		if report {
			log.Printf("[router] project_context.quiet project=%s context=%s turn=%s idle=%s", t.ProjectID, t.ContextKey, t.TurnID, quiet)
		}
	}
}
