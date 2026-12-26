package kanban

import (
	"context"
	"errors"
	"log"
	"sort"
	"sync"
	"time"
)

// Project Router 2b（G-WTQ）：项目主对话派发监督。
//
// 只在服务显式装配授权后启用：启动时恢复 project_owners 与 project_contexts
// 一致的权威主上下文；运行期由 EnsureProjectContext 提交后的通知与低频补查
// 发现新增和换绑。每个有效 binding 最多一个消费者；换绑或取消时旧循环退出。
// 真实执行错误按有界退避重试；已 consumed 的未知结果不会被重新派发。

const (
	projectDialogSupervisorReconcile = time.Second
	projectDialogBackoffBase         = 250 * time.Millisecond
	projectDialogBackoffMax          = 5 * time.Second
	projectDialogStableRun           = 30 * time.Second
)

const (
	ProjectDialogDispatcherStateRunning      = "running"
	ProjectDialogDispatcherStateBackoff      = "backoff"
	ProjectDialogDispatcherStateUnauthorized = "unauthorized"
	ProjectDialogDispatcherStateUnavailable  = "unavailable"
	ProjectDialogDispatcherStateStale        = "stale"
)

type ProjectDialogDispatcherStatus struct {
	RootID       string
	ProjectID    string
	ContextKey   string
	Revision     int64
	RootInstance string
	SessionKey   string
	State        string
	Active       bool
	Attempts     int
	LastError    string
	NextRetryAt  time.Time
}

type projectDialogSupervisorKey struct {
	rootID, projectID, contextKey string
}

type projectDialogDesired struct {
	context ProjectContext
	authErr error
}

type projectDialogSupervisorEntry struct {
	binding         ProjectContext
	state           string
	lastErr         string
	attempts        int
	retryAt         time.Time
	cancel          context.CancelFunc
	generation      uint64
	stopping        bool
	desired         *ProjectContext
	deleteAfterStop bool
	startedAt       time.Time
}

type projectDialogLoopResult struct {
	key        projectDialogSupervisorKey
	binding    ProjectContext
	generation uint64
	err        error
	at         time.Time
}

type projectDialogSupervisor struct {
	svc     *Service
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}
	results chan projectDialogLoopResult
	done    chan struct{}
	mu      sync.Mutex
	entries map[projectDialogSupervisorKey]*projectDialogSupervisorEntry
	wg      sync.WaitGroup
	retry   *time.Timer
	retryC  <-chan time.Time
}

var projectDialogSupervisors sync.Map // *Service -> *projectDialogSupervisor

func (s *Service) StartProjectDialogSupervisor(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, loaded := projectDialogSupervisors.Load(s); loaded {
		return
	}
	supCtx, cancel := context.WithCancel(ctx)
	sup := &projectDialogSupervisor{
		svc: s, ctx: supCtx, cancel: cancel,
		wake: make(chan struct{}, 1), results: make(chan projectDialogLoopResult),
		done: make(chan struct{}), entries: map[projectDialogSupervisorKey]*projectDialogSupervisorEntry{},
	}
	actual, loaded := projectDialogSupervisors.LoadOrStore(s, sup)
	if loaded {
		cancel()
		_ = actual
		return
	}
	if sup.ctx.Err() != nil {
		projectDialogSupervisors.CompareAndDelete(s, sup)
		cancel()
		return
	}
	// 初始恢复同步完成，避免 build 返回后首条消息与启动扫描竞态。
	sup.reconcile()
	go func() {
		defer func() {
			projectDialogSupervisors.CompareAndDelete(s, sup)
			close(sup.done)
		}()
		sup.run()
	}()
}

func (s *Service) StopProjectDialogSupervisor() {
	if s == nil {
		return
	}
	v, ok := projectDialogSupervisors.Load(s)
	if !ok {
		return
	}
	sup := v.(*projectDialogSupervisor)
	sup.cancel()
	<-sup.done
}

func (s *Service) ProjectDialogSupervisorStatus() []ProjectDialogDispatcherStatus {
	if s == nil {
		return nil
	}
	v, ok := projectDialogSupervisors.Load(s)
	if !ok {
		return nil
	}
	sup := v.(*projectDialogSupervisor)
	sup.mu.Lock()
	out := make([]ProjectDialogDispatcherStatus, 0, len(sup.entries))
	for key, e := range sup.entries {
		out = append(out, ProjectDialogDispatcherStatus{
			RootID: key.rootID, ProjectID: key.projectID, ContextKey: key.contextKey,
			Revision: e.binding.Revision, RootInstance: e.binding.RootInstance,
			SessionKey: e.binding.SessionKey, State: e.state, Active: e.cancel != nil,
			Attempts: e.attempts, LastError: e.lastErr, NextRetryAt: e.retryAt,
		})
	}
	sup.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].RootID != out[j].RootID {
			return out[i].RootID < out[j].RootID
		}
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].ContextKey < out[j].ContextKey
	})
	return out
}

