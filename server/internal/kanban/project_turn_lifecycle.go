package kanban

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"log"
	"strings"
	"time"

	"mindfs/internal/brand"
)

//go:embed project_router_prompt.md
var projectRouterPrompt string

func projectRouterInstructions() string {
	return strings.TrimSpace(strings.ReplaceAll(projectRouterPrompt, "{appName}", brand.Name()))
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
