package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const pendingAskApprovalDefaultTTL = 24 * time.Hour

// PendingAskApprovalLifecycle 把 TaskApprovalRequest 与审批决定落到各 root 的
// pending_asks 表。ActionGate / Router / 本地 CLI 的审批创建都经由这里进入统一的
// Ask 生命周期；决定只接受用户/控制面角色，保持单 claim 与幂等语义。
type PendingAskApprovalLifecycle struct {
	service       *Service
	resolveStore  func(rootID string) (*PendingAskStore, error)
	defaultUserID func() string
	now           func() time.Time
	defaultTTL    time.Duration
	rootLister    func() []string

	mu     sync.Mutex
	stores map[string]*PendingAskStore
}

func NewPendingAskApprovalLifecycle(service *Service, defaultUserID func() string) *PendingAskApprovalLifecycle {
	return &PendingAskApprovalLifecycle{
		service:       service,
		defaultUserID: defaultUserID,
		now:           func() time.Time { return time.Now().UTC() },
		defaultTTL:    pendingAskApprovalDefaultTTL,
	}
}

func (l *PendingAskApprovalLifecycle) clock() time.Time {
	if l != nil && l.now != nil {
		return l.now().UTC()
	}
	return time.Now().UTC()
}

func (l *PendingAskApprovalLifecycle) ttl() time.Duration {
	if l != nil && l.defaultTTL > 0 {
		return l.defaultTTL
	}
	return pendingAskApprovalDefaultTTL
}

func (l *PendingAskApprovalLifecycle) defaultUser() string {
	if l == nil || l.defaultUserID == nil {
		return ""
	}
	return strings.TrimSpace(l.defaultUserID())
}

func (l *PendingAskApprovalLifecycle) storeForRoot(rootID string) (*PendingAskStore, error) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return nil, fmt.Errorf("%w: root_id required", ErrPendingAskInvalid)
	}
	if l == nil {
		return nil, ErrPendingAskStoreNotReady
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stores == nil {
		l.stores = map[string]*PendingAskStore{}
	}
	if store := l.stores[rootID]; store != nil {
		return store, nil
	}
	var (
		store *PendingAskStore
		err   error
	)
	if l.resolveStore != nil {
		store, err = l.resolveStore(rootID)
	} else if l.service != nil {
		var taskStore *TaskStore
		taskStore, err = l.service.TaskStoreForRoot(rootID)
		if err == nil {
			if taskStore == nil || taskStore.db == nil {
				return nil, ErrPendingAskStoreNotReady
			}
			store = NewPendingAskStore(taskStore.db)
		}
	} else {
		return nil, ErrPendingAskStoreNotReady
	}
	if err != nil {
		return nil, err
	}
	if store == nil || store.db == nil {
		return nil, ErrPendingAskStoreNotReady
	}
	if l.now != nil {
		store.now = l.clock
	}
	l.stores[rootID] = store
	return store, nil
}

func (l *PendingAskApprovalLifecycle) rootIDs() []string {
	if l == nil {
		return nil
	}
	if l.rootLister != nil {
		return append([]string(nil), l.rootLister()...)
	}
	if l.service == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var ids []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if l.service.Roots != nil {
		for _, root := range l.service.Roots.ListRoots() {
			add(root.ID)
		}
	}
	l.service.mu.Lock()
	for id := range l.service.stores {
		add(id)
	}
	l.service.mu.Unlock()
	return ids
}

func approvalFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func taskApprovalRootID(in TaskApprovalRequest) string {
	return approvalFirstNonEmpty(in.OriginRootID, in.TargetRootID)
}

func pendingAskCreateFromTaskApproval(
	in TaskApprovalRequest,
	id, userID string,
	now time.Time,
	expiresAt *time.Time,
	ttl time.Duration,
) PendingAskCreate {
	rootID := taskApprovalRootID(in)
	if strings.TrimSpace(userID) == "" {
		userID = strings.TrimSpace(in.UserID)
	}
	target := map[string]any{}
	if taskID := strings.TrimSpace(in.OriginTaskID); taskID != "" {
		target["task_id"] = taskID
	}
	if nodeID := approvalFirstNonEmpty(in.TargetNode, in.OriginNode); nodeID != "" {
		target["node_id"] = nodeID
	}
	if targetRoot := approvalFirstNonEmpty(in.TargetRootID, in.OriginRootID); targetRoot != "" {
		target["root_id"] = targetRoot
	}
	if ttl <= 0 {
		ttl = pendingAskApprovalDefaultTTL
	}
	expiry := now.Add(ttl)
	if expiresAt != nil {
		expiry = expiresAt.UTC()
	}
	return PendingAskCreate{
		ID:                 strings.TrimSpace(id),
		TaskID:             strings.TrimSpace(in.OriginTaskID),
		Source:             PendingAskSourceActionGate,
		Kind:               PendingAskKindApproval,
		SessionKey:         strings.TrimSpace(in.OriginSession),
		ActionTarget:       target,
		ActionKind:         strings.TrimSpace(in.ActionKind),
		ActionPayload:      in.Payload,
		ActionPrecondition: in.Precondition,
		ActionSummary:      strings.TrimSpace(in.Summary),
		ActionReason:       strings.TrimSpace(in.Reason),
		UserID:             strings.TrimSpace(userID),
		OriginNode:         strings.TrimSpace(in.OriginNode),
		RootID:             rootID,
		CallerRole:         strings.TrimSpace(in.CallerRole),
		CallerAgent:        strings.TrimSpace(in.CallerAgent),
		DecisionID:         strings.TrimSpace(in.DecisionID),
		ExpiresAt:          &expiry,
		CreatedAt:          now,
	}
}

