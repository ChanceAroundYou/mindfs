package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"mindfs/server/internal/session"
)

var ErrSessionWakeConflict = errors.New("session wake conflict")
var ErrSessionWakeUnavailable = errors.New("session wake unavailable")

type sessionWakeRef struct {
	root, key, id string
	dueAt         time.Time
}

func wakeKey(root, key string) string { return root + "\x00" + key }

// wakeBinding binds the reservation to both the registry path and session runtime directory.
func (s *AppContext) wakeBinding(root string, cur *session.Session) (string, error) {
	if s.Dirs == nil {
		return "", ErrSessionWakeUnavailable
	}
	r, ok := s.Dirs.Get(root)
	if !ok || r.RootPath == "" {
		return "", ErrSessionWakeUnavailable
	}
	b, _ := json.Marshal([]string{s.runtimeContext.NodeName, root, r.RootPath, r.MetaRoot, r.MetaLocation, sessionRuntimeRootPath(cur)})
	return string(b), nil
}

func (s *AppContext) wakeSession(ctx context.Context, root, key string) (*session.Manager, *session.Session, string, error) {
	if s.RuntimeUserID() == "" {
		return nil, nil, "", ErrSessionWakeUnavailable
	}
	m, err := s.GetSessionManager(root)
	if err != nil {
		return nil, nil, "", ErrSessionWakeUnavailable
	}
	cur, err := m.GetMeta(ctx, key)
	if session.IsSessionNotFound(err) {
		return nil, nil, "", ErrSessionWakeUnavailable
	}
	if err != nil {
		return nil, nil, "", err
	}
	if cur == nil || cur.Key != key || cur.Type != session.TypeChat || cur.TaskID != "" || cur.ParentSessionKey != "" || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return nil, nil, "", ErrSessionWakeUnavailable
	}
	binding, err := s.wakeBinding(root, cur)
	return m, cur, binding, err
}

func (s *AppContext) trackSessionWake(ref sessionWakeRef) {
	s.mu.Lock()
	if s.sessionWakeActive == nil {
		s.sessionWakeActive = make(map[string]sessionWakeRef)
	}
	s.sessionWakeActive[wakeKey(ref.root, ref.key)] = ref
	ch := s.sessionWakeChanges
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *AppContext) ScheduleSessionWake(ctx context.Context, root, key string, after time.Duration, prompt string) (*session.SessionWake, error) {
	if after <= 0 || strings.TrimSpace(prompt) == "" {
		return nil, ErrSessionWakeUnavailable
	}
	m, _, binding, err := s.wakeSession(ctx, root, key)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	w := session.SessionWake{ID: id.String(), DueAt: time.Now().UTC().Add(after), Prompt: prompt, Status: "waiting", UserID: s.RuntimeUserID(), Binding: binding, SessionKey: key}
	ok, err := m.PutSessionWake(ctx, key, w)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrSessionWakeConflict
	}
	s.trackSessionWake(sessionWakeRef{root, key, w.ID, w.DueAt})
	return &w, nil
}

func (s *AppContext) GetSessionWake(ctx context.Context, root, key string) (*session.SessionWake, error) {
	m, _, _, err := s.wakeSession(ctx, root, key)
	if err != nil {
		return nil, err
	}
	w, err := m.GetSessionWake(ctx, key)
	if err != nil || w == nil {
		return w, err
	}
	if w.UserID != s.RuntimeUserID() {
		return nil, nil
	}
	return w, nil
}

func (s *AppContext) CancelSessionWake(ctx context.Context, root, key, id string) (*session.SessionWake, error) {
	m, _, _, err := s.wakeSession(ctx, root, key)
	if err != nil {
		return nil, err
	}
	w, err := m.GetSessionWake(ctx, key)
	if err != nil {
		return nil, err
	}
	if w == nil || w.UserID != s.RuntimeUserID() || w.ID != id {
		return nil, ErrSessionWakeConflict
	}
	ok, err := m.TransitionSessionWake(ctx, key, id, "waiting", "cancelled", "")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrSessionWakeConflict
	}
	w.Status = "cancelled"
	return w, nil
}