func (s *Service) notifyProjectDialogSupervisor() {
	if s == nil {
		return
	}
	v, ok := projectDialogSupervisors.Load(s)
	if !ok {
		return
	}
	v.(*projectDialogSupervisor).wakeUp()
}

func (sup *projectDialogSupervisor) wakeUp() {
	select {
	case sup.wake <- struct{}{}:
	default:
	}
}

func (sup *projectDialogSupervisor) run() {
	ticker := time.NewTicker(projectDialogSupervisorReconcile)
	defer ticker.Stop()
	defer sup.stopAll()
	for {
		sup.armRetryTimer()
		select {
		case <-sup.ctx.Done():
			return
		case <-sup.wake:
		case result := <-sup.results:
			sup.handleResult(result)
		case <-sup.retryC:
			sup.retryC = nil
		case <-ticker.C:
		}
		if sup.ctx.Err() != nil {
			return
		}
		sup.reconcile()
	}
}

func (sup *projectDialogSupervisor) stopAll() {
	if sup.retry != nil {
		sup.retry.Stop()
	}
	sup.mu.Lock()
	for _, e := range sup.entries {
		if e.cancel != nil {
			e.cancel()
			e.cancel = nil
		}
		e.stopping = true
		e.desired = nil
		e.state = ProjectDialogDispatcherStateStale
	}
	sup.mu.Unlock()
	sup.wg.Wait()
}

func (sup *projectDialogSupervisor) armRetryTimer() {
	var next time.Time
	sup.mu.Lock()
	for _, e := range sup.entries {
		if e.cancel != nil || e.retryAt.IsZero() {
			continue
		}
		if next.IsZero() || e.retryAt.Before(next) {
			next = e.retryAt
		}
	}
	sup.mu.Unlock()
	if sup.retry != nil {
		if !sup.retry.Stop() {
			select {
			case <-sup.retry.C:
			default:
			}
		}
		sup.retry = nil
		sup.retryC = nil
	}
	if next.IsZero() {
		return
	}
	delay := time.Until(next)
	if delay < 0 {
		delay = 0
	}
	sup.retry = time.NewTimer(delay)
	sup.retryC = sup.retry.C
}

func (sup *projectDialogSupervisor) reconcile() {
	if sup.ctx.Err() != nil {
		return
	}
	if sup.svc.projectDialogReadGrantSource() == nil &&
		!projectDialogSupervisorGrantReady(sup.svc.projectDialogReadGrant()) {
		sup.stopWithoutGrant()
		return
	}
	desired, failedRoots := sup.discover(sup.ctx)
	now := time.Now()
	keys := make([]projectDialogSupervisorKey, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].rootID != keys[j].rootID {
			return keys[i].rootID < keys[j].rootID
		}
		if keys[i].projectID != keys[j].projectID {
			return keys[i].projectID < keys[j].projectID
		}
		return keys[i].contextKey < keys[j].contextKey
	})
	sup.mu.Lock()
	defer sup.mu.Unlock()
	for key, e := range sup.entries {
		if failedRoots[key.rootID] {
			continue // 根扫描失败时保留原状态，不误清已有循环。
		}
		if _, ok := desired[key]; !ok {
			if e.cancel != nil {
				if !e.stopping {
					e.stopping = true
					e.cancel()
				}
				e.desired = nil
				e.deleteAfterStop = true
			} else {
				delete(sup.entries, key)
			}
		}
	}
	for _, key := range keys {
		d := desired[key]
		e := sup.entries[key]
		if e == nil {
			e = &projectDialogSupervisorEntry{binding: d.context, state: ProjectDialogDispatcherStateUnauthorized}
			sup.entries[key] = e
		}
		e.deleteAfterStop = false
		if d.authErr != nil {
			e.binding = d.context
			e.state = ProjectDialogDispatcherStateUnauthorized
			e.lastErr = d.authErr.Error()
			e.retryAt = time.Time{}
			if e.cancel != nil {
				if !e.stopping {
					e.stopping = true
					e.cancel()
				}
				e.desired = nil
				e.deleteAfterStop = false
			}
			continue
		}
		if e.cancel != nil {
			if e.stopping {
				if e.desired == nil || !sameProjectDialogBinding(*e.desired, d.context) {
					ctx := d.context
					e.desired = &ctx
				}
				continue
			}
			if !sameProjectDialogBinding(e.binding, d.context) {
				ctx := d.context
				e.desired = &ctx
				e.stopping = true
				e.cancel()
			}
			continue
		}
		if !sameProjectDialogBinding(e.binding, d.context) {
			e.binding = d.context
			e.attempts = 0
			e.retryAt = time.Time{}
			e.lastErr = ""
		} else if e.state == ProjectDialogDispatcherStateUnauthorized || e.state == ProjectDialogDispatcherStateUnavailable {
			e.attempts = 0
			e.retryAt = time.Time{}
			e.lastErr = ""
		}
		if !e.retryAt.IsZero() && now.Before(e.retryAt) {
			continue
		}
		sup.startEntryLocked(e, d.context)
	}
}