func (l *PendingAskApprovalLifecycle) CreateTaskApproval(ctx context.Context, in TaskApprovalRequest) (string, error) {
	ask, err := l.createTaskApproval(ctx, in, "", nil)
	if err != nil {
		return "", err
	}
	return ask.ID, nil
}

// CreateTaskApprovalWithID 允许调用方把既有审批账本的 id 与到期时间镜像到
// pending_asks，保证两个存储上的审批可以用同一个 id 定位。
func (l *PendingAskApprovalLifecycle) CreateTaskApprovalWithID(
	ctx context.Context,
	in TaskApprovalRequest,
	id string,
	expiresAt *time.Time,
) (PendingAsk, error) {
	var expiryCopy *time.Time
	if expiresAt != nil {
		v := expiresAt.UTC()
		expiryCopy = &v
	}
	return l.createTaskApproval(ctx, in, id, expiryCopy)
}

func (l *PendingAskApprovalLifecycle) createTaskApproval(
	ctx context.Context,
	in TaskApprovalRequest,
	id string,
	expiresAt *time.Time,
) (PendingAsk, error) {
	if l == nil {
		return PendingAsk{}, ErrPendingAskStoreNotReady
	}
	rootID := taskApprovalRootID(in)
	if rootID == "" {
		return PendingAsk{}, fmt.Errorf("%w: approval requires root owner", ErrPendingAskInvalid)
	}
	store, err := l.storeForRoot(rootID)
	if err != nil {
		return PendingAsk{}, err
	}
	userID := strings.TrimSpace(in.UserID)
	if userID == "" {
		userID = l.defaultUser()
	}
	now := l.clock()
	create := pendingAskCreateFromTaskApproval(in, id, userID, now, expiresAt, l.ttl())
	return store.CreatePendingAsk(ctx, create)
}

func (l *PendingAskApprovalLifecycle) findTaskApproval(
	ctx context.Context,
	id string,
) (PendingAsk, *PendingAskStore, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return PendingAsk{}, nil, ErrPendingAskNotFound
	}
	var firstErr error
	for _, rootID := range l.rootIDs() {
		store, err := l.storeForRoot(rootID)
		if err != nil {
			if !isPendingAskNotFound(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		ask, err := store.GetPendingAsk(ctx, id)
		if err == nil {
			return ask, store, nil
		}
		if !isPendingAskNotFound(err) && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return PendingAsk{}, nil, firstErr
	}
	return PendingAsk{}, nil, ErrPendingAskNotFound
}

func isPendingAskNotFound(err error) bool {
	return errors.Is(err, ErrPendingAskNotFound)
}

func (l *PendingAskApprovalLifecycle) GetTaskApproval(ctx context.Context, id string) (PendingAsk, error) {
	ask, _, err := l.findTaskApproval(ctx, id)
	return ask, err
}

func (l *PendingAskApprovalLifecycle) DecideTaskApproval(
	ctx context.Context,
	id string,
	in PendingAskDecisionInput,
) (PendingAsk, error) {
	_, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	return store.DecideApproval(ctx, id, in)
}

func (l *PendingAskApprovalLifecycle) EndTaskApproval(
	ctx context.Context,
	id string,
	in PendingAskEnd,
) (PendingAsk, error) {
	_, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	return store.EndPendingAsk(ctx, id, in)
}

// CancelTaskApprovalForUser 以用户身份取消审批，取消前核对审批归属，避免
// 账户内跨用户取消。
func (l *PendingAskApprovalLifecycle) CancelTaskApprovalForUser(
	ctx context.Context,
	id, userID, reason string,
) (PendingAsk, error) {
	ask, store, err := l.findTaskApproval(ctx, id)
	if err != nil {
		return PendingAsk{}, err
	}
	userID = strings.TrimSpace(userID)
	if userID == "" || (ask.UserID != "" && ask.UserID != userID) {
		return PendingAsk{}, ErrPendingAskUnauthorized
	}
	if strings.TrimSpace(reason) == "" {
		reason = "approval_cancelled"
	}
	return store.EndPendingAsk(ctx, id, PendingAskEnd{
		Outcome:   PendingAskEndCancelled,
		Reason:    reason,
		ActorRole: PendingAskActorUser,
	})
}

// CreateOrReplayTaskApproval reports whether this caller inserted the decision.
// A replay returns the original ask ID, not the fresh candidate ID.
func (l *PendingAskApprovalLifecycle) CreateOrReplayTaskApproval(ctx context.Context, in TaskApprovalRequest) (PendingAsk, bool, error) {
	id := newID("ask")
	ask, err := l.CreateTaskApprovalWithID(ctx, in, id, nil)
	return ask, err == nil && ask.ID == id, err
}