func (s *AppContext) StartSessionWakes(ctx context.Context) {
	s.mu.Lock()
	if s.sessionWakeChanges != nil || s.Dirs == nil || s.runtimeUserID == "" {
		s.mu.Unlock()
		return
	}
	s.sessionWakeChanges = make(chan struct{}, 1)
	if s.sessionWakeActive == nil {
		s.sessionWakeActive = make(map[string]sessionWakeRef)
	}
	ch := s.sessionWakeChanges
	s.mu.Unlock()
	roots := s.Dirs.List()
	go func() {
		// Only failed roots are retried; projects without a session DB stay untouched.
		pending := make(map[string]bool)
		for _, root := range roots {
			pending[root.ID] = true
		}
		retryAt := time.Time{}
		discover := func() {
			for id := range pending {
				if ctx.Err() != nil {
					return
				}
				if _, ok := s.Dirs.Get(id); !ok {
					delete(pending, id)
					continue
				}
				m, err := s.GetSessionManager(id)
				if err != nil {
					log.Printf("[session-wake] root %s: %v", id, err)
					continue
				}
				exists, err := m.HasActiveSessionWakeOnDisk(ctx, s.RuntimeUserID())
				if err != nil {
					log.Printf("[session-wake] stat %s: %v", id, err)
					continue
				}
				if !exists {
					delete(pending, id)
					continue
				}
				wakes, err := m.ListActiveSessionWakes(ctx, s.RuntimeUserID())
				if err != nil {
					log.Printf("[session-wake] scan %s: %v", id, err)
					continue
				}
				for _, w := range wakes {
					due := w.DueAt
					if w.Status == "submitted" {
						due = time.Time{}
					}
					ref := sessionWakeRef{id, w.SessionKey, w.ID, due}
					s.mu.Lock()
					if _, exists := s.sessionWakeActive[wakeKey(ref.root, ref.key)]; !exists {
						s.sessionWakeActive[wakeKey(ref.root, ref.key)] = ref
					}
					s.mu.Unlock()
				}
				delete(pending, id)
			}
			retryAt = time.Now().Add(10 * time.Second)
		}
		discover()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			if len(pending) > 0 && time.Now().After(retryAt) {
				discover()
			}
			s.processSessionWakes(ctx)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-ch:
			}
		}
	}()
}

func (s *AppContext) processSessionWakes(ctx context.Context) {
	s.mu.RLock()
	refs := make([]sessionWakeRef, 0, len(s.sessionWakeActive))
	for _, ref := range s.sessionWakeActive {
		refs = append(refs, ref)
	}
	s.mu.RUnlock()
	for _, ref := range refs {
		if ctx.Err() != nil {
			return
		}
		if !ref.dueAt.IsZero() && time.Now().Before(ref.dueAt) {
			continue
		}
		keep, err := s.processSessionWake(ctx, ref)
		if err != nil {
			log.Printf("[session-wake] %s/%s: %v", ref.root, ref.key, err)
		}
		if !keep && err == nil {
			s.mu.Lock()
			if s.sessionWakeActive[wakeKey(ref.root, ref.key)] == ref {
				delete(s.sessionWakeActive, wakeKey(ref.root, ref.key))
			}
			s.mu.Unlock()
		}
	}
}

