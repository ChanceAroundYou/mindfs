package kanban

import (
	"context"
	"errors"
	"strings"
	"time"
)

var ErrNoGrantDispatch = errors.New("kanban: no new task dispatch")

type grantReceiptKey struct{}

func reportGrantDispatch(ctx context.Context, id string) {
	if ch, ok := ctx.Value(grantReceiptKey{}).(chan string); ok {
		select {
		case ch <- id:
		default:
		}
	}
}

// RunNowWithReceipt 用于一次性跨节点许可。普通 RunNow 保留幂等空操作，
// 这里只承认本次新 driver 交给执行器的节点，或 Router 实际接收的留言。
func (s *Service) RunNowWithReceipt(ctx context.Context, in MoveInput) (string, error) {
	store, task, err := s.loadForMove(ctx, in.RootID, in.TaskID)
	if err != nil {
		return "", err
	}
	if isTerminalStatus(task.Status) {
		return "", ErrNoGrantDispatch
	}
	_, wf, err := s.runflowForTask(ctx, store, task.ID)
	if err != nil {
		return "", err
	}
	receipt := make(chan string, 1)
	ctx = context.WithValue(ctx, grantReceiptKey{}, receipt)
	if !wf {
		svc, err := s.ActivityServiceForRoot(task.RootID)
		if err != nil {
			return "", err
		}
		if svc.router == nil || svc.router.agent() == nil {
			return "", ErrRouterUnavailable
		}
		mode := s.RouterConfig().ModeForRoot(task.RootID)
		if mode != RouterModeRoute && mode != RouterModeCoordinate {
			return "", ErrRouterUnavailable
		}
		if _, _, err := svc.DispatchQueuedUserActivity(ctx, task.ID); err != nil {
			return "", err
		}
	} else {
		done, err := s.wakeRunflow(ctx, in.RootID, task.ID, "run_now", true)
		if err != nil {
			return "", err
		}
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case id := <-receipt:
			return id, nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", context.DeadlineExceeded
		case <-done:
		}
	}
	// 快速完成的节点可能在调用方开始等待前就已发出回执并退出。
	select {
	case id := <-receipt:
		return id, nil
	default:
		return "", ErrNoGrantDispatch
	}
}

// WakeRunflow is the Router's write-side entry: every approved trigger
// (comment, migration, RunNow, resume, startup reconciliation, agent report)
// funnels here. Exactly one driver runs per task; a duplicate wake marks the
// current driver to re-read state once more instead of racing a second turn.
func (s *Service) WakeRunflow(ctx context.Context, rootID, taskID, cause string) error {
	_, err := s.wakeRunflow(ctx, rootID, taskID, cause, false)
	return err
}

func (s *Service) wakeRunflow(ctx context.Context, rootID, taskID, cause string, requireNew bool) (<-chan struct{}, error) {
	if s == nil {
		return nil, errors.New("kanban service not configured")
	}
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return nil, errors.New("root id and task id required")
	}
	key := workflowDriveKey(rootID, taskID)
	s.mu.Lock()
	if s.workflowDrives == nil {
		s.workflowDrives = map[string]*workflowDrive{}
	}
	if d := s.workflowDrives[key]; d != nil {
		if requireNew {
			s.mu.Unlock()
			return nil, ErrNoGrantDispatch
		}
		d.pending = true
		s.mu.Unlock()
		return nil, nil
	}
	// The driver outlives the inbound request: an HTTP handler returning or a
	// websocket read loop moving on must not cancel an in-flight workflow step.
	driveCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d := &workflowDrive{cancel: cancel, done: make(chan struct{})}
	s.workflowDrives[key] = d
	s.mu.Unlock()
	go s.driveRunflow(driveCtx, key, rootID, taskID, cause)
	return d.done, nil
}
