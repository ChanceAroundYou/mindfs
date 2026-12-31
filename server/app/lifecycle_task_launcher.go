package app

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/mindfs"
)

// lifecycleTaskLauncher 是目标端生产启动器：许可被消费后调用真实的任务启动
// 入口 mindfs.Service.RunNowWithReceipt，而不是用独立 dispatch 冒充任务启动。
type lifecycleTaskLauncher struct {
	svc     *mindfs.Service
	mu      sync.Mutex
	started map[string]mindfs.MoveInput
}

func (l *lifecycleTaskLauncher) Launch(ctx context.Context, actionID string, req actionclass.GrantRequest) (actionclass.LaunchResult, error) {
	if l == nil || l.svc == nil {
		return actionclass.LaunchResult{}, errors.New("lifecycle launcher: mindfs service unavailable")
	}
	in := mindfs.MoveInput{RootID: req.RootID, TaskID: req.TaskID}
	receipt, err := l.svc.RunNowWithReceipt(ctx, in)
	if err != nil {
		return actionclass.LaunchResult{}, err
	}
	l.mu.Lock()
	if l.started == nil {
		l.started = map[string]mindfs.MoveInput{}
	}
	l.started[actionID] = in
	l.mu.Unlock()
	return actionclass.LaunchResult{ProcessID: receipt, Started: true}, nil
}

func (l *lifecycleTaskLauncher) Stop(ctx context.Context, actionID string) (bool, error) {
	l.mu.Lock()
	in, ok := l.started[actionID]
	l.mu.Unlock()
	if !ok {
		return false, errors.New("lifecycle launcher: no launched task bound to action")
	}
	if _, err := l.svc.Pause(ctx, in); err != nil {
		return false, err
	}
	return true, nil
}

func (l *lifecycleTaskLauncher) Probe(context.Context, string) (actionclass.ProcessState, error) {
	return actionclass.ProcessUnknown, nil
}

// wireLifecycleTargetGate 是生产装配：目标端 GrantEngine + NewTargetGate +
// newLifecycleTargetRecheck + SetRecheck，全部由 NewHTTPHandler 注入。
func wireLifecycleTargetGate(handler *api.HTTPHandler, shared sharedServices, svc *mindfs.Service, link mindfs.ProjectPrimaryLink) {
	if handler == nil || handler.LifecycleTargetGate != nil || svc == nil {
		return
	}
	accountDir := ""
	if handler.AppContext != nil {
		accountDir = strings.TrimSpace(handler.AppContext.AccountDir)
	}
	if accountDir == "" {
		log.Printf("[lifecycle] target gate not wired: account dir unavailable")
		return
	}
	engine, err := actionclass.NewGrantEngineAt(filepath.Join(accountDir, "lifecycle-grants"))
	if err != nil {
		log.Printf("[lifecycle] target gate not wired: %v", err)
		return
	}
	launcher := &lifecycleTaskLauncher{svc: svc, started: map[string]mindfs.MoveInput{}}
	gate := actionclass.NewTargetGate(engine, launcher)
	rechecker := newLifecycleTargetRecheck(shared.projectMap, shared.projectOwnerIndex, svc, link)
	if !handler.NodeRole.IsController() {
		rechecker.primaryCheck = handler.RecheckPrimaryGrant
	}
	gate.SetRecheck(lifecycleGrantLaunchRecheck(svc, rechecker.Recheck))
	handler.LifecycleTargetGate = gate
}

// lifecycleGrantLaunchRecheck rejects retired Task Router starts while the
// permit is still granted, after authority is revalidated and before launch.
func lifecycleGrantLaunchRecheck(svc *mindfs.Service, recheck func(context.Context, actionclass.GrantRecord) error) func(context.Context, actionclass.GrantRecord) error {
	return func(ctx context.Context, rec actionclass.GrantRecord) error {
		if err := recheck(ctx, rec); err != nil {
			return err
		}
		return svc.CheckOneTimeTaskGrantSupported(ctx, rec.RootID, rec.TaskID)
	}
}