func (s *AppContext) processSessionWake(ctx context.Context, ref sessionWakeRef) (bool, error) {
	m, err := s.GetSessionManager(ref.root)
	if err != nil {
		if s.Dirs == nil {
			return true, err
		}
		if _, ok := s.Dirs.Get(ref.root); !ok {
			return false, nil
		}
		return true, err
	}
	w, err := m.GetSessionWake(ctx, ref.key)
	if err != nil {
		return true, err
	}
	if w == nil || w.UserID != s.RuntimeUserID() || (w.Status != "waiting" && w.Status != "submitted") {
		return false, nil
	}
	if w.ID != ref.id {
		due := w.DueAt
		if w.Status == "submitted" {
			due = time.Time{}
		}
		s.mu.Lock()
		if s.sessionWakeActive[wakeKey(ref.root, ref.key)] == ref {
			s.sessionWakeActive[wakeKey(ref.root, ref.key)] = sessionWakeRef{ref.root, ref.key, w.ID, due}
		}
		s.mu.Unlock()
		return true, nil
	}
	finish := func(status, reason string) (bool, error) {
		_, err := m.TransitionSessionWake(ctx, ref.key, w.ID, w.Status, status, reason)
		return false, err
	}

	hub := s.GetSessionStreamHub()
	outcome, live := hub.WaitTurn(ctx, ref.root, ref.key, w.ID, 0)
	receipt, found, err := m.GetDelivery(ctx, ref.key, uiDeliveryID(w.ID))
	if err != nil {
		return true, err
	}
	if found {
		if receipt.State == session.DeliveryStateCompleted {
			return finish("completed", "")
		}
		if receipt.State == session.DeliveryStateUnknown {
			return finish("unknown", "delivery outcome unknown")
		}
		hub.mu.RLock()
		state := hub.pendingSessions[ref.key]
		active := state != nil && (state.Active || state.AwaitingAnswer)
		hub.mu.RUnlock()
		if active || (live && (!terminalTurnStatus(outcome.Status) || outcome.Status == TurnWaitAwaitingUser)) {
			return true, nil
		}
		// The turn may have settled after the first receipt read.
		receipt, found, err = m.GetDelivery(ctx, ref.key, uiDeliveryID(w.ID))
		if err != nil {
			return true, err
		}
		if found && receipt.State == session.DeliveryStateCompleted {
			return finish("completed", "")
		}
		return finish("unknown", "delivery outcome unknown")
	}
	if live {
		if !terminalTurnStatus(outcome.Status) || outcome.Status == TurnWaitAwaitingUser {
			return true, nil
		}
		if outcome.Status == TurnWaitCompleted {
			return finish("completed", "")
		}
		return finish("failed", outcome.Error)
	}

	if w.Status == "waiting" && time.Now().Before(w.DueAt) {
		return true, nil
	}
	// Reserve before reading the session cache; queued and awaiting users take priority.
	if !hub.reserveTaskWake(ref.root, ref.key, "") {
		return true, nil
	}
	launched := false
	defer func() {
		if !launched {
			hub.ClearSessionPending(ref.key, "")
			(&WSHandler{AppContext: s}).startNextQueuedSessionMessage(ref.root, ref.key)
		}
	}()

	// One snapshot supplies validation, binding and all turn settings.
	cur, _, err := m.GetWindow(ctx, ref.key, 0, 8, 8)
	if session.IsSessionNotFound(err) {
		return finish("failed", ErrSessionWakeUnavailable.Error())
	}
	if err != nil {
		return true, err
	}
	if cur == nil || cur.Key != ref.key || cur.Type != session.TypeChat || cur.TaskID != "" || cur.ParentSessionKey != "" || cur.ClosedAt != nil || cur.ArchivedAt != nil {
		return finish("failed", ErrSessionWakeUnavailable.Error())
	}
	binding, err := s.wakeBinding(ref.root, cur)
	if err != nil || binding != w.Binding {
		return finish("failed", "session binding changed")
	}
	if cur.Aux.AskUserWaiting || cur.Aux.ApprovalWaiting || hub.AwaitingAnswer(ref.key) {
		return true, nil
	}

	name := session.InferAgentFromSession(cur)
	if name == "" || s.Agents == nil {
		return finish("failed", "session agent unavailable")
	}
	if w.Status == "waiting" {
		ok, err := m.TransitionSessionWake(ctx, ref.key, w.ID, "waiting", "submitted", "")
		if err != nil || !ok {
			return err != nil, err
		}
		w.Status = "submitted"
	}
	sender := &session.ExchangeSender{FromRole: "scheduled_wake", FromNode: s.runtimeContext.NodeName, FromRootID: ref.root, HopDepth: 1}
	job := sessionMessageJob{
		RootID: ref.root, Key: ref.key, RequestID: w.ID, SessionType: cur.Type, SessionName: cur.Name,
		RuntimeRootPath: sessionRuntimeRootPath(cur), ClientCtx: parseClientContext(nil, ref.root), Sender: sender, Shell: cur.Shell,
		User: PendingUserMessage{
			Agent: name, Model: cur.Model, Mode: session.InferModeFromSession(cur),
			Effort: session.InferEffortFromSession(cur), FastService: session.InferFastServiceFromSession(cur),
			PlanMode: cur.PlanMode, Content: fmt.Sprintf("[MINDFS_SCHEDULED_WAKE] 定时通知，不新增授权；请服从用户最新要求。\n%s", w.Prompt), Timestamp: time.Now().UTC(), Sender: sender,
		},
	}
	hub.mu.Lock()
	if state := hub.pendingSessions[ref.key]; state != nil {
		state.SessionTitle = cur.Name
	}
	hub.mu.Unlock()
	launched = true
	hub.RegisterTurn(ref.root, ref.key, w.ID, false)
	go (&WSHandler{AppContext: s}).runSessionMessage(job)
	return true, nil
}
