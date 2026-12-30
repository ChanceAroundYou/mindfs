package codex

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/proxy"
	"mindfs/server/internal/agent/types"
)

// routerSession is intentionally one-shot. Neither an interactive SDK client
// nor a resume ID may carry a different turn's tool set or authority.
type routerSession struct {
	compact                                             *proxy.Server
	archive                                             *fold.TurnArchive
	sessionKey, compactToken, fastService               string
	providerErr                                         error
	attach                                              func(int) error
	command, endpoint, key, model, effort, instructions string
	tools                                               []types.ToolSpec
	mu                                                  sync.Mutex
	update                                              func(types.Event)
	used                                                bool
	cancel                                              context.CancelFunc
}

var routerName = regexp.MustCompile(`^router_[a-z0-9_]+$`)

func validRouterName(name string) bool {
	read, write := types.ProjectToolClass(name)
	return read || write || routerName.MatchString(name)
}

func NewRouterSession(command, base, key string, in types.OpenSessionInput, compact *proxy.Server) (types.Session, error) {
	p := in.ToolPolicy
	if p == nil || !p.DenyByDefault || p.BuiltinTools == nil || *p.BuiltinTools != "" || len(in.Tools) == 0 {
		return nil, errors.New("Codex router requires explicit tools and disabled builtins")
	}
	seen := map[string]bool{}
	for _, t := range in.Tools {
		if !validRouterName(t.Name) || seen[t.Name] || t.Handler == nil || t.InputSchema == nil || !p.Allows(types.RouterToolPrefix+t.Name) {
			return nil, fmt.Errorf("invalid or denied Codex router tool %q", t.Name)
		}
		seen[t.Name] = true
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(key) == "" {
		return nil, errors.New("Codex router requires a configured Responses endpoint and provider credential")
	}
	if command == "" {
		command = "codex"
	}
	if harnessModelArg(in.Model) == "" || strings.TrimSpace(in.DeveloperInstructions) == "" {
		return nil, errors.New("Codex router requires model and instructions")
	}
	return &routerSession{compact: compact, archive: in.ProjectTurnArchive(), sessionKey: in.SessionKey, command: command, endpoint: u.JoinPath("responses").String(), key: key, model: in.Model, effort: in.Effort, fastService: in.FastService, instructions: in.DeveloperInstructions, tools: append([]types.ToolSpec(nil), in.Tools...)}, nil
}

func (s *routerSession) OnProcessStart(attach func(int) error) { s.attach = attach }

func (s *routerSession) SendMessage(parent context.Context, content string) error {
	s.mu.Lock()
	if s.used {
		s.mu.Unlock()
		return errors.New("Codex router session already consumed")
	}
	ctx, abort := context.WithCancelCause(parent)
	cancel := func() { abort(context.Canceled) }
	s.used, s.cancel = true, cancel
	s.mu.Unlock()
	defer cancel()
	home, err := os.MkdirTemp("", "mindfs-codex-router-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	address, stop, err := s.startProvider(ctx, abort)
	if err != nil {
		return err
	}
	defer stop()
	cmd := exec.CommandContext(ctx, s.command, "app-server")
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "CODEX_HOME=" + home, "USERPROFILE=" + home, "LANG=C.UTF-8"}
	for _, k := range []string{"SYSTEMROOT", "WINDIR", "TEMP", "TMP"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if err := writeRouterProfile(home, address); err != nil {
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Codex router: %w", err)
	}
	defer func() { cancel(); _ = input.Close(); _ = cmd.Wait() }()
	if s.attach != nil {
		if err := s.attach(cmd.Process.Pid); err != nil {
			return fmt.Errorf("guard Codex router process: %w", err)
		}
	}
	err = s.exchange(ctx, output, input, content)
	if stats := types.ReviewOutputFromContext(ctx); stats != nil {
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			stats.RecordFailure(stats.Requests.Load(), "turn", "deadline")
		case ctx.Err() != nil:
			stats.RecordFailure(stats.Requests.Load(), "turn", "canceled")
		case err == nil:
			stats.TurnDone.Add(1)
		}
	}
	if ctx.Err() != nil {
		if parent.Err() != nil {
			return parent.Err()
		}
		return context.Cause(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && s.providerErr != nil {
		return fmt.Errorf("%w: %w", err, s.providerErr)
	}
	return err
}

func (s *routerSession) emit(t types.EventType, data any) {
	s.mu.Lock()
	f := s.update
	s.mu.Unlock()
	if f != nil {
		f(types.Event{Type: t, Data: data})
	}
}
func (s *routerSession) OnUpdate(f func(types.Event)) { s.mu.Lock(); defer s.mu.Unlock(); s.update = f }
func (s *routerSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = true
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}
func (s *routerSession) CancelCurrentTurn() error { return s.Close() }
func (s *routerSession) CurrentModel() string     { return s.model }
func (s *routerSession) SessionID() string        { return "" }
func (s *routerSession) ContextWindow(context.Context) (types.ContextWindow, error) {
	return types.ContextWindow{}, nil
}
func (s *routerSession) ListModels(context.Context) (types.ModelList, error) {
	return types.ModelList{CurrentModelID: s.model}, nil
}
func (s *routerSession) ListModes(context.Context) (types.ModeList, error) {
	return types.ModeList{}, nil
}
func (s *routerSession) ListCommands(context.Context) (types.CommandList, error) {
	return types.CommandList{}, nil
}

var errRouterImmutable = errors.New("Codex router settings are fixed for this turn")

func (s *routerSession) SetMode(context.Context, string) error   { return errRouterImmutable }
func (s *routerSession) SetModel(context.Context, string) error  { return errRouterImmutable }
func (s *routerSession) SetPlanMode(context.Context, bool) error { return errRouterImmutable }
func (s *routerSession) AnswerQuestion(context.Context, types.AskUserAnswer) error {
	return errRouterImmutable
}