func (sup *projectDialogSupervisor) startEntryLocked(e *projectDialogSupervisorEntry, c ProjectContext) {
	if sup.ctx.Err() != nil {
		return
	}
	rs := sup.svc.RouterServiceForRoot(c.RootID)
	if rs == nil {
		e.state = ProjectDialogDispatcherStateUnavailable
		e.lastErr = "project dialog: router service unavailable"
		e.retryAt = time.Time{}
		return
	}
	select {
	case <-rs.closed:
		e.state = ProjectDialogDispatcherStateUnavailable
		e.lastErr = ErrRouterUnavailable.Error()
		e.retryAt = time.Time{}
		return
	default:
	}
	laneCtx, cancel := context.WithCancel(sup.ctx)
	e.generation++
	e.cancel = cancel
	e.stopping = false
	e.desired = nil
	e.deleteAfterStop = false
	e.binding = c
	e.state = ProjectDialogDispatcherStateRunning
	e.lastErr = ""
	e.retryAt = time.Time{}
	e.startedAt = time.Now()
	key := projectDialogSupervisorKey{rootID: c.RootID, projectID: c.ProjectID, contextKey: c.ContextKey}
	generation := e.generation
	sup.wg.Add(1)
	go func() {
		defer sup.wg.Done()
		err := rs.ServeProjectDialog(laneCtx, c)
		result := projectDialogLoopResult{
			key: key, binding: c, generation: generation, err: err, at: time.Now(),
		}
		select {
		case sup.results <- result:
		case <-sup.ctx.Done():
		}
	}()
}

func (sup *projectDialogSupervisor) handleResult(res projectDialogLoopResult) {
	sup.mu.Lock()
	defer sup.mu.Unlock()
	e := sup.entries[res.key]
	if e == nil || e.cancel == nil || e.generation != res.generation {
		return
	}
	e.cancel = nil
	if e.stopping {
		e.stopping = false
		if e.deleteAfterStop {
			delete(sup.entries, res.key)
			return
		}
		if e.desired != nil {
			e.state = ProjectDialogDispatcherStateStale
		}
		return
	}
	if sup.ctx.Err() != nil {
		return
	}
	err := res.err
	if err == nil {
		err = errors.New("project dialog: dispatcher exited without error")
	}
	duration := res.at.Sub(e.startedAt)
	if duration >= projectDialogStableRun {
		e.attempts = 0
	}
	switch {
	case errors.Is(err, ErrRouterReadUnauthorized), errors.Is(err, ErrRouterReadDisabled),
		errors.Is(err, ErrRouterReadCrossProject), errors.Is(err, ErrRouterReadCapabilityUnverified):
		e.state = ProjectDialogDispatcherStateUnauthorized
		e.lastErr = err.Error()
		e.attempts = 0
		e.retryAt = time.Time{}
	case errors.Is(err, ErrRouterUnavailable):
		e.state = ProjectDialogDispatcherStateUnavailable
		e.lastErr = err.Error()
		e.retryAt = time.Time{}
	case errors.Is(err, ErrProjectInboxTargetMismatch), errors.Is(err, ErrProjectDialogMessageMismatch):
		e.attempts++
		delay := projectDialogBackoff(e.attempts)
		e.state = ProjectDialogDispatcherStateStale
		e.lastErr = err.Error()
		e.retryAt = res.at.Add(delay)
		log.Printf("[project-dialog] supervisor.mismatch root=%s project=%s context=%s attempts=%d retry_in=%s err=%v",
			res.binding.RootID, res.binding.ProjectID, res.binding.ContextKey, e.attempts, delay, err)
	default:
		e.attempts++
		delay := projectDialogBackoff(e.attempts)
		e.state = ProjectDialogDispatcherStateBackoff
		e.lastErr = err.Error()
		e.retryAt = res.at.Add(delay)
		log.Printf("[project-dialog] supervisor.error root=%s project=%s context=%s revision=%d attempts=%d retry_in=%s err=%v",
			res.binding.RootID, res.binding.ProjectID, res.binding.ContextKey, res.binding.Revision, e.attempts, delay, err)
	}
}

func projectDialogBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := projectDialogBackoffBase
	for i := 1; i < attempts; i++ {
		delay *= 2
		if delay >= projectDialogBackoffMax {
			return projectDialogBackoffMax
		}
	}
	if delay > projectDialogBackoffMax {
		return projectDialogBackoffMax
	}
	return delay
}
