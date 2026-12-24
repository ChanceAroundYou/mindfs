package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// lcOwnerIndex 是 ProjectOwnerIndex 端口的隔离假实现：记录负责人/上下文绑定，
// 并像控制端那样拒绝给项目另立第二负责人。
type lcOwnerIndex struct {
	mu       sync.Mutex
	owners   map[string]string
	assigned []string
	contexts []string
}

func (f *lcOwnerIndex) AssignProjectOwner(ref projectref.ProjectRef, ownerID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = map[string]string{}
	}
	if existing := f.owners[ref.ProjectID]; existing != "" && existing != ownerID {
		return ErrProjectOwnerConflict
	}
	f.owners[ref.ProjectID] = ownerID
	f.assigned = append(f.assigned, ownerID)
	return nil
}

func (f *lcOwnerIndex) BindProjectContext(ref projectref.ProjectRef, contextKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners[ref.ProjectID] == "" {
		return errors.New("project owner missing")
	}
	f.contexts = append(f.contexts, ref.ProjectID+":"+contextKey)
	return nil
}

type lcContextAgent struct {
	mu       sync.Mutex
	barrier  bool
	starts   chan string
	releases map[string]chan struct{}
	closed   []string
}

func newLCContextAgent(barrier bool) *lcContextAgent {
	a := &lcContextAgent{barrier: barrier, releases: map[string]chan struct{}{}}
	if barrier {
		a.starts = make(chan string, 16)
	}
	return a
}

func (a *lcContextAgent) releaseChannel(key string) chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releases == nil {
		a.releases = map[string]chan struct{}{}
	}
	ch := a.releases[key]
	if ch == nil {
		ch = make(chan struct{}, 8)
		a.releases[key] = ch
	}
	return ch
}

func (a *lcContextAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	turn, ok := ProjectContextTurnFromContext(ctx)
	if !ok || turn == nil {
		return RouterAgentResult{}, errors.New("project context turn missing from agent ctx")
	}
	key := turn.ContextKey
	if a.barrier {
		select {
		case a.starts <- key:
		case <-ctx.Done():
			return RouterAgentResult{}, ctx.Err()
		}
		select {
		case <-a.releaseChannel(key):
		case <-ctx.Done():
			return RouterAgentResult{}, ctx.Err()
		}
	}
	return RouterAgentResult{
		SessionKey: req.SessionKey,
		FinalText:  "reply:" + key,
		ConfigDir:  "cfg:" + key,
		Cwd:        "cwd:" + key,
	}, nil
}

func (a *lcContextAgent) CloseRouterSession(_ context.Context, _ string, sessionKey string) error {
	a.mu.Lock()
	a.closed = append(a.closed, sessionKey)
	a.mu.Unlock()
	return nil
}

func (a *lcContextAgent) waitStart(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-a.starts:
		if got != want {
			t.Fatalf("started context = %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for context %q to start", want)
	}
}

func newLCService(t *testing.T, agent RouterAgent) (*Service, *RouterService, string) {
	t.Helper()
	svc, root := newTestService(t, nil)
	svc.SetRouterConfig(RouterConfig{
		Mode:      RouterModeShadow,
		Agent:     "claude",
		Effort:    "low",
		IdleClose: time.Hour,
	}.Normalized())
	svc.SetRouterAgent(agent)
	rs := svc.RouterServiceForRoot(root.ID)
	if rs == nil {
		t.Fatal("RouterServiceForRoot returned nil")
	}
	t.Cleanup(rs.Close)
	return svc, rs, root.ID
}

func lcRef(rootID, projectID, instance string) projectref.ProjectRef {
	return projectref.ProjectRef{
		ProjectID: projectID, NodeID: "node-lc", RootID: rootID,
		RootInstance: instance, Revision: 1,
	}
}

type lcRunOutcome struct {
	res ProjectContextRunResult
	err error
}

func lcRunAsync(rs *RouterService, ref projectref.ProjectRef, contextKey, prompt string) <-chan lcRunOutcome {
	ch := make(chan lcRunOutcome, 1)
	go func() {
		res, err := rs.RunProjectContextTurn(context.Background(), ProjectContextRunInput{
			Ref: ref, ContextKey: contextKey, Prompt: prompt, PromptHash: "lc-prompt-hash",
			Timeout: 5 * time.Second,
		})
		ch <- lcRunOutcome{res: res, err: err}
	}()
	return ch
}

func lcAwait(t *testing.T, ch <-chan lcRunOutcome) lcRunOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for project context turn")
		return lcRunOutcome{}
	}
}
